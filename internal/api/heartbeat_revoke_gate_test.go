package api

import (
	"errors"
	"testing"
)

// Added cases for the revoke: what a wrong one could do and still pass
// heartbeat_revoke_test.go.

func TestAnOlderRevokedTokenIsStillNamedRevoked(t *testing.T) {
	s := NewStore()
	key := revokable(t, s, "first")
	revoke(t, s, key, "second")
	held(t, s, key, "second")
	revoke(t, s, key, "third")

	for _, token := range []string{"first", "second"} {
		if _, err := s.UpdateSessionHeartbeat(NewHeartbeatRequestWithToken(key, token, 10, "")); !errors.Is(err, ErrHeartbeatRevoked) {
			t.Errorf("the %s token = %v, want ErrHeartbeatRevoked", token, err)
		}
	}
	if _, err := s.UpdateSessionHeartbeat(NewHeartbeatRequestWithToken(key, "third", 10, "")); err != nil {
		t.Errorf("the token in place = %v, want admitted", err)
	}
}

// A record with no token has nothing to revoke. An empty hash on its list would
// make a caller with no token look like the holder of a revoked one.
func TestRevokingAnUnboundRecordListsNothing(t *testing.T) {
	s := NewStore()
	sess := &Session{Name: "old-0", Workspace: "ws", Team: "squad", Role: "worker", State: SessionRunning, Generation: 3}
	if err := s.CreateSession(sess); err != nil {
		t.Fatal(err)
	}

	got := revoke(t, s, sess.Key(), "fresh")

	if len(got.HeartbeatRevoked) != 0 {
		t.Errorf("revoked = %+v, want none", got.HeartbeatRevoked)
	}
	if got.HeartbeatIssuedAt.IsZero() || got.HeartbeatGeneration != 3 {
		t.Errorf("issued %v at generation %d, want a time and generation 3", got.HeartbeatIssuedAt, got.HeartbeatGeneration)
	}
}

// Presenting no token is its own fault, with its own remedy, before and after a
// revoke.
func TestNoTokenIsNeitherRevokedNorStale(t *testing.T) {
	s := NewStore()
	key := revokable(t, s, "first")
	revoke(t, s, key, "second")

	_, beat := s.UpdateSessionHeartbeat(NewHeartbeatRequestWithToken(key, "", 10, ""))
	_, account := s.AuthenticateAccountReport(key, "")
	for path, err := range map[string]error{"heartbeat": beat, "account report": account} {
		if !errors.Is(err, ErrHeartbeatUnauthorized) || errors.Is(err, ErrHeartbeatRevoked) || errors.Is(err, ErrHeartbeatStale) {
			t.Errorf("%s with no token = %v, want unauthorized and neither revoked nor stale", path, err)
		}
	}
}

// The token also opens calls that go through the two stricter checks. A revoke
// closes those as well.
func TestARevokedTokenOpensNoOtherCall(t *testing.T) {
	s := NewStore()
	key := revokable(t, s, "first")
	if _, err := s.AuthenticateLiveSession(key, "first"); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := s.SessionByHeartbeatToken("first"); err != nil {
		t.Fatalf("setup: %v", err)
	}

	revoke(t, s, key, "second")

	if _, err := s.AuthenticateLiveSession(key, "first"); !errors.Is(err, ErrHeartbeatUnauthorized) {
		t.Errorf("live session check with a revoked token = %v, want refused", err)
	}
	if _, err := s.SessionByHeartbeatToken("first"); !errors.Is(err, ErrHeartbeatUnauthorized) {
		t.Errorf("lookup by a revoked token = %v, want refused", err)
	}
}
