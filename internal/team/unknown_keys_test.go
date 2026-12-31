package team

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A held role's running sessions are left alone, so a shift of it is refused.
func TestAShiftOfARoleWithUnknownKeysIsRefused(t *testing.T) {
	for _, role := range []string{"new", ""} {
		store := api.NewStore()
		createTeamFixture(t, store, "ws", "crew", []api.Role{
			{Name: "new", Replicas: 1, Held: "unknown key", UnknownKeys: []string{"Library"}},
		})
		ctrl := NewController(store, nil)
		if err := ctrl.InitiateShift("ws/crew", role); err == nil {
			t.Errorf("shift of role %q started, want it refused", role)
		}
	}
}

// liveHeldSeat is a team whose role came to be held while a session of it ran.
func liveHeldSeat(t *testing.T) (*api.Store, *Controller, api.Team, api.Session) {
	t.Helper()
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	createTeamFixture(t, store, "ws", "crew", []api.Role{{Name: "new", Replicas: 1}})
	sess := &api.Session{Name: "crew-new-g1-0", Workspace: "ws", Team: "crew", Role: "new", Generation: 1, State: api.SessionRunning}
	if err := store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTeam("ws/crew", func(tm *api.Team) error {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tm, err := store.GetTeam("ws/crew")
	if err != nil {
		t.Fatal(err)
	}
	return store, ctrl, tm, *sess
}

func TestAHealthRestartLeavesAHeldRolesSessionAlone(t *testing.T) {
	skipIfNoTmux(t)
	store, ctrl, tm, sess := liveHeldSeat(t)
	ctrl.restartSession(&sess, &tm, &tm.Roles[0])
	if _, err := store.GetSession(sess.Key()); err != nil {
		t.Errorf("the live session of a held role was removed: %v", err)
	}
}

func TestAReplacementOfAHeldRolesSessionIsRefused(t *testing.T) {
	skipIfNoTmux(t)
	_, ctrl, _, sess := liveHeldSeat(t)
	err := ctrl.ReplaceSession("ws/crew", sess.Key(), ShiftOpts{})
	if err == nil || !strings.Contains(err.Error(), "Library") {
		t.Errorf("replace = %v, want a refusal naming Library", err)
	}
}
