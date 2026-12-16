package daemon

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/requiretool"
)

func skipIfNoTmux(t *testing.T) {
	t.Helper()
	requiretool.Path(t, "tmux")
}

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

func TestDaemonLifecycle(t *testing.T) {
	skipIfNoTmux(t)
	requireSandboxExec(t)

	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}

	sock := testSocket(t, "lifecycle")
	t.Cleanup(func() {
		d.Stop()
		_ = os.Remove(sock)
	})

	if err := d.Start(sock); err != nil {
		t.Fatalf("start daemon: %v", err)
	}

	// Apply a manifest with roles
	manifest := `
[workspace]
name = "test-daemon"

[[team]]
name = "squad"

  [[team.role]]
  name = "worker"
  replicas = 2

    [team.role.runtime]
    command = "sleep"
    args = ["300"]
`
	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "apply",
		Params: mustMarshal(t, map[string]any{"manifest_data": []byte(manifest)}),
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("apply error: %s", resp.Error)
	}

	// Wait for reconciliation
	time.Sleep(500 * time.Millisecond)

	// Get sessions
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "sessions"}),
	})
	if err != nil {
		t.Fatalf("get sessions: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("get sessions error: %s", resp.Error)
	}

	var sessions []json.RawMessage
	if err := json.Unmarshal(resp.Result, &sessions); err != nil {
		t.Fatalf("unmarshal sessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(sessions))
	}

	// Get teams
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "teams"}),
	})
	if err != nil {
		t.Fatalf("get teams: %v", err)
	}
	var teams []json.RawMessage
	if err := json.Unmarshal(resp.Result, &teams); err != nil {
		t.Fatalf("unmarshal teams: %v", err)
	}
	if len(teams) != 1 {
		t.Fatalf("expected 1 team, got %d", len(teams))
	}

	// Scale down with role
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "scale",
		Params: mustMarshal(t, map[string]any{"team_key": "test-daemon/squad", "role": "worker", "replicas": 1}),
	})
	if err != nil {
		t.Fatalf("scale: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("scale error: %s", resp.Error)
	}

	time.Sleep(500 * time.Millisecond)

	// Verify scaled
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "sessions"}),
	})
	if err != nil {
		t.Fatalf("get after scale: %v", err)
	}
	if err := json.Unmarshal(resp.Result, &sessions); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Scale-down retires the excess seat with a handoff ask, so it stays
	// until its window ends; the seats not retiring are the ones kept.
	squad, err := d.store.GetTeam("test-daemon/squad")
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	if len(sessions)-len(squad.Retiring) != 1 || len(squad.Retiring) != 1 {
		t.Fatalf("expected 1 session kept and 1 retiring after scale, got %d sessions, %d retiring", len(sessions), len(squad.Retiring))
	}

	// Scale without role should error
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "scale",
		Params: mustMarshal(t, map[string]any{"team_key": "test-daemon/squad", "replicas": 3}),
	})
	if err != nil {
		t.Fatalf("scale without role: %v", err)
	}
	if resp.Error == "" {
		t.Fatal("expected error when scaling without role")
	}

	// Heartbeat — send context pressure for a running session
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "sessions"}),
	})
	if err != nil {
		t.Fatalf("get sessions for heartbeat: %v", err)
	}
	var sessionsForHB []struct {
		Name      string `json:"Name"`
		Workspace string `json:"Workspace"`
	}
	if err := json.Unmarshal(resp.Result, &sessionsForHB); err != nil {
		t.Fatalf("unmarshal sessions for heartbeat: %v", err)
	}
	if len(sessionsForHB) > 0 {
		sessionKey := sessionsForHB[0].Workspace + "/" + sessionsForHB[0].Name
		// The token never crosses the wire in a get response, which is
		// the point of it, so this in-process test reads it where the
		// spawned agent reads it from: the record marvel minted it into.
		spawned, gerr := d.store.GetSession(sessionKey)
		if gerr != nil {
			t.Fatalf("get session %s: %v", sessionKey, gerr)
		}
		resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
			Method: "heartbeat",
			Params: mustMarshal(t, map[string]any{
				"session_key":     sessionKey,
				"session_token":   spawned.HeartbeatToken,
				"context_percent": 55.5,
			}),
		})
		if err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
		if resp.Error != "" {
			t.Fatalf("heartbeat error: %s", resp.Error)
		}

		// Verify via describe
		resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
			Method: "describe",
			Params: mustMarshal(t, map[string]string{"resource_type": "session", "name": sessionKey}),
		})
		if err != nil {
			t.Fatalf("describe session: %v", err)
		}
		var described map[string]any
		_ = json.Unmarshal(resp.Result, &described)
		if cp, ok := described["ContextPercent"].(float64); !ok || cp != 55.5 {
			t.Fatalf("expected context_percent 55.5, got %v", described["ContextPercent"])
		}
	}

	// Run — create a one-off session
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "run",
		Params: mustMarshal(t, map[string]any{
			"workspace":       "test-daemon",
			"runtime_command": "sleep",
			"runtime_args":    []string{"300"},
		}),
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("run error: %s", resp.Error)
	}
	var runResult map[string]string
	_ = json.Unmarshal(resp.Result, &runResult)
	if runResult["status"] != "created" {
		t.Fatalf("expected status created, got %s", runResult["status"])
	}
	if runResult["session_key"] == "" {
		t.Fatal("expected session_key in run result")
	}

	// Shift — initiate a rolling shift
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "shift",
		Params: mustMarshal(t, map[string]any{"team_key": "test-daemon/squad"}),
	})
	if err != nil {
		t.Fatalf("shift: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("shift error: %s", resp.Error)
	}
	var shiftResult map[string]string
	_ = json.Unmarshal(resp.Result, &shiftResult)
	if shiftResult["status"] != "shift_initiated" {
		t.Fatalf("expected shift_initiated, got %s", shiftResult["status"])
	}

	// Wait for shift to complete (several reconcile ticks).
	time.Sleep(2 * time.Second)

	// Scale during shift should work now (shift should be complete).
	// But first, verify sessions exist with gen 2.
	_, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "sessions"}),
	})
	if err != nil {
		t.Fatalf("get after shift: %v", err)
	}

	// Delete workspace
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "delete",
		Params: mustMarshal(t, map[string]string{"resource_type": "workspace", "name": "test-daemon"}),
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("delete error: %s", resp.Error)
	}

	// Verify cascade: teams and sessions from the deleted workspace must be
	// gone so the reconciler doesn't respawn sessions against orphan teams.
	// See ArcavenAE/marvel#15.
	time.Sleep(500 * time.Millisecond)

	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "teams"}),
	})
	if err != nil {
		t.Fatalf("get teams after delete workspace: %v", err)
	}
	var teamsAfter []json.RawMessage
	if err := json.Unmarshal(resp.Result, &teamsAfter); err != nil {
		t.Fatalf("unmarshal teams after delete: %v", err)
	}
	if len(teamsAfter) != 0 {
		t.Fatalf("expected 0 teams after delete workspace, got %d", len(teamsAfter))
	}

	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "sessions"}),
	})
	if err != nil {
		t.Fatalf("get sessions after delete workspace: %v", err)
	}
	var sessionsAfter []json.RawMessage
	if err := json.Unmarshal(resp.Result, &sessionsAfter); err != nil {
		t.Fatalf("unmarshal sessions after delete: %v", err)
	}
	if len(sessionsAfter) != 0 {
		t.Fatalf("expected 0 sessions after delete workspace, got %d", len(sessionsAfter))
	}
}

