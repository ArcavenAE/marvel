package team

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

func (f *restartFixture) scale(replicas int) {
	f.t.Helper()
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error {
		tm.Roles[0].Replicas = replicas
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// heldSecondSeat starts one seat, then asks for a second while the host's list
// is missing, and puts the list back.
func heldSecondSeat(t *testing.T) *restartFixture {
	t.Helper()
	f, _ := startedDefinition(t, 1)
	listed := f.host.accepted
	f.host.set(func() { f.host.accepted = nil })
	f.scale(2)
	f.passes(10)
	if got := len(f.seats()); got != 1 {
		t.Fatalf("setup: %d seats with no accepted list, want 1", got)
	}
	f.host.set(func() { f.host.accepted = listed })
	return f
}

// A role with enough seats running keeps its hold, so the next spawn is not
// tried again on its own.
func TestEnoughSeatsRunningKeepsAHold(t *testing.T) {
	f := heldSecondSeat(t)
	f.scale(1)
	f.passes(3)
	f.scale(2)
	f.passes(10)
	if got := len(f.seats()); got != 1 {
		t.Fatalf("a held role started a seat: %d seats, want 1", got)
	}
}

// Scaling the role to zero releases its hold.
func TestScalingToZeroReleasesAHold(t *testing.T) {
	f := heldSecondSeat(t)
	f.scale(0)
	f.passes(3)
	f.scale(1)
	if !f.passUntil(func() bool { return len(f.seats()) == 1 && f.seats()[0].State == api.SessionRunning }) {
		t.Fatalf("after zero and back the role did not start: %d seats", len(f.seats()))
	}
}

// A role that is removed takes its hold with it.
func TestRemovingARoleReleasesAHold(t *testing.T) {
	f := heldSecondSeat(t)
	var roles []api.Role
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error {
		roles, tm.Roles = tm.Roles, nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.passes(3)
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error {
		tm.Roles = roles
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !f.passUntil(func() bool { return len(f.seats()) == 2 }) {
		t.Fatalf("after the role came back it did not start: %d seats, want 2", len(f.seats()))
	}
}
