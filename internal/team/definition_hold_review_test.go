package team

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

func (f *restartFixture) holdBuilder() {
	f.t.Helper()
	if err := f.store.PutLibraryHold(api.LibraryHold{Key: restartTeam + "/builder", Inputs: "x", Reason: "refused"}); err != nil {
		f.t.Fatal(err)
	}
}

// Taking the definition off a held role, which has its seats, drops the hold.
func TestRemovingTheDefinitionReleasesAHold(t *testing.T) {
	f, _ := startedDefinition(t, 1)
	f.holdBuilder()
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error {
		tm.Roles[0].Definition = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.passes(2)
	if holds := f.store.LibraryHolds(); len(holds) != 0 {
		t.Fatalf("holds after the definition was removed: %v", holds)
	}
}

// A held role that a replacement keeps asking for reports once.
func TestAReplacementOfAHeldRoleReportsOnce(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	f.host.set(func() { f.host.accepted = nil })
	before := len(f.ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 100))
	if err := f.ctrl.ReplaceSession(restartTeam, seats[0].Key(), ShiftOpts{NoHandoff: true}); err != nil {
		t.Fatal(err)
	}
	f.passes(15)
	f.kept(seats[0])
	after := f.ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 100)
	if n := len(after) - before; n != 1 {
		t.Errorf("refusal events over 15 passes = %d, want one", n)
	}
	if len(f.store.LibraryHolds()) != 1 {
		t.Errorf("the role is not held")
	}
}