// startTestDaemon brings up a daemon on a per-test Unix socket with one
// running session (sleep 300 in a generic adapter) and returns the
// session key, socket, and a teardown func. The session's tmux pane is
// alive, so inject/capture/ReapDead have something to hit.
//
// The daemon's log ring is wired as one of the log.SetOutput writers so
// tests exercising 'logs' RPC see real startup log lines. Production
// does this in cmd/marvel/main.go; tests do it here.
func startTestDaemon(t *testing.T, workspace string) (sessionKey, sock string, teardown func()) {
	t.Helper()
	skipIfNoTmux(t)
	requireSandboxExec(t)

	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}

	// Restore the default log output when the test ends so we don't
	// leak the ring-buffer sink into sibling tests.
	prevLogFlags := log.Flags()
	log.SetOutput(io.MultiWriter(d.LogBuffer(), os.Stderr))
	origRestore := func() {
		log.SetOutput(os.Stderr)
		log.SetFlags(prevLogFlags)
	}

	sock = testSocket(t, workspace)
	if err := d.Start(sock); err != nil {
		origRestore()
		t.Fatalf("start daemon: %v", err)
	}
	teardown = func() {
		d.Stop()
		_ = os.Remove(sock)
		origRestore()
	}

	manifest := `
[workspace]
name = "` + workspace + `"

[[team]]
name = "squad"

  [[team.role]]
  name = "worker"
  replicas = 1

    [team.role.runtime]
    command = "sleep"
    args = ["300"]
`
	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "apply",
		Params: mustMarshal(t, map[string]any{"manifest_data": []byte(manifest)}),
	})
	if err != nil || resp.Error != "" {
		teardown()
		t.Fatalf("apply: err=%v resp.Error=%q", err, resp.Error)
	}
	// Wait for reconciliation to create the session + pane.
	time.Sleep(600 * time.Millisecond)

	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "sessions"}),
	})
	if err != nil || resp.Error != "" {
		teardown()
		t.Fatalf("get sessions: err=%v resp.Error=%q", err, resp.Error)
	}
	var sessions []struct {
		Name      string
		Workspace string
		PaneID    string
	}
	if err := json.Unmarshal(resp.Result, &sessions); err != nil {
		teardown()
		t.Fatalf("unmarshal sessions: %v", err)
	}
	if len(sessions) == 0 {
		teardown()
		t.Fatal("expected at least one session after apply")
	}
	sessionKey = sessions[0].Workspace + "/" + sessions[0].Name
	return sessionKey, sock, teardown
}

