package team

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A role with a definition can be started again, so no path holds it for that.

const testDefinition = "role/builder"

func TestARoleWithADefinitionIsNotHeld(t *testing.T) {
	f, _ := heldFixture(t, "def-free", maxAgeRole(t.TempDir()), 2)
	f.update(func(tm *api.Team) {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil
		tm.Roles[0].Definition = testDefinition
	})
	tm := f.held()
	if cannotStartAgain(&tm.Roles[0]) {
		t.Fatal("a role with a definition is still held")
	}
	if err := f.ctrl.InitiateShiftOpts(f.teamKey, testShiftRole, ShiftOpts{}); err != nil {
		t.Errorf("shift = %v, want it accepted", err)
	}
}

// The manager refuses a launch whose role was removed while it was checked, and
// it knows the launch wanted a definition only if the session says so.
func TestASessionTheReconcilerAsksForCarriesItsRolesDefinition(t *testing.T) {
	role := maxAgeRole("")
	role.Shift = nil
	role.Definition = testDefinition
	f := newListFixture(t, "def-carry", role)
	var asked []string
	f.ctrl.seats.spawn = func(s *api.Session) error {
		asked = append(asked, s.Definition)
		return nil
	}
	f.ctrl.ReconcileOnce()
	if len(asked) != 1 || asked[0] != testDefinition {
		t.Errorf("definitions asked for = %q, want one %q", asked, testDefinition)
	}
}
