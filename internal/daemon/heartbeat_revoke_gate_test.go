package daemon

import (
	"bytes"
	"encoding/json"
	"log"
	"regexp"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// Added cases for the revoke: what a wrong one could do and still pass
// heartbeat_revoke_test.go.

// A token and its hash are both 64 hex digits.
var secretShape = regexp.MustCompile(`[0-9a-f]{64}`)

func TestEveryReportPathCodesItsRefusal(t *testing.T) {
	paths := map[string]func(d *Daemon, key, token string) daemonrpc.Response{
		"heartbeat": func(d *Daemon, key, token string) daemonrpc.Response { return beatAs(t, d, key, token) },
		"bus.beat": func(d *Daemon, key, token string) daemonrpc.Response {
			return d.handleBusBeat(mustMarshal(t, api.BusBeatRequest{SessionKey: key, SessionToken: token, Source: api.BusBeatSourceDirectorShim}))
		},
		"account.limits": func(d *Daemon, key, token string) daemonrpc.Response {
			return d.handleAccountLimits(mustMarshal(t, api.AccountLimitsRequest{Session: key, SessionToken: token}))
		},
	}
	for path, send := range paths {
		t.Run(path, func(t *testing.T) {
			d := newHandlerDaemon(t)
			key, token := registerSession(t, d, "agent-0", true)
			revokeSeat(t, d, key)
			for _, tc := range []struct{ name, token, code string }{
				{"a revoked token", token, daemonrpc.CodeHeartbeatRevoked},
				{"an unknown token", "never-minted", daemonrpc.CodeHeartbeatStale},
				{"no token", "", daemonrpc.CodeHeartbeatUnauthorized},
			} {
				if resp := send(d, key, tc.token); resp.Error == "" || resp.Code != tc.code {
					t.Errorf("%s = error %q code %q, want a refusal coded %s", tc.name, resp.Error, resp.Code, tc.code)
				}
			}
		})
	}
}

// Each cause has its own kind, so a filter on one does not count another.
func TestARefusedBeatIsOneKindOfEvent(t *testing.T) {
	all := []events.Kind{events.KindHeartbeatRefused, events.KindHeartbeatRevoked, events.KindHeartbeatStale, events.KindHeartbeatAfterEnd}
	for name, want := range map[string]events.Kind{
		"revoked": events.KindHeartbeatRevoked,
		"unknown": events.KindHeartbeatStale,
		"none":    events.KindHeartbeatRefused,
	} {
		t.Run(name, func(t *testing.T) {
			d := newHandlerDaemon(t)
			key, token := registerSession(t, d, "agent-0", true)
			revokeSeat(t, d, key)
			beatAs(t, d, key, map[string]string{"revoked": token, "unknown": "never-minted", "none": ""}[name])
			for _, kind := range all {
				n := 0
				if kind == want {
					n = 1
				}
				if got := ringKinds(d, kind); got != n {
					t.Errorf("%s events = %d, want %d", kind, got, n)
				}
			}
		})
	}
}

// The answer names the seat and when its new token was issued. No token and no
// hash is in it, in an event or in the log.
func TestARevokeAnswersWithTheSeatAndNoSecret(t *testing.T) {
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)
	if err := d.store.UpdateSession(key, func(s *api.Session) error { s.Generation = 4; return nil }); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	was := log.Writer()
	log.SetOutput(&logs)
	resp := d.handleSessionRevoke(mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}), outsideCaller())
	beatAs(t, d, key, token)
	log.SetOutput(was)

	var got daemonrpc.SessionRevokeResult
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatal(err)
	}
	if got.SessionKey != key || got.Team != "ws/squad" || got.IssuedAt.IsZero() || got.Generation != 4 {
		t.Errorf("answer = %+v, want %s of ws/squad, issued now at generation 4", got, key)
	}
	said := map[string]string{"the answer": string(resp.Result), "the log": logs.String()}
	for _, ev := range d.events.Snapshot(events.Filter{}, 0) {
		said["event "+string(ev.Kind)] = ev.Message
	}
	for where, text := range said {
		if secretShape.MatchString(text) {
			t.Errorf("%s carries a token or a hash", where)
		}
	}
}

func TestARevokeNamesItsCaller(t *testing.T) {
	const who = "SHA256:made-up-client"
	d := newHandlerDaemon(t)
	key, _ := registerSession(t, d, "agent-0", true)

	d.handleSessionRevoke(mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}), caller{scope: ScopeAdmin, fingerprint: who})

	sess, err := d.store.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.HeartbeatRevoked) != 1 || sess.HeartbeatRevoked[0].By != who {
		t.Errorf("revoked = %d entries, want one by %s", len(sess.HeartbeatRevoked), who)
	}
	issued := d.events.Snapshot(events.Filter{Kind: events.KindHeartbeatRevokeIssued}, 0)
	if len(issued) != 1 || issued[0].Session != key || !strings.Contains(issued[0].Message, who) {
		t.Errorf("events = %+v, want one on %s naming %s", issued, key, who)
	}
}

func TestARevokeOfNoSessionIsAnError(t *testing.T) {
	d := newHandlerDaemon(t)
	resp := d.handleSessionRevoke(mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: "ws/nobody"}), outsideCaller())
	if resp.Error == "" {
		t.Error("revoking a session that is not there succeeded")
	}
	if n := ringKinds(d, events.KindHeartbeatRevokeIssued); n != 0 {
		t.Errorf("revoke issued events = %d, want none", n)
	}
}

func TestAnAdminMayRevoke(t *testing.T) {
	if !methodAllowedForScope(daemonrpc.MethodSessionRevoke, ScopeAdmin) {
		t.Error("an admin may not revoke")
	}
}

// Only the session's own token, used after its end, is a use after the end. A
// session still starting has not ended.
func TestOnlyTheSeatsOwnTokenCountsAsUsedAfterTheEnd(t *testing.T) {
	d := newHandlerDaemon(t)
	ended, _ := registerSession(t, d, "agent-0", true)
	starting, token := registerSession(t, d, "agent-1", true)
	for key, state := range map[string]api.SessionState{ended: api.SessionFailed, starting: api.SessionPending} {
		if err := d.store.UpdateSession(key, func(s *api.Session) error { s.State = state; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	beatAs(t, d, ended, "never-minted")
	if resp := beatAs(t, d, starting, token); resp.Error != "" {
		t.Fatalf("setup: the starting seat's beat was refused: %s", resp.Error)
	}
	if n := ringKinds(d, events.KindHeartbeatAfterEnd); n != 0 {
		t.Errorf("after-end events = %d, want none", n)
	}
}