func TestHandleInjectCapture(t *testing.T) {
	sessionKey, sock, teardown := startTestDaemon(t, "test-inject")
	t.Cleanup(teardown)

	// Inject text into the session's pane. The sleep process ignores
	// stdin so the text sits in the tty buffer — capture-pane will
	// still render it as input characters on the pane.
	marker := "XXXX-INJECT-MARKER-" + t.Name()
	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "inject",
		Params: mustMarshal(t, map[string]any{
			"session_key": sessionKey,
			"text":        marker,
			"literal":     true,
		}),
	})
	if err != nil {
		t.Fatalf("inject: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("inject error: %s", resp.Error)
	}
	var injectResult map[string]string
	_ = json.Unmarshal(resp.Result, &injectResult)
	if injectResult["status"] != "injected" {
		t.Fatalf("expected status injected, got %s", injectResult["status"])
	}

	// tmux send-keys + capture is eventually-consistent; give it a beat.
	time.Sleep(200 * time.Millisecond)

	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "capture",
		Params: mustMarshal(t, map[string]any{"session_key": sessionKey}),
	})
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("capture error: %s", resp.Error)
	}
	var captureResult map[string]string
	_ = json.Unmarshal(resp.Result, &captureResult)
	if captureResult["status"] != "captured" {
		t.Fatalf("expected status captured, got %s", captureResult["status"])
	}
	if !strings.Contains(captureResult["content"], marker) {
		t.Fatalf("expected captured content to contain %q, got: %q", marker, captureResult["content"])
	}
}

func TestHandleInjectUnknownSession(t *testing.T) {
	_, sock, teardown := startTestDaemon(t, "test-inject-err")
	t.Cleanup(teardown)

	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "inject",
		Params: mustMarshal(t, map[string]any{
			"session_key": "does-not-exist/nobody-0",
			"text":        "hello",
		}),
	})
	if err != nil {
		t.Fatalf("inject: %v", err)
	}
	if resp.Error == "" {
		t.Fatal("expected error injecting into unknown session")
	}
}

func TestHandleLogs(t *testing.T) {
	_, sock, teardown := startTestDaemon(t, "test-logs")
	t.Cleanup(teardown)

	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "logs",
		Params: mustMarshal(t, map[string]any{"n": 100}),
	})
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("logs error: %s", resp.Error)
	}
	var result daemonrpc.LogsResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal logs: %v", err)
	}
	if len(result.Lines) == 0 {
		t.Fatal("expected at least one log line from daemon startup")
	}
	// The daemon prints 'marvel daemon listening on ...' on Start —
	// the ring buffer should have it.
	var sawListening bool
	for _, line := range result.Lines {
		if strings.Contains(line, "marvel daemon listening on") {
			sawListening = true
			break
		}
	}
	if !sawListening {
		t.Fatalf("expected listening log line; got %d lines, first: %q", len(result.Lines), result.Lines[0])
	}
}

