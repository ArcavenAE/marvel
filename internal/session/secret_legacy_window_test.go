package session

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A role whose health check timeout is longer than the default window is not
// marked unconfirmed before that timeout, since its seat may not beat sooner.
func TestTheLegacyWindowIsNeverShorterThanTheRolesHealthTimeout(t *testing.T) {
	clock := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	mgr := busTokenManager(t)
	mgr.Clock = func() time.Time { return clock }
	interim, _ := legacyDirs(t, mgr)
	if err := mgr.store.UpdateTeam("acme/squad", func(tm *api.Team) error {
		for i := range tm.Roles {
			if tm.Roles[i].Name == "plain" {
				tm.Roles[i].HealthCheck = &api.HealthCheck{Type: api.HealthCheckHeartbeat, Timeout: 5 * time.Minute}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sess := legacySeat(t, mgr, "squad")
	key := sess.Key()
	passFile := writeLegacyFile(t, interim, key, ".pass", testBusPass, 0o600)
	writeLegacyFile(t, interim, key, ".token", testToken, 0o600)
	mgr.RestoreSecretFiles()
	purge(t, passFile)
	mgr.RestoreSecretFiles()
	for end := clock.Add(4 * time.Minute); clock.Before(end); {
		clock = clock.Add(2 * time.Second)
		mgr.RestoreSecretFiles()
	}
	if got := storedOf(t, mgr, key); got.LegacyPath != markLegacy {
		t.Errorf("mark 4 minutes after the restore, inside a 5 minute health timeout = %q, want %q", got.LegacyPath, markLegacy)
	}
	for end := clock.Add(2 * time.Minute); clock.Before(end); {
		clock = clock.Add(2 * time.Second)
		mgr.RestoreSecretFiles()
	}
	if got := storedOf(t, mgr, key); got.LegacyPath != markUnconfirmed {
		t.Errorf("mark 6 minutes after the restore with no beat = %q, want %q", got.LegacyPath, markUnconfirmed)
	}
}
