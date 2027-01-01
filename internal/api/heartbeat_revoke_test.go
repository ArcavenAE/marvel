package api

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func revokable(t *testing.T, s *Store, name, token string) string {
	t.Helper()
	sess := &Session{
		Name: name, Workspace: "ws", Team: "squad", Role: "worker",
		State: SessionRunning, CreatedAt: time.Now().UTC(),
		HeartbeatTokenHash: HashHeartbeatToken(token),
	}
	if err := s.CreateSession(sess); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return sess.Key()
}

func revoke(t *testing.T, s *Store, key, next string) Session {
	t.Helper()
	got, err := s.RevokeHeartbeatToken(key, HashHeartbeatToken(next), "operator")
	if err != nil {
		t.Fatalf("revoke %s: %v", key, err)
	}
	return got
}

func TestRevokedTokenIsNamedRevokedOnEveryReportPath(t *testing.T) {
	s := NewStore()
	key := revokable(t, s, "a-0", "first")
	revoke(t, s, key, "second")

	_, beat := s.UpdateSessionHeartbeat(NewHeartbeatRequestWithToken(key, "first", 10, ""))
	_, bus := s.UpdateSessionBusBeat(BusBeatRequest{SessionKey: key, SessionToken: "first", Source: BusBeatSourceDirectorShim})
	_, account := s.AuthenticateAccountReport(key, "first")
	for path, err := range map[string]error{"heartbeat": beat, "bus.beat": bus, "account report": account} {
		if !errors.Is(err, ErrHeartbeatRevoked) {
			t.Errorf("%s with a revoked token = %v, want ErrHeartbeatRevoked", path, err)
		}
	}
}

func TestAnUnknownTokenIsStale(t *testing.T) {
	s := NewStore()
	key := revokable(t, s, "a-0", "first")

	_, beat := s.UpdateSessionHeartbeat(NewHeartbeatRequestWithToken(key, "never-minted", 10, ""))
	_, account := s.AuthenticateAccountReport(key, "never-minted")
	for path, err := range map[string]error{"heartbeat": beat, "account report": account} {
		if !errors.Is(err, ErrHeartbeatStale) || !errors.Is(err, ErrHeartbeatUnauthorized) {
			t.Errorf("%s with an unknown token = %v, want stale and still unauthorized", path, err)
		}
	}
}

func TestRevokedListSurvivesAStoreRoundTripAndCaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateWorkspace(&Workspace{Name: "ws"}); err != nil {
		t.Fatal(err)
	}
	key := revokable(t, s, "a-0", "token-0")
	for i := 1; i <= MaxRevokedTokens+2; i++ {
		revoke(t, s, key, fmt.Sprintf("token-%d", i))
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}

	again := NewStore()
	if err := again.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.CloseBolt() })
	got, err := again.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.HeartbeatRevoked) != MaxRevokedTokens {
		t.Fatalf("revoked after a reopen = %d, want the newest %d", len(got.HeartbeatRevoked), MaxRevokedTokens)
	}
	newest := got.HeartbeatRevoked[0]
	if want := HashHeartbeatToken(fmt.Sprintf("token-%d", MaxRevokedTokens+1)); newest.Hash != want || newest.By != "operator" || newest.RevokedAt.IsZero() {
		t.Errorf("newest revoked = by %q at %v, want the last one replaced, with who and when", newest.By, newest.RevokedAt)
	}
}

func TestRevokeNeverLeavesARecordUnbound(t *testing.T) {
	s := NewStore()
	sess := &Session{Name: "old-0", Workspace: "ws", Team: "squad", Role: "worker", State: SessionRunning}
	if err := s.CreateSession(sess); err != nil {
		t.Fatal(err)
	}

	got := revoke(t, s, sess.Key(), "fresh")

	if got.HeartbeatTokenHash == "" {
		t.Errorf("a revoked record has no token hash, so it admits any caller")
	}
	if _, err := s.UpdateSessionHeartbeat(NewHeartbeatRequestWithToken(sess.Key(), "", 10, "")); err == nil {
		t.Errorf("a beat with no token was admitted after a revoke")
	}
	if _, err := s.RevokeHeartbeatToken(sess.Key(), "", "operator"); err == nil {
		t.Errorf("a revoke with an empty hash was accepted")
	}
}