func TestHandleLogsDefaultN(t *testing.T) {
	_, sock, teardown := startTestDaemon(t, "test-logs-default")
	t.Cleanup(teardown)

	// No params — should default to the full ring.
	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{Method: "logs"})
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	if resp.Error != "" {
		t.Fatalf("logs error: %s", resp.Error)
	}
	var result daemonrpc.LogsResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal logs: %v", err)
	}
	if len(result.Lines) == 0 {
		t.Fatal("expected at least one log line with no params")
	}
}

// TestHandleApplyRuntimePreflight: manifest with a missing runtime
// binary must be rejected at apply time, not silently accepted to
// become a silent pane-dies-immediately restart loop later.
// See ArcavenAE/marvel#9.
func TestHandleApplyRuntimePreflight(t *testing.T) {
	_, sock, teardown := startTestDaemon(t, "test-apply-preflight")
	t.Cleanup(teardown)

	manifest := `
workspace:
  name: preflight-bad
teams:
  - name: squad
    roles:
      - name: worker
        replicas: 1
        runtime:
          command: no-such-binary-marvel-preflight-9xyz
`
	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "apply",
		Params: mustMarshal(t, map[string]any{"manifest_data": []byte(manifest)}),
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if resp.Error == "" {
		t.Fatal("expected error from apply with missing runtime binary")
	}
	if !strings.Contains(resp.Error, "pre-flight") {
		t.Fatalf("expected pre-flight in error, got: %s", resp.Error)
	}

	// The rejected manifest must not have created any store state.
	resp, err = daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "get",
		Params: mustMarshal(t, map[string]string{"resource_type": "workspaces"}),
	})
	if err != nil {
		t.Fatalf("get workspaces: %v", err)
	}
	if strings.Contains(string(resp.Result), "preflight-bad") {
		t.Fatalf("preflight-bad workspace should not exist: %s", string(resp.Result))
	}
}

// TestDaemonRefusesTCP: a TCP address would serve every connection as the
// local admin, so Start refuses it before it binds anything. The unix socket
// path, which every other test in this package starts on, is the control.
func TestDaemonRefusesTCP(t *testing.T) {
	skipIfNoTmux(t)

	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	t.Cleanup(func() {
		d.Stop()
	})

	for _, addr := range []string{"127.0.0.1:0", "0.0.0.0:9090", ":9090"} {
		err := d.Start(addr)
		if err == nil {
			t.Fatalf("Start(%q) = nil, want a refusal", addr)
		}
		if !strings.Contains(err.Error(), "unix socket") {
			t.Errorf("Start(%q) = %q, want it to point at a unix socket", addr, err)
		}
		if d.listener != nil {
			t.Fatalf("Start(%q) left a listener bound", addr)
		}
	}
}

