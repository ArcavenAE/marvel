package daemon

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// A guard test: a person can still end a held role's session by name.
func TestGuardAHeldRolesSessionCanBeDeletedByName(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	seats := d.store.ListSessionsByTeamRole("scalemax", "crew", "aged")
	if len(seats) != 1 {
		t.Fatalf("seats = %d after apply, want 1", len(seats))
	}
	s := seats[0]
	if err := d.store.UpdateTeam("scalemax/crew", func(tm *api.Team) error {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp := d.handleDelete(mustMarshal(t, daemonrpc.DeleteParams{ResourceType: "session", Name: s.Key()}))
	if resp.Error != "" {
		t.Fatalf("delete by name: error = %q, want it allowed", resp.Error)
	}
	if _, err := d.store.GetSession(s.Key()); err == nil {
		t.Error("the session is still there, want it ended")
	}
}
