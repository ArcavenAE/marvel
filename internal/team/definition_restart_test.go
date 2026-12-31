package team

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A health restart deletes the running session and leaves the successor to the
// reconciler. A role that has gained a definition gets no successor until
// marvel can apply one, so the restart must leave the live session alone.
func TestHealthRestartKeepsASessionWhoseRoleGainedADefinition(t *testing.T) {
	role := exposureWriter()
	store, ctrl, team := exposureEnv(t, role)
	sess := seedWriterRow(t, store, "writer-0", team.Generation, api.SessionRunning, "")
	role.Definition = "role/builder"

	ctrl.mu.Lock()
	ctrl.restartSession(&sess, team, &role)
	ctrl.mu.Unlock()
	if rows := store.ListSessionsByTeamRole(exposureWS, "ops", "writer"); len(rows) != 1 {
		t.Fatalf("the restart deleted the running session of a role whose successor is refused: %d rows left", len(rows))
	}
}
