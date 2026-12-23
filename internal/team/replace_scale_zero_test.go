package team

import (
	"slices"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A role at replicas 0 with one standing replacement (predecessor and
// successor both live) and a newer failed row.
func TestScaleZeroReplacementKeepsNewerFailedRow(t *testing.T) {
	f := newReplFixture(t, "scale0")
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	f.entry(pred, 1, "operator", true, f.clock.Now())
	seedSession(t, f.store, api.Session{
		Name: "squad-" + testShiftRole + "-g1-2", Workspace: f.ws(), Team: "squad",
		Role: testShiftRole, Generation: 1, State: api.SessionFailed,
		CreatedAt: f.clock.Now().Add(time.Minute),
	})
	if err := f.store.UpdateTeam(f.teamKey, func(l *api.Team) error {
		l.Roles[0].Replicas = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := f.plan()
	if len(p.Delete) != 0 {
		t.Fatalf("plan deletes %v; the failed row holds no slot and is newer than both live seats", sessionKeys(p.Delete))
	}
	if p.Action != RoleSteady {
		t.Fatalf("plan action = %s with nothing to delete, want %s", p.Action, RoleSteady)
	}
}

// The same rows with no replacement: the two live seats go, the failed row stays.
func TestScaleZeroNoReplacementKeepsNewerFailedRow(t *testing.T) {
	f := newReplFixture(t, "scale0b")
	f.seedSeat(0, 1, 2*time.Hour, 0)
	f.seedSeat(1, 1, time.Hour, 0)
	seedSession(t, f.store, api.Session{
		Name: "squad-" + testShiftRole + "-g1-2", Workspace: f.ws(), Team: "squad",
		Role: testShiftRole, Generation: 1, State: api.SessionFailed,
		CreatedAt: f.clock.Now().Add(time.Minute),
	})
	if err := f.store.UpdateTeam(f.teamKey, func(l *api.Team) error {
		l.Roles[0].Replicas = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := sessionKeys(f.plan().Delete)
	want := []string{f.ws() + "/squad-" + testShiftRole + "-g1-0", f.ws() + "/squad-" + testShiftRole + "-g1-1"}
	if !slices.Equal(got, want) {
		t.Fatalf("plan deletes %v, want the two live seats %v", got, want)
	}
}

// A live seat outside the replacement is still shed; the newer failed row is
// not shed with it.
func TestScaleZeroReplacementStillShedsTheUnpairedSeat(t *testing.T) {
	f := newReplFixture(t, "scale0c")
	sibling := f.seedSeat(3, 1, 3*time.Hour, 0)
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	f.entry(pred, 1, "operator", true, f.clock.Now())
	seedSession(t, f.store, api.Session{
		Name: "squad-" + testShiftRole + "-g1-2", Workspace: f.ws(), Team: "squad",
		Role: testShiftRole, Generation: 1, State: api.SessionFailed,
		CreatedAt: f.clock.Now().Add(time.Minute),
	})
	if err := f.store.UpdateTeam(f.teamKey, func(l *api.Team) error {
		l.Roles[0].Replicas = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := sessionKeys(f.plan().Delete)
	if want := []string{sibling.Key()}; !slices.Equal(got, want) {
		t.Fatalf("plan deletes %v, want only the unpaired live seat %v", got, want)
	}
}

// With desired at 1 the pair fills it, so the one other live seat still goes.
func TestScaleToOneReplacementShedsTheOtherLiveSeat(t *testing.T) {
	f := newReplFixture(t, "scale1")
	sibling := f.seedSeat(2, 1, 3*time.Hour, 0)
	pred := f.seedSeat(0, 1, 2*time.Hour, 0)
	f.entry(pred, 1, "operator", true, f.clock.Now())
	if err := f.store.UpdateTeam(f.teamKey, func(l *api.Team) error {
		l.Roles[0].Replicas = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := sessionKeys(f.plan().Delete)
	if want := []string{sibling.Key()}; !slices.Equal(got, want) {
		t.Fatalf("plan deletes %v, want the unpaired live seat %v", got, want)
	}
}