// TestDetachThenRestartAdoptsSessions is the recovery contract for
// aae-orc-1aoe: a graceful stop must leave as much behind as a kill -9
// does. The daemon detaches, its agent's pane keeps running, and the
// next daemon start over the same state file adopts that pane instead of
// spawning a replacement.
//
// Before the detach/teardown split, Stop deleted every session and
// killed every pane before closing bolt, so this scenario could only
// ever be reached by killing the daemon ungracefully.
func TestDetachThenRestartAdoptsSessions(t *testing.T) {
	skipIfNoTmux(t)
	requireSandboxExec(t)

	boltPath := filepath.Join(t.TempDir(), "marvel.bolt")
	ws := "test-detach-adopt"
	manifest := `
[workspace]
name = "` + ws + `"

[[team]]
name = "squad"

  [[team.role]]
  name = "worker"
  replicas = 1

    [team.role.runtime]
    command = "sleep"
    args = ["300"]
`

	d1, err := NewWithOptions(Options{StateBolt: boltPath})
	if err != nil {
		t.Fatalf("new daemon #1: %v", err)
	}
	sock1 := testSocket(t, "detach-1")
	if err := d1.Start(sock1); err != nil {
		t.Fatalf("start daemon #1: %v", err)
	}
	// Whatever happens below, don't leave the workspace's panes behind
	// for sibling tests.
	t.Cleanup(func() {
		_ = d1.driver.KillSession("marvel-" + ws)
		_ = os.Remove(sock1)
	})

	resp, err := daemonrpc.SendRequest(sock1, daemonrpc.Request{
		Method: "apply",
		Params: mustMarshal(t, map[string]any{"manifest_data": []byte(manifest)}),
	})
	if err != nil || resp.Error != "" {
		t.Fatalf("apply: err=%v resp.Error=%q", err, resp.Error)
	}
	time.Sleep(600 * time.Millisecond)

	before := d1.store.ListSessionsByTeam(ws, "squad")
	if len(before) != 1 {
		t.Fatalf("expected 1 session before detach, got %d", len(before))
	}
	sessKey := before[0].Key()
	paneID := before[0].PaneID
	if paneID == "" {
		t.Fatal("expected the session to have a pane before detach")
	}

	d1.Detach()

	// The pane the agent runs in must be untouched: this is the whole
	// difference between detach and teardown.
	if !d1.driver.HasPane(paneID) {
		t.Fatalf("pane %s was killed by Detach", paneID)
	}

	d2, err := NewWithOptions(Options{StateBolt: boltPath})
	if err != nil {
		t.Fatalf("new daemon #2: %v", err)
	}
	sock2 := testSocket(t, "detach-2")
	t.Cleanup(func() {
		d2.Stop()
		_ = os.Remove(sock2)
	})

	// Rehydrated intent must name the same pane, or AdoptOrKill has
	// nothing to match on and kills it.
	rehydrated, err := d2.store.GetSession(sessKey)
	if err != nil {
		t.Fatalf("session %s did not survive detach: %v", sessKey, err)
	}
	if rehydrated.PaneID != paneID {
		t.Fatalf("rehydrated PaneID: want %s, got %s", paneID, rehydrated.PaneID)
	}

	if err := d2.Start(sock2); err != nil {
		t.Fatalf("start daemon #2: %v", err)
	}
	if !d2.driver.HasPane(paneID) {
		t.Fatalf("pane %s was killed on restart instead of adopted", paneID)
	}

	// Give the reconciler a few ticks: the adopted session already
	// satisfies the role's replica count, so nothing new should spawn.
	time.Sleep(3 * ReconcileInterval)
	after := d2.store.ListSessionsByTeam(ws, "squad")
	if len(after) != 1 {
		t.Fatalf("expected 1 session after restart, got %d: %+v", len(after), after)
	}
	if after[0].PaneID != paneID {
		t.Fatalf("session was replaced rather than adopted: pane %s -> %s", paneID, after[0].PaneID)
	}
	if !d2.driver.HasPane(paneID) {
		t.Fatalf("pane %s died during reconciliation after adoption", paneID)
	}
}

// TestStopTeardownStillDestroys guards the escape hatch: --teardown
// keeps the old behavior, so an operator who wants the machine clean
// still gets it and a restart has nothing to adopt.
func TestStopTeardownStillDestroys(t *testing.T) {
	skipIfNoTmux(t)

	boltPath := filepath.Join(t.TempDir(), "marvel.bolt")
	ws := "test-teardown"
	manifest := `
[workspace]
name = "` + ws + `"

[[team]]
name = "squad"

  [[team.role]]
  name = "worker"
  replicas = 1

    [team.role.runtime]
    command = "sleep"
    args = ["300"]
`

	d, err := NewWithOptions(Options{StateBolt: boltPath})
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	sock := testSocket(t, "teardown")
	if err := d.Start(sock); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = d.driver.KillSession("marvel-" + ws)
		_ = os.Remove(sock)
	})

	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "apply",
		Params: mustMarshal(t, map[string]any{"manifest_data": []byte(manifest)}),
	})
	if err != nil || resp.Error != "" {
		t.Fatalf("apply: err=%v resp.Error=%q", err, resp.Error)
	}
	time.Sleep(600 * time.Millisecond)

	sessions := d.store.ListSessionsByTeam(ws, "squad")
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	paneID := sessions[0].PaneID

	d.Stop()

	if d.driver.HasPane(paneID) {
		t.Fatalf("pane %s survived teardown", paneID)
	}
	if d.driver.HasSession("marvel-" + ws) {
		t.Fatal("workspace tmux session survived teardown")
	}
	if got := len(d.store.ListSessions()); got != 0 {
		t.Fatalf("expected 0 sessions after teardown, got %d", got)
	}
}

