package team

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// Two replicas: a standing pair holds one slot and the other seat has ended,
// so the role is not up yet.
func TestWakeWaitsForEverySlot(t *testing.T) {
	f := newReplFixture(t, "hib-wake")
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	other := f.seedSeat(1, 1, time.Hour, 0)
	f.entry(pred, 2, "operator", true, f.clock.Now())
	if _, err := f.ctrl.Hibernate(f.teamKey, HibernateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.HibernateEnd(f.teamKey, other.Key()); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.Wake(f.teamKey, WakeOptions{}); err != nil {
		t.Fatal(err)
	}
	tm := f.team()
	f.ctrl.advanceHibernate(&tm, f.clock.Now())
	if p := f.plan(); f.team().Hibernate == nil {
		t.Fatalf("wake finished with %d of %d slots filled", p.Actual, p.Desired)
	}
}

// Control: the same team with no replacement keeps the mark.
func TestWakeWaitsForEverySlotNoReplacement(t *testing.T) {
	f := newReplFixture(t, "hib-ctl")
	f.seedSeat(0, 1, 2*time.Hour, 0)
	other := f.seedSeat(1, 1, time.Hour, 0)
	if _, err := f.ctrl.Hibernate(f.teamKey, HibernateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.HibernateEnd(f.teamKey, other.Key()); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.Wake(f.teamKey, WakeOptions{}); err != nil {
		t.Fatal(err)
	}
	tm := f.team()
	f.ctrl.advanceHibernate(&tm, f.clock.Now())
	if f.team().Hibernate == nil {
		t.Fatal("wake finished with 1 of 2 slots filled")
	}
}

// The seat the wake spawns for the empty slot is the successor of the seat the
// hibernate ended there, so MARVEL_PREDECESSOR names that seat's handoff.
func TestWakeSpawnsTheEmptySlotAfterTheEndedSeat(t *testing.T) {
	f := newReplFixture(t, "hib-next")
	// The resume journal lives in bolt; without it the wake has no predecessor.
	if err := f.store.OpenBolt(filepath.Join(t.TempDir(), "marvel.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.store.CloseBolt() })
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	other := f.seedSeat(1, 1, time.Hour, 0)
	f.entry(pred, 2, "operator", true, f.clock.Now())
	if _, err := f.ctrl.Hibernate(f.teamKey, HibernateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.HibernateEnd(f.teamKey, other.Key()); err != nil {
		t.Fatal(err)
	}
	// A launched seat is in the resume journal; a seeded row is not.
	if err := f.store.RecordResume(api.ResumeEntry{
		Session: other.Key(), Workspace: f.ws(), Team: "squad", Role: testShiftRole, LaunchedAt: f.clock.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.Wake(f.teamKey, WakeOptions{}); err != nil {
		t.Fatal(err)
	}
	f.ctrl.ReconcileOnce()

	seeded := map[string]bool{pred.Key(): true, f.ws() + "/squad-" + testShiftRole + "-g1-2": true, other.Key(): true}
	var spawned []string
	var preds []string
	for _, s := range f.store.ListSessionsByTeamRole(f.ws(), "squad", testShiftRole) {
		if !seeded[s.Key()] {
			spawned = append(spawned, s.Key())
			preds = append(preds, s.Predecessor)
		}
	}
	if len(spawned) != 1 || preds[0] != other.Key() {
		t.Fatalf("spawned %v with predecessors %q, want one seat after %s", spawned, preds, other.Key())
	}
}

// Guard: an entry with neither seat alive is not a seat that has started.
func TestWakeDoesNotCountAPairWithNoLiveSeat(t *testing.T) {
	f := newReplFixture(t, "hib-dead")
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	f.seedSeat(1, 1, time.Hour, 0)
	f.entry(pred, 2, "operator", false, f.clock.Now())
	if err := f.store.UpdateSession(pred.Key(), func(s *api.Session) error {
		s.State = api.SessionFailed
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Hibernate = &api.HibernateMark{State: api.HibernateWaking, Since: f.clock.Now()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tm := f.team()
	f.ctrl.advanceHibernate(&tm, f.clock.Now())
	if f.team().Hibernate == nil {
		t.Fatal("wake finished with 1 of 2 slots filled")
	}
}
