package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

func backendManager(t *testing.T) *Manager {
	t.Helper()
	mgr := overrideManager(t)
	mgr.BackendOverlayDir = filepath.Join(t.TempDir(), "backend")
	return mgr
}

// A shell run with -c reads its own command text and drops the flags marvel
// appends, so a backend there cannot be passed.
func TestBackendBehindAShellIsRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		args    []string
		refused bool
	}{
		{"sh -c with its own settings", "sh", []string{"-c", "claude --settings /x.json"}, true},
		{"sh -c in the command", "sh -c 'claude'", nil, true},
		{"a shell by path", "/bin/bash", []string{"-c", "claude"}, true},
		{"joined flags", "zsh", []string{"-lc", "claude"}, true},
		{"a prompt that mentions it", "claude", []string{"--append-system-prompt", "run sh -c with --settings"}, false},
		{"claude's own -c", "claude", []string{"-c"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr := backendManager(t)
			sess := sessionFor("worker", "claude")
			sess.Runtime.Backend = "bedrock"
			sess.Runtime.Command, sess.Runtime.Args = tc.command, tc.args
			plan := mgr.planLaunch(sess)
			_, err := mgr.applyBackendOverlay(sess, &plan)
			if tc.refused != (err != nil) {
				t.Errorf("applyBackendOverlay = %v (command %q), want refused %t", err, plan.command, tc.refused)
			}
		})
	}
}

// launchedBackendSeat launches a bedrock seat with a statusline feed and stores
// its running row.
func launchedBackendSeat(t *testing.T, mgr *Manager) *api.Session {
	t.Helper()
	sess := sessionFor("worker", "claude")
	sess.Runtime.Backend = "bedrock"
	sess.Runtime.ContextFeed = api.ContextFeedStatusline
	plan := mgr.planLaunch(sess)
	if _, err := mgr.applyBackendOverlay(sess, &plan); err != nil {
		t.Fatalf("applyBackendOverlay: %v", err)
	}
	sess.State = api.SessionRunning
	return sess
}

// An overlay file with no env to merge cannot rewrite a running seat's file.
func TestReprojectLeavesTheFileWhenTheOverlayHasNoEnv(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`null`, `{}`, `{"env":"x"}`, `{"env":{"FOO":"x"}}`, `{"env":{"A":1}}`} {
		t.Run(content, func(t *testing.T) {
			t.Parallel()
			mgr := backendManager(t)
			sess := launchedBackendSeat(t, mgr)
			if err := mgr.store.CreateSession(sess); err != nil {
				t.Fatalf("store the session: %v", err)
			}
			before, err := os.ReadFile(sess.ProjectionPath)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if err := os.WriteFile(mgr.backendOverlayPath(sess.Key()), []byte(content), 0o600); err != nil {
				t.Fatalf("write the overlay: %v", err)
			}
			mgr.Reproject()
			after, err := os.ReadFile(sess.ProjectionPath)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(after) != string(before) {
				t.Errorf("the file changed:\n%s", after)
			}
		})
	}
}

// A seat that was never handed the file does not have a backend written into
// it by a re-projection.
func TestReprojectWritesNoBackendForASeatNeverHandedIt(t *testing.T) {
	t.Parallel()
	mgr := backendManager(t)
	sess := launchedBackendSeat(t, mgr)
	// The record of a seat launched before marvel passed the file.
	sess.BackendOverlayPath = mgr.backendOverlayPath(sess.Key())
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatalf("store the session: %v", err)
	}
	if err := os.WriteFile(sess.ProjectionPath, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	mgr.Reproject()
	raw, err := os.ReadFile(sess.ProjectionPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if env := passedFileEnv(t, sess); env["CLAUDE_CODE_USE_BEDROCK"] != nil {
		t.Errorf("the backend was written into the file: %s", raw)
	}
}

// An account that sets a backend selector overrides the role's: the file
// selects the account's backend and not both.
func TestAccountSelectorReplacesTheRolesInTheFile(t *testing.T) {
	t.Parallel()
	mgr := backendManager(t)
	if err := mgr.store.PutAccount(&api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CODE_USE_VERTEX": "1"}}); err != nil {
		t.Fatalf("put account: %v", err)
	}
	putOverride(t, mgr)
	sess := launchedBackendSeat(t, mgr)
	env := passedFileEnv(t, sess)
	if env["CLAUDE_CODE_USE_VERTEX"] != "1" || env["CLAUDE_CODE_USE_BEDROCK"] != "0" {
		t.Errorf("file selects vertex=%v bedrock=%v, want the account's vertex alone", env["CLAUDE_CODE_USE_VERTEX"], env["CLAUDE_CODE_USE_BEDROCK"])
	}
}

// A selector the account sets to a value marvel reads as off does not turn the
// role's backend off.
func TestAccountSelectorThatIsOffKeepsTheRoles(t *testing.T) {
	t.Parallel()
	for value, on := range map[string]bool{"false": false, "no": false, "off": false, "true": true} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			mgr := backendManager(t)
			if err := mgr.store.PutAccount(&api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CODE_USE_VERTEX": value}}); err != nil {
				t.Fatalf("put account: %v", err)
			}
			putOverride(t, mgr)
			want := "1"
			if on {
				want = "0"
			}
			if got := passedFileEnv(t, launchedBackendSeat(t, mgr))["CLAUDE_CODE_USE_BEDROCK"]; got != want {
				t.Errorf("vertex=%q: file bedrock = %v, want %q", value, got, want)
			}
		})
	}
}