// TestStopModeDefaultsToDetach pins the RPC surface: a client that
// sends no params, including any built before the flag existed, gets a
// detach, never a teardown. handleStop itself is not called here; its
// goroutine exits the process, so the two tests above cover it.
func TestStopModeDefaultsToDetach(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		params   json.RawMessage
		teardown bool
		mode     string
	}{
		{"absent", nil, false, "detach"},
		{"empty object", json.RawMessage(`{}`), false, "detach"},
		{"explicit false", json.RawMessage(`{"teardown":false}`), false, "detach"},
		{"explicit true", json.RawMessage(`{"teardown":true}`), true, "teardown"},
	}
	for _, tc := range cases {
		teardown, mode, err := stopMode(tc.params)
		if err != nil {
			t.Errorf("%s: stopMode: %v", tc.name, err)
			continue
		}
		if teardown != tc.teardown || mode != tc.mode {
			t.Errorf("%s: got (%v, %q), want (%v, %q)", tc.name, teardown, mode, tc.teardown, tc.mode)
		}
	}
	if _, _, err := stopMode(json.RawMessage(`{`)); err == nil {
		t.Error("expected an error on malformed params")
	}
}

// reexecManifest is the one-worker fixture the self-update tests apply,
// matching the shape startTestDaemon and the detach test use.
func reexecManifest(ws string) string {
	return `
[workspace]
name = "` + ws + `"

[[team]]
name = "squad"

  [[team.role]]
  name = "worker"
  replicas = 1

    [team.role.runtime]
    command = "sleep"
    args = ["300"]
`
}

// TestReexecCheckpointsStateBeforeExec is contract (a): the durable
// record is flushed and the bolt file released before the exec syscall
// is attempted, and the agent's pane is left running for the successor.
// A fake exec stands in for syscall.Exec and inspects the on-disk state
// at the instant the real exec would fire.
func TestReexecCheckpointsStateBeforeExec(t *testing.T) {
	skipIfNoTmux(t)
	requireSandboxExec(t)

	boltPath := filepath.Join(t.TempDir(), "marvel.bolt")
	ws := "test-reexec-checkpoint"

	d, err := NewWithOptions(Options{StateBolt: boltPath})
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	sock := testSocket(t, "reexec-cp")
	if err := d.Start(sock); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = d.driver.KillSession("marvel-" + ws)
		_ = os.Remove(sock)
	})

	resp, err := daemonrpc.SendRequest(sock, daemonrpc.Request{
		Method: "apply",
		Params: mustMarshal(t, map[string]any{"manifest_data": []byte(reexecManifest(ws))}),
	})
	if err != nil || resp.Error != "" {
		t.Fatalf("apply: err=%v resp.Error=%q", err, resp.Error)
	}
	time.Sleep(600 * time.Millisecond)

	before := d.store.ListSessionsByTeam(ws, "squad")
	if len(before) != 1 {
		t.Fatalf("expected 1 session before reexec, got %d", len(before))
	}
	sessKey := before[0].Key()
	paneID := before[0].PaneID
	if paneID == "" {
		t.Fatal("expected the session to have a pane before reexec")
	}

	var (
		execCalled bool
		gotArgv0   string
		gotArgv    []string
	)
	d.reexec = func(argv0 string, argv []string, _ []string) error {
		execCalled = true
		gotArgv0 = argv0
		gotArgv = argv

		// The bolt file must be released before exec, or the successor's
		// OpenBolt would block on bbolt's exclusive lock.
		if bp := d.store.BoltPath(); bp != "" {
			t.Errorf("bolt still open at exec time: %q", bp)
		}
		// The record must be durable before exec: a fresh Store opening
		// the same file rehydrates the applied session.
		verify := api.NewStore()
		if oerr := verify.OpenBolt(boltPath); oerr != nil {
			t.Errorf("reopen bolt at exec time: %v", oerr)
			return nil
		}
		defer func() { _ = verify.CloseBolt() }()
		if _, gerr := verify.GetSession(sessKey); gerr != nil {
			t.Errorf("session %s not durable before exec: %v", sessKey, gerr)
		}
		return nil
	}

	if err := d.Reexec(); err != nil {
		t.Fatalf("Reexec: %v", err)
	}
	if !execCalled {
		t.Fatal("exec was never attempted")
	}
	want, err := selfExecPath()
	if err != nil {
		t.Fatalf("selfExecPath: %v", err)
	}
	if gotArgv0 != want {
		t.Errorf("exec argv0: want %q, got %q", want, gotArgv0)
	}
	if len(gotArgv) == 0 || gotArgv[0] != os.Args[0] {
		t.Errorf("exec argv should preserve os.Args, got %v", gotArgv)
	}
	// The pane the agent runs in must survive, exactly as it does on Detach.
	if !d.driver.HasPane(paneID) {
		t.Fatalf("pane %s was killed by Reexec", paneID)
	}
}

