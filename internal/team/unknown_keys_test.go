package team

import (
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
