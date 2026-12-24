package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A seat whose every beat marks its context refused is alive: its heartbeat
// health check stays healthy, and its tokens still arm a pressure shift.
// The daemon side of this holds with or without the flag being read; the test
// keeps it that way.
func TestHealthStaysHealthyOnDoubtedBeatsOnly(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)

	createTeamFixture(t, store, "test-doubted", "squad", []api.Role{
		{
			Name: "worker", Replicas: 1,
			Runtime:       api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
			RestartPolicy: api.RestartAlways,
			HealthCheck:   &api.HealthCheck{Type: api.HealthCheckHeartbeat, Timeout: time.Second, FailureThreshold: 1},
		},
	})
	store.SetContextLimitResolver(func(_, _, _ string, _ []string, _, feedLimit int, _ api.BackendRedirection) (int, string) {
		return feedLimit, "feed"
	})
	ctrl.ReconcileOnce()
	sessions := store.ListSessionsByTeamRole("test-doubted", "squad", "worker")
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	key := sessions[0].Key()
	if err := store.UpdateSession(key, func(live *api.Session) error {
		live.HeartbeatTokenHash = ""
		return nil
	}); err != nil {
		t.Fatalf("prepare session: %v", err)
	}

	beat := api.NewHeartbeatRequestWithToken(key, "", 90, "Example")
	beat.ContextTokens, beat.ContextWindow, beat.ContextRefused = 900000, 1000000, true
	for range 3 {
		time.Sleep(600 * time.Millisecond)
		if _, err := store.UpdateSessionHeartbeat(beat); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
		ctrl.ReconcileOnce()
	}
	got, err := store.GetSession(key)
	if err != nil {
		t.Fatalf("the session was replaced: %v", err)
	}
	if got.HealthState != api.HealthHealthy || got.FailureCount != 0 {
		t.Errorf("health = %s, failures %d, want healthy and 0", got.HealthState, got.FailureCount)
	}
	team, err := store.GetTeam("test-doubted/squad")
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	over, tokens, _, ok := ctrl.firstSessionOverRemainder(&team, &team.Roles[0], 200000)
	if !ok || over != key || tokens != 900000 {
		t.Errorf("over the headroom = %q, %d, %v, want %q, 900000, true", over, tokens, ok, key)
	}
}