// TestReexecLeavesPanesForSuccessorToAdopt is contract (b): after a
// re-exec, a fresh daemon over the same state file adopts the still-
// running pane instead of spawning a replacement. This is the #73
// detach/adopt recovery contract driven by Reexec rather than Detach.
func TestReexecLeavesPanesForSuccessorToAdopt(t *testing.T) {
	skipIfNoTmux(t)
	requireSandboxExec(t)

	boltPath := filepath.Join(t.TempDir(), "marvel.bolt")
	ws := "test-reexec-adopt"

	d1, err := NewWithOptions(Options{StateBolt: boltPath})
	if err != nil {
		t.Fatalf("new daemon #1: %v", err)
	}
	sock1 := testSocket(t, "reexec-1")
	if err := d1.Start(sock1); err != nil {
		t.Fatalf("start daemon #1: %v", err)
	}
	t.Cleanup(func() {
		_ = d1.driver.KillSession("marvel-" + ws)
		_ = os.Remove(sock1)
	})

	resp, err := daemonrpc.SendRequest(sock1, daemonrpc.Request{
		Method: "apply",
		Params: mustMarshal(t, map[string]any{"manifest_data": []byte(reexecManifest(ws))}),
	})
	if err != nil || resp.Error != "" {
		t.Fatalf("apply: err=%v resp.Error=%q", err, resp.Error)
	}
	time.Sleep(600 * time.Millisecond)

	before := d1.store.ListSessionsByTeam(ws, "squad")
	if len(before) != 1 {
		t.Fatalf("expected 1 session before reexec, got %d", len(before))
	}
	sessKey := before[0].Key()
	paneID := before[0].PaneID
	if paneID == "" {
		t.Fatal("expected the session to have a pane before reexec")
	}

	// Stand in for syscall.Exec: the real call never returns, so a nil
	// return models a successful hand-off. The detach inside Reexec has
	// already run by the time this fires.
	d1.reexec = func(_ string, _ []string, _ []string) error { return nil }
	if err := d1.Reexec(); err != nil {
		t.Fatalf("Reexec: %v", err)
	}
	if !d1.driver.HasPane(paneID) {
		t.Fatalf("pane %s was killed by Reexec", paneID)
	}

	d2, err := NewWithOptions(Options{StateBolt: boltPath})
	if err != nil {
		t.Fatalf("new daemon #2: %v", err)
	}
	sock2 := testSocket(t, "reexec-2")
	t.Cleanup(func() {
		d2.Stop()
		_ = os.Remove(sock2)
	})

	rehydrated, err := d2.store.GetSession(sessKey)
	if err != nil {
		t.Fatalf("session %s did not survive reexec: %v", sessKey, err)
	}
	if rehydrated.PaneID != paneID {
		t.Fatalf("rehydrated PaneID: want %s, got %s", paneID, rehydrated.PaneID)
	}

	if err := d2.Start(sock2); err != nil {
		t.Fatalf("start daemon #2: %v", err)
	}
	if !d2.driver.HasPane(paneID) {
		t.Fatalf("pane %s was killed on restart instead of adopted", paneID)
	}

	time.Sleep(3 * ReconcileInterval)
	after := d2.store.ListSessionsByTeam(ws, "squad")
	if len(after) != 1 {
		t.Fatalf("expected 1 session after reexec, got %d: %+v", len(after), after)
	}
	if after[0].PaneID != paneID {
		t.Fatalf("session was replaced rather than adopted: pane %s -> %s", paneID, after[0].PaneID)
	}
}

