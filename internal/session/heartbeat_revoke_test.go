package session

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A revoked seat's token file is not rewritten, and the pass reports no fault
// for it: the daemon holds nothing to write.
func TestSecretRepairLeavesARevokedSeatAlone(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, _ := liveSeat(t, mgr, true)
	key := sess.Key()
	updateStored(t, mgr, key, func(s *api.Session) {
		s.HeartbeatTokenHash = api.HashHeartbeatToken(testToken)
	})

	if _, err := mgr.RevokeHeartbeatToken(key, "operator"); err != nil {
		t.Fatal(err)
	}
	got := storedOf(t, mgr, key)
	if got.HeartbeatTokenHash == api.HashHeartbeatToken(testToken) || got.HeartbeatToken != "" {
		t.Errorf("after a revoke the record keeps the old hash or a held token")
	}
	n := mgr.RestoreSecretFiles()

	got = storedOf(t, mgr, key)
	if n != 0 || got.SecretRepairs != 0 || got.SecretRepairFailed != "" {
		t.Errorf("pass wrote %d, repairs %d, fault %q, want it to leave a revoked seat alone", n, got.SecretRepairs, got.SecretRepairFailed)
	}
	assertPrivateFile(t, tokenPath, testToken)
}

// A revoke applies to the launch it read. Another launch under the key is left
// as it was, and the caller is told to look again.
func TestARevokeAppliesOnlyToTheLaunchItRead(t *testing.T) {
	read := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, c := range map[string]struct{ first, next api.Session }{
		"by launch id": {
			first: api.Session{LaunchID: "first", CreatedAt: read},
			next:  api.Session{LaunchID: "next", CreatedAt: read},
		},
		"by creation time, with no launch id": {
			first: api.Session{CreatedAt: read},
			next:  api.Session{CreatedAt: read.Add(time.Second)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := busTokenManager(t)
			row := func(s api.Session, token string) *api.Session {
				s.Name, s.Workspace, s.Team, s.Role = "seat-0", "ws", "squad", "worker"
				s.State, s.HeartbeatTokenHash = api.SessionRunning, api.HashHeartbeatToken(token)
				return &s
			}
			old := row(c.first, "old-token")
			if err := mgr.store.CreateSession(old); err != nil {
				t.Fatal(err)
			}
			key := old.Key()
			mgr.revokeRead = func() {
				if err := mgr.store.DeleteSession(key); err != nil {
					t.Fatal(err)
				}
				if err := mgr.store.CreateSession(row(c.next, "next-token")); err != nil {
					t.Fatal(err)
				}
			}

			_, err := mgr.RevokeHeartbeatToken(key, "operator")

			if err == nil || !strings.Contains(err.Error(), "look again") {
				t.Errorf("revoke = %v, want an error that says to look again", err)
			}
			got := storedOf(t, mgr, key)
			if got.HeartbeatTokenHash != api.HashHeartbeatToken("next-token") || len(got.HeartbeatRevoked) != 0 {
				t.Errorf("the other launch's record changed: %d revoked", len(got.HeartbeatRevoked))
			}
			if _, err := mgr.store.UpdateSessionHeartbeat(api.NewHeartbeatRequestWithToken(key, "next-token", 10, "")); err != nil {
				t.Errorf("the other launch's token is refused: %v", err)
			}
		})
	}
}
