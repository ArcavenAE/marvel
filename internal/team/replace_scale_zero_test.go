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
	if p := f.plan(); len(p.Delete) != 0 {
		t.Fatalf("plan deletes %v; the failed row holds no slot and is newer than both live seats", sessionKeys(p.Delete))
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