// TestDispatchReexecPlumbing is contract (c): the reexec RPC routes to
// handleReexec, returns the reexec status without erroring, and its
// background goroutine invokes the exec primitive with the resolved
// binary path and preserved argv. A fake exec keeps the process alive.
func TestDispatchReexecPlumbing(t *testing.T) {
	skipIfNoTmux(t)

	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	// In-memory only, never Started: Reexec's Detach is a no-op and the
	// fake exec returns without replacing the process.
	type execCall struct {
		argv0 string
		argv  []string
	}
	calls := make(chan execCall, 1)
	d.reexec = func(argv0 string, argv []string, _ []string) error {
		calls <- execCall{argv0: argv0, argv: argv}
		return nil
	}

	resp := d.dispatch(daemonrpc.Request{Method: "reexec"})
	if resp.Error != "" {
		t.Fatalf("reexec dispatch error: %s", resp.Error)
	}
	var result map[string]string
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal reexec result: %v", err)
	}
	if result["status"] != "reexec" {
		t.Errorf("status: want %q, got %q", "reexec", result["status"])
	}
	if result["binary"] == "" {
		t.Error("expected a resolved binary path in the response")
	}

	want, err := selfExecPath()
	if err != nil {
		t.Fatalf("selfExecPath: %v", err)
	}
	select {
	case got := <-calls:
		if got.argv0 != want {
			t.Errorf("exec argv0: want %q, got %q", want, got.argv0)
		}
		if len(got.argv) == 0 || got.argv[0] != os.Args[0] {
			t.Errorf("exec argv should preserve os.Args, got %v", got.argv)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exec primitive was not invoked by the reexec goroutine")
	}
}

func TestCleanExecPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "/usr/local/bin/marvel", "/usr/local/bin/marvel"},
		{"deleted suffix", "/usr/local/bin/marvel (deleted)", "/usr/local/bin/marvel"},
		{"space in path but not deleted", "/opt/my apps/marvel", "/opt/my apps/marvel"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanExecPath(tc.in); got != tc.want {
				t.Errorf("cleanExecPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCaptureBounds(t *testing.T) {
	iptr := func(v int) *int { return &v }
	tests := []struct {
		name       string
		params     daemonrpc.CaptureParams
		wantStart  int
		wantEnd    int
		wantRanged bool
	}{
		{"neither bound: visible capture", daemonrpc.CaptureParams{}, 0, 0, false},
		{"start only: end defaults to bottom of visible, not -E 0", daemonrpc.CaptureParams{Start: iptr(-200)}, -200, captureVisibleEnd, true},
		{"end only: start defaults to top of visible", daemonrpc.CaptureParams{End: iptr(5)}, 0, 5, true},
		{"both bounds pass through", daemonrpc.CaptureParams{Start: iptr(-100), End: iptr(10)}, -100, 10, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end, ranged := captureBounds(tt.params)
			if ranged != tt.wantRanged {
				t.Fatalf("ranged = %v, want %v", ranged, tt.wantRanged)
			}
			if !ranged {
				return
			}
			if start != tt.wantStart || end != tt.wantEnd {
				t.Fatalf("bounds = (%d, %d), want (%d, %d)", start, end, tt.wantStart, tt.wantEnd)
			}
		})
	}
}

// TestRunRefusesAnUnaddressableName: handleRun takes the workspace, team and
// role from the request, so the same rule as the manifest parse applies, before
// anything is created. The defaults (default/adhoc/adhoc) are control.
func TestRunRefusesAnUnaddressableName(t *testing.T) {
	skipIfNoTmux(t)
	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	t.Cleanup(func() { d.Stop() })

	for name, p := range map[string]map[string]string{
		"workspace dot-dot": {"workspace": ".."},
		"workspace slash":   {"workspace": "a/b"},
		"team slash":        {"team": "../x"},
		"role backslash":    {"role": `a\b`},
		"workspace in caps": {"workspace": "Proj"},
	} {
		p["runtime_command"] = "true"
		resp := d.handleRun(mustMarshal(t, p))
		if resp.Error == "" || !strings.Contains(resp.Error, "name") {
			t.Errorf("%s: handleRun answered %q, want a refusal naming the bad name", name, resp.Error)
		}
	}
	if got := d.store.ListSessions(); len(got) != 0 {
		t.Errorf("a refused run left %d sessions", len(got))
	}
}
