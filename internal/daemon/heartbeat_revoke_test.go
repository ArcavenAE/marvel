package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// outsideCaller is a local caller the daemon classed as outside every pane,
// the only local class a revoke is served to.
func outsideCaller() caller {
	c := localCaller()
	c.seen = callerClass{class: classOutside}
	return c
}

func revokeSeat(t *testing.T, d *Daemon, key string) {
	t.Helper()
	resp := d.handleSessionRevoke(mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}), outsideCaller())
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

// A revoke that is in force but not saved reaches the caller as an error, and
// the daemon's own log names the seat and the caller.
func TestARevokeThatIsNotSavedIsLogged(t *testing.T) {
	const who = "SHA256:made-up-client"
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)
	if err := d.store.OpenBolt(filepath.Join(t.TempDir(), "state.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.store.CloseBolt() })
	d.store.FailWritesForTest(func() error { return errors.New("disk full") })
	var logs bytes.Buffer
	was := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(was) })

	resp := d.handleSessionRevoke(mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}), caller{scope: ScopeAdmin, fingerprint: who})

	if resp.Error == "" {
		t.Errorf("a revoke that was not saved answered as a success")
	}
	if got := logs.String(); !strings.Contains(got, key) || !strings.Contains(got, who) {
		t.Errorf("log = %q, want a line naming %s and %s", got, key, who)
	}
	if secretShape.MatchString(logs.String()) {
		t.Errorf("the log carries a token or a hash")
	}
	if resp := beatAs(t, d, key, token); resp.Code != daemonrpc.CodeHeartbeatRevoked {
		t.Errorf("beat with the old token = code %q, want revoked in this daemon", resp.Code)
	}
}

// A revoke answers with the session's state, and with why a shift would not
// replace the seat when it would not.
func TestARevokeSaysWhetherTheSeatCanBeReplaced(t *testing.T) {
	d := newHandlerDaemon(t)
	if err := d.store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateTeam(&api.Team{Name: "squad", Workspace: "ws", Roles: []api.Role{
		{Name: "worker", Replicas: 1, Runtime: api.Runtime{Name: "simulator", Command: "simulator"}},
		{Name: "batch", Replicas: 1, Runtime: api.Runtime{Name: "simulator", Command: "simulator", Mode: api.RuntimeModeHeadless}},
	}}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		change  func(*api.Session)
		state   string
		replace bool
	}{
		{"an ordinary seat", func(*api.Session) {}, "running", true},
		{"no team", func(s *api.Session) { s.Team = "" }, "running", false},
		{"ended", func(s *api.Session) { s.State = api.SessionFailed }, "failed", false},
		{"ending", func(s *api.Session) { s.Ending = true }, "ending", true},
		{"a role that is not replaced", func(s *api.Session) { s.Role = "batch" }, "running", false},
	}
	for i, c := range cases {
		key, _ := registerSession(t, d, fmt.Sprintf("agent-%d", i), true)
		if err := d.store.UpdateSession(key, func(s *api.Session) error { c.change(s); return nil }); err != nil {
			t.Fatal(err)
		}
		resp := d.handleSessionRevoke(mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}), outsideCaller())
		var got daemonrpc.SessionRevokeResult
		if err := json.Unmarshal(resp.Result, &got); err != nil {
			t.Fatalf("%s: %v (%s)", c.name, err, resp.Error)
		}
		if got.State != c.state || (got.NoReplace == "") != c.replace {
			t.Errorf("%s: state %q, no replace %q; want state %q, replaceable %t", c.name, got.State, got.NoReplace, c.state, c.replace)
		}
	}
}

// A reading refused for its time is not a use of the token.
func TestARefusedReadingTimeRecordsNoUseAfterEnd(t *testing.T) {
	d := newHandlerDaemon(t)
	key, token := registerSession(t, d, "agent-0", true)
	if err := d.store.UpdateSession(key, func(s *api.Session) error { s.State = api.SessionFailed; return nil }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	req := api.AccountLimitsRequest{
		Session: key, SessionToken: token, ObservedAt: now.Add(48 * time.Hour),
		Windows: []api.AccountWindow{{Name: "seven_day", UsedPercent: acctPct(42)}},
	}

	if resp := d.recordAccountLimits(req, now); resp.Error == "" {
		t.Fatalf("setup: a time two days ahead was accepted")
	}
	if n := ringKinds(d, events.KindHeartbeatAfterEnd); n != 0 {
		t.Errorf("after-end events after a refused reading = %d, want none", n)
	}
	req.ObservedAt = now
	if resp := d.recordAccountLimits(req, now); resp.Error != "" {
		t.Fatalf("setup: a good reading was refused: %s", resp.Error)
	}
	if n := ringKinds(d, events.KindHeartbeatAfterEnd); n != 1 {
		t.Errorf("after-end events after a good reading = %d, want 1", n)
	}
}

// The events name the command for a revoked seat and say when a use counts.
func TestTheTokenEventsSayWhatToDoAndWhen(t *testing.T) {
	d := newHandlerDaemon(t)
	revoked, token := registerSession(t, d, "agent-0", true)
	revokeSeat(t, d, revoked)
	beatAs(t, d, revoked, token)
	ended, endedToken := registerSession(t, d, "agent-1", true)
	if err := d.store.UpdateSession(ended, func(s *api.Session) error { s.Ending = true; return nil }); err != nil {
		t.Fatal(err)
	}
	beatAs(t, d, ended, endedToken)

	for kind, want := range map[events.Kind]string{
		events.KindHeartbeatRevoked:  "marvel shift --no-handoff",
		events.KindHeartbeatAfterEnd: "or while it was ending",
	} {
		got := d.events.Snapshot(events.Filter{Kind: kind}, 0)
		if len(got) != 1 || !strings.Contains(got[0].Message, want) {
			t.Errorf("%s events = %v, want one that says %q", kind, got, want)
		}
	}
}
