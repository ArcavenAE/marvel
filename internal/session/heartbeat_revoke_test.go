package session

import (
	"testing"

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
