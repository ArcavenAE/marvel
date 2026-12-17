package session

import (
	"bytes"
	"log"
	"os"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux"
)

const tmuxHome = "/logins/from-tmux"

// homeReads records every name asked for and answers with one reply.
type homeReads struct {
	names []string
	value string
	state tmux.BearerPresence
}

func (h *homeReads) read(_, name string) (string, tmux.BearerPresence) {
	h.names = append(h.names, name)
	return h.value, h.state
}

func homeSourceManager(t *testing.T, h *homeReads) *Manager {
	t.Helper()
	mgr := overrideManager(t)
	mgr.HomeReader = h.read
	return mgr
}

func wantHome(t *testing.T, s *api.Session, source api.HomeSource, path string) {
	t.Helper()
	if s.HomeSource != source || s.HomePath != path {
		t.Errorf("home = (%q, %q), want (%q, %q)", s.HomeSource, s.HomePath, source, path)
	}
}

func TestHomeProvenanceRoleWins(t *testing.T) {
	t.Parallel()
	h := &homeReads{value: tmuxHome, state: tmux.BearerPresent}
	sess := sessionFor("worker", "claude")
	sess.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/role"}
	homeSourceManager(t, h).planLaunch(sess)
	wantHome(t, sess, api.HomeFromRole, "/logins/role")
	if len(h.names) != 0 {
		t.Errorf("tmux was asked %v though the role names the home", h.names)
	}
}

func TestHomeProvenanceFromTmuxRecordsPath(t *testing.T) {
	h := &homeReads{value: tmuxHome, state: tmux.BearerPresent}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	sess := sessionFor("worker", "claude")
	homeSourceManager(t, h).planLaunch(sess)
	wantHome(t, sess, api.HomeFromTmux, tmuxHome)
	if bytes.Contains(logged.Bytes(), []byte(tmuxHome)) {
		t.Error("the home path reached the log")
	}
}

func TestHomeProvenanceUnsetIsNone(t *testing.T) {
	t.Parallel()
	sess := sessionFor("worker", "claude")
	homeSourceManager(t, &homeReads{state: tmux.BearerAbsent}).planLaunch(sess)
	wantHome(t, sess, api.HomeNone, "")
}

func TestHomeProvenanceUnreadableIsUnknown(t *testing.T) {
	t.Parallel()
	sess := sessionFor("worker", "claude")
	homeSourceManager(t, &homeReads{value: "half", state: tmux.BearerUnknown}).planLaunch(sess)
	wantHome(t, sess, api.HomeUnknown, "")
}

// A declared account's override sets the home after the role, so it wins and
// says so.
func TestHomeProvenanceAccountOverrideWins(t *testing.T) {
	t.Parallel()
	h := &homeReads{value: tmuxHome, state: tmux.BearerPresent}
	mgr := homeSourceManager(t, h)
	putOverride(t, mgr, "worker")
	sess := sessionFor("worker", "claude")
	sess.Runtime.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/logins/role"}
	mgr.planLaunch(sess)
	wantHome(t, sess, api.HomeFromAccount, "/logins/b")
}

func TestHomeProvenanceIsEmptyForOtherRuntimes(t *testing.T) {
	t.Parallel()
	h := &homeReads{value: tmuxHome, state: tmux.BearerPresent}
	sess := sessionFor("worker", "sleep")
	homeSourceManager(t, h).planLaunch(sess)
	wantHome(t, sess, "", "")
	if len(h.names) != 0 {
		t.Errorf("tmux was asked %v for a seat that is not claude", h.names)
	}
}

// The value reader is asked for the config home and nothing else, however many
// bearer names are set.
func TestBearerNamesAreNeverReadForValue(t *testing.T) {
	t.Parallel()
	h := &homeReads{value: tmuxHome, state: tmux.BearerPresent}
	mgr := homeSourceManager(t, h)
	mgr.BearerReader = func(string, string) tmux.BearerPresence { return tmux.BearerPresent }
	mgr.planLaunch(sessionFor("worker", "claude"))
	if len(h.names) != 1 || h.names[0] != "CLAUDE_CONFIG_DIR" {
		t.Errorf("values read for %v, want CLAUDE_CONFIG_DIR alone", h.names)
	}
}

func TestCommitLaunchRecordCarriesTheHome(t *testing.T) {
	t.Parallel()
	live := &api.Session{}
	commitLaunchRecord(live, &api.Session{HomeSource: api.HomeFromTmux, HomePath: tmuxHome}, "%1", 1)
	wantHome(t, live, api.HomeFromTmux, tmuxHome)
}

// onAccountEnvLog runs do once, at the first line the account env merge logs.
type onAccountEnvLog struct{ do func() }

func (w *onAccountEnvLog) Write(p []byte) (int, error) {
	if w.do != nil && bytes.Contains(p, []byte("account env")) {
		do := w.do
		w.do = nil
		do()
	}
	return len(p), nil
}

// The recorded home is the one the launch used, even when the account changes
// while the launch is being planned. The account env carries a key the merge
// refuses, so the merge writes a warning, and the writer changes the account at
// that point.
func TestHomeProvenanceRecordsTheHomeTheLaunchUsed(t *testing.T) {
	mgr := homeSourceManager(t, &homeReads{state: tmux.BearerAbsent})
	put := func(dir string) {
		a := api.Account{Name: "acct-b", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": dir, "NATS_URL": "refused"}}
		if err := mgr.store.PutAccount(&a); err != nil {
			t.Error(err)
		}
	}
	put("/logins/b")
	putOverride(t, mgr, "worker")
	fired := false
	log.SetOutput(&onAccountEnvLog{do: func() { fired = true; put("/logins/changed") }})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	sess := sessionFor("worker", "claude")
	plan := mgr.planLaunch(sess)
	if !fired {
		t.Fatal("setup: the account env merge logged nothing, so the account never changed")
	}
	if got := plan.env["CLAUDE_CONFIG_DIR"]; got != "/logins/b" {
		t.Fatalf("setup: the launch used %q, want /logins/b", got)
	}
	wantHome(t, sess, api.HomeFromAccount, "/logins/b")
}
