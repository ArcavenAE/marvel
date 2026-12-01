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

// legacyRestored sets up a legacy seat of role "plain" whose password file was
// just restored in place, with the role's health check set as given, and
// returns a way to advance the clock one 2 s pass at a time.
func legacyRestored(t *testing.T, check *api.HealthCheck) (mgr *Manager, key string, pass func(time.Duration), now func() time.Time) {
	t.Helper()
	clock := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	mgr = busTokenManager(t)
	mgr.Clock = func() time.Time { return clock }
	interim, _ := legacyDirs(t, mgr)
	if err := mgr.store.UpdateTeam("acme/squad", func(tm *api.Team) error {
		for i := range tm.Roles {
			if tm.Roles[i].Name == "plain" {
				tm.Roles[i].HealthCheck = check
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sess := legacySeat(t, mgr, "squad")
	key = sess.Key()
	passFile := writeLegacyFile(t, interim, key, ".pass", testBusPass, 0o600)
	writeLegacyFile(t, interim, key, ".token", testToken, 0o600)
	mgr.RestoreSecretFiles()
	purge(t, passFile)
	mgr.RestoreSecretFiles()
	pass = func(span time.Duration) {
		for end := clock.Add(span); clock.Before(end); {
			clock = clock.Add(2 * time.Second)
			mgr.RestoreSecretFiles()
		}
	}
	return mgr, key, pass, func() time.Time { return clock }
}

// A bus role's default health timeout is 90 s, longer than the one minute
// default window, so it stays legacy-path through 80 s with no bus beat.
func TestABusRoleOnItsNinetySecondDefaultIsNotMarkedEarly(t *testing.T) {
	mgr, key, pass, _ := legacyRestored(t, &api.HealthCheck{Type: api.HealthCheckBus, Timeout: 90 * time.Second})

	pass(80 * time.Second)
	if got := storedOf(t, mgr, key); got.LegacyPath != markLegacy {
		t.Errorf("mark 80 s after the restore, inside a 90 s bus timeout = %q, want %q", got.LegacyPath, markLegacy)
	}
	pass(40 * time.Second)
	if got := storedOf(t, mgr, key); got.LegacyPath != markUnconfirmed {
		t.Errorf("mark 120 s after the restore with no bus beat = %q, want %q", got.LegacyPath, markUnconfirmed)
	}
}

// A role with no health check is not on the bus check, so a heartbeat confirms.
func TestARoleWithNoHealthCheckIsConfirmedByAHeartbeat(t *testing.T) {
	mgr, key, pass, now := legacyRestored(t, nil)
	beat := now().Add(time.Second)
	updateStored(t, mgr, key, func(s *api.Session) { s.LastHeartbeat = beat })

	pass(10 * time.Minute)

	got := storedOf(t, mgr, key)
	if got.LegacyPath != markLegacy || got.LegacyConfirmedBy != "heartbeat" {
		t.Errorf("mark %q confirmed by %q, want %q and heartbeat", got.LegacyPath, got.LegacyConfirmedBy, markLegacy)
	}
}
