package team

import (
	"errors"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A health restart deletes the running session and leaves the successor to the
// reconciler. A role whose successor would be refused keeps its live session,
// and no restart is counted against it.
func TestHealthRestartKeepsASessionWhoseRoleGainedADefinition(t *testing.T) {
	role := exposureWriter()
	store, ctrl, team := exposureEnv(t, role)
	sess := seedWriterRow(t, store, "writer-0", team.Generation, api.SessionRunning, "")
	role.Definition = "role/builder"

	ctrl.seats.successor = func(*api.Session) error { return errors.New("not listed") }

	ctrl.mu.Lock()
	ctrl.restartSession(&sess, team, &role)
	ctrl.mu.Unlock()
	if rows := store.ListSessionsByTeamRole(exposureWS, "ops", "writer"); len(rows) != 1 {
		t.Fatalf("the restart deleted the running session of a role whose successor is refused: %d rows left", len(rows))
	}
	if got := ctrl.getRoleHealth(exposureWS + "/ops/writer").RestartCount; got != 0 {
		t.Errorf("restarts counted while waiting = %d, want 0", got)
	}
	ctrl.seats.successor = func(*api.Session) error { return nil }
	ctrl.mu.Lock()
	ctrl.restartSession(&sess, team, &role)
	ctrl.mu.Unlock()
	if rows := store.ListSessionsByTeamRole(exposureWS, "ops", "writer"); len(rows) != 0 {
		t.Errorf("with a successor possible, rows = %d, want the seat restarted", len(rows))
	}
}
