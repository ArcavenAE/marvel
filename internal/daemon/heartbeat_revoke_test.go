package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

func revokeSeat(t *testing.T, d *Daemon, key string) {
	t.Helper()
	resp := d.handleSessionRevoke(mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}), caller{scope: ScopeAdmin, local: true})
	if resp.Error != "" {
		t.Fatalf("revoke %s: %s", key, resp.Error)
	}
}

func beatAs(t *testing.T, d *Daemon, key, token string) daemonrpc.Response {
	t.Helper()
	return d.handleHeartbeat(mustMarshal(t, heartbeatParams{SessionKey: key, SessionToken: token, ContextPercent: 61}))
}

func ringKinds(d *Daemon, kind events.Kind) int {
	return len(d.events.Snapshot(events.Filter{Kind: kind}, 0))
}

func described(t *testing.T, d *Daemon, key string) string {
	t.Helper()
	resp := d.handleDescribe(json.RawMessage(`{"resource_type":"session","name":"` + key + `"}`))
	if resp.Error != "" {
		t.Fatalf("describe %s: %s", key, resp.Error)
	}
	return string(resp.Result)
}

func TestRevokeRefusesTheOldTokenAndKeepsTheSessionRunning(t *testing.T) {
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)

	revokeSeat(t, d, key)
	resp := beatAs(t, d, key, token)

	if resp.Error == "" || resp.Code != daemonrpc.CodeHeartbeatRevoked {
		t.Errorf("beat with the old token = error %q code %q, want a refusal coded revoked", resp.Error, resp.Code)
	}
	if n := ringKinds(d, events.KindHeartbeatRevokeIssued); n != 1 {
		t.Errorf("revoke issued events = %d, want 1", n)
	}
	if n := ringKinds(d, events.KindHeartbeatRevoked); n != 1 {
		t.Errorf("revoked-token events = %d, want 1", n)
	}
	sess, err := d.store.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}
	if sess.State != api.SessionRunning {
		t.Errorf("state = %q, want the seat still running", sess.State)
	}
}

func TestUnknownTokenIsStaleAndStillCountsAsOrphan(t *testing.T) {
	d := newHandlerDaemon(t)
	key, _ := registerSession(t, d, "agent-0", true)

	resp := beatAs(t, d, key, "never-minted")

	if resp.Code != daemonrpc.CodeHeartbeatStale {
		t.Errorf("code = %q, want stale", resp.Code)
	}
	if n := ringKinds(d, events.KindHeartbeatStale); n != 1 {
		t.Errorf("stale events = %d, want 1", n)
	}
	if n := len(d.orphanRecords()); n != 1 {
		t.Errorf("orphan records = %d, want 1", n)
	}
}

func TestRevokedTokenIsNotAnOrphanSighting(t *testing.T) {
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)

	revokeSeat(t, d, key)
	if resp := beatAs(t, d, key, token); resp.Error == "" {
		t.Errorf("the revoked token was admitted")
	}

	if n := len(d.orphanRecords()); n != 0 {
		t.Errorf("orphan records = %d, want none for a revoked token", n)
	}
}

func TestRevokedHashesStayInTheDaemon(t *testing.T) {
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)
	old := api.HashHeartbeatToken(token)

	revokeSeat(t, d, key)

	sess, err := d.store.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.HeartbeatRevoked) != 1 {
		t.Fatalf("revoked on the record = %d, want 1", len(sess.HeartbeatRevoked))
	}
	get := d.handleGet(json.RawMessage(`{"resource_type":"sessions"}`))
	for name, body := range map[string]string{"get sessions": string(get.Result), "describe session": described(t, d, key)} {
		if strings.Contains(body, old) {
			t.Errorf("%s carries a revoked hash", name)
		}
	}
}

func TestDescribeSessionShowsTheRevoke(t *testing.T) {
	d := newHandlerDaemon(t)
	key, _ := registerSession(t, d, "agent-0", true)
	revokeSeat(t, d, key)

	var got struct {
		Heartbeat *struct {
			IssuedAt      string `json:"issued_at"`
			Revoked       int    `json:"revoked"`
			LastRevokedAt string `json:"last_revoked_at"`
		} `json:"heartbeat"`
	}
	if err := json.Unmarshal([]byte(described(t, d, key)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Heartbeat == nil {
		t.Fatalf("describe session has no heartbeat block")
	}
	if got.Heartbeat.Revoked != 1 || got.Heartbeat.IssuedAt == "" || got.Heartbeat.LastRevokedAt == "" {
		t.Errorf("heartbeat block = %+v, want one revoke, with when it was issued and revoked", *got.Heartbeat)
	}
}

func TestDescribeSessionShowsNoTokenOrHash(t *testing.T) {
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)
	old := api.HashHeartbeatToken(token)
	revokeSeat(t, d, key)
	sess, err := d.store.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}

	body := described(t, d, key)

	for what, secret := range map[string]string{"the token": token, "the old hash": old, "the current hash": sess.HeartbeatTokenHash} {
		if strings.Contains(body, secret) {
			t.Errorf("describe session carries %s", what)
		}
	}
}

func TestRevokeIsAdminScopeAndRecorded(t *testing.T) {
	for _, scope := range []Scope{ScopeCredentialPush, ScopeFile} {
		if methodAllowedForScope(daemonrpc.MethodSessionRevoke, scope) {
			t.Errorf("scope %v may revoke, want admin only", scope)
		}
	}
	if methodTable[daemonrpc.MethodSessionRevoke].Record != recordYes {
		t.Errorf("session.revoke is not recorded by the caller record")
	}
}

func TestTokenUsedAfterSeatEndedIsRecordedAndStillAccepted(t *testing.T) {
	for name, end := range map[string]func(*api.Session){
		"failed":    func(s *api.Session) { s.State = api.SessionFailed },
		"crashed":   func(s *api.Session) { s.State = api.SessionCrashed },
		"succeeded": func(s *api.Session) { s.State = api.SessionSucceeded },
		"ending":    func(s *api.Session) { s.Ending = true },
	} {
		t.Run(name, func(t *testing.T) {
			d := newHandlerDaemon(t)
			key, token := registerSession(t, d, "agent-0", true)
			if err := d.store.UpdateSession(key, func(s *api.Session) error { end(s); return nil }); err != nil {
				t.Fatal(err)
			}

			first, second := beatAs(t, d, key, token), beatAs(t, d, key, token)

			if first.Error != "" || second.Error != "" {
				t.Errorf("beats = %q, %q, want both accepted as today", first.Error, second.Error)
			}
			if n := ringKinds(d, events.KindHeartbeatAfterEnd); n != 1 {
				t.Errorf("after-end events = %d, want 1, throttled", n)
			}
		})
	}
}

// A control: it passes before and after the change.
func TestASeatNobodyRevokesBehavesAsBefore(t *testing.T) {
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)
	before := len(d.events.Snapshot(events.Filter{}, 0))

	resp := beatAs(t, d, key, token)

	if resp.Error != "" || resp.Code != "" {
		t.Errorf("beat = error %q code %q, want admitted with neither", resp.Error, resp.Code)
	}
	if n := len(d.events.Snapshot(events.Filter{}, 0)) - before; n != 0 {
		t.Errorf("an ordinary beat added %d events, want none", n)
	}
}
