package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

type cpLive struct {
	d    *Daemon
	sock string
	w    CPWiring
	jail string
}

// startCPDaemon starts a daemon on a socket with cp wired to scratch
// directories. No policy file is written. edit changes the wiring first.
func startCPDaemon(t *testing.T, edit func(*CPWiring)) *cpLive {
	t.Helper()
	skipIfNoTmux(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"policy", "jail", "home"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := CPWiring{
		PolicyPath:   filepath.Join(root, "policy", "cp.toml"),
		AuditFile:    filepath.Join(root, "home", "log", "cp-audit.jsonl"),
		Home:         filepath.Join(root, "home"),
		RunDir:       filepath.Join(root, "home", "run"),
		CompanyStore: filepath.Join(root, "companies"),
	}
	if edit != nil {
		edit(&w)
	}
	d, err := NewWithOptions(Options{CP: w})
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	sock := testSocket(t, "cp")
	if err := d.Start(sock); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		d.Detach()
		_ = os.Remove(sock)
	})
	return &cpLive{d: d, sock: sock, w: w, jail: filepath.Join(root, "jail")}
}

// ownerHeld fakes a policy installed by another user: the daemon is uid 4242,
// every file is uid 0 and nothing is writable.
func ownerHeld(w *CPWiring) {
	w.env.UID = func() int { return cpTestDaemonUID }
	w.env.OwnerOf = func(os.FileInfo) int { return 0 }
	w.env.Writable = func(string) (bool, error) { return false, nil }
}

func (l *cpLive) writePolicy(t *testing.T, mode os.FileMode) {
	t.Helper()
	doc := fmt.Sprintf(`enabled = true

[workspaces.ws]
jail = %q
directions = ["put", "get"]

[[workspaces.ws.callers]]
id = "local"
directions = ["put", "get"]
`, l.jail)
	if err := os.WriteFile(l.w.PolicyPath, []byte(doc), mode); err != nil {
		t.Fatal(err)
	}
}

// call sends one cp request over the socket and returns the daemon's error.
func (l *cpLive) call(t *testing.T, method string) string {
	t.Helper()
	var params any = api.FileGetRequest{Workspace: "ws", Path: "a.txt"}
	if method == daemonrpc.MethodFilePut {
		params = api.FilePutRequest{Workspace: "ws", Path: "a.txt"}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := daemonrpc.SendRequest(l.sock, daemonrpc.Request{Method: method, Params: raw})
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return resp.Error
}

// auditRules reads the rule of each audit line.
func (l *cpLive) auditRules(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(l.w.AuditFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var m cpAuditLine
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}
		out = append(out, m.Direction+" "+m.Outcome+" "+m.Rule)
	}
	return out
}

func TestCPWiredDaemonWithNoPolicyRefusesA2AndAudits(t *testing.T) {
	l := startCPDaemon(t, nil)
	for _, m := range []string{daemonrpc.MethodFilePut, daemonrpc.MethodFileGet} {
		if got := l.call(t, m); !strings.HasPrefix(got, "refused: A2 ") {
			t.Errorf("%s: error = %q, want an A2 refusal", m, got)
		}
	}
	want := []string{"put refused A2", "get refused A2"}
	if got := l.auditRules(t); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("audit lines = %q, want %q: a refused call on a daemon with no policy writes its line", got, want)
	}
}

func TestCPWiredDaemonWithAPolicyRefusesA8UntilItIsRemoved(t *testing.T) {
	l := startCPDaemon(t, ownerHeld)
	l.writePolicy(t, 0o644)
	for _, m := range []string{daemonrpc.MethodFilePut, daemonrpc.MethodFileGet} {
		if got := l.call(t, m); !strings.HasPrefix(got, "refused: A8 ") {
			t.Errorf("%s with a policy: error = %q, want an A8 refusal", m, got)
		}
	}
	if err := os.Remove(l.w.PolicyPath); err != nil {
		t.Fatal(err)
	}
	if got := l.call(t, daemonrpc.MethodFilePut); !strings.HasPrefix(got, "refused: A2 ") {
		t.Errorf("file.put after the policy was removed: error = %q, want A2 with no restart (A6)", got)
	}
	want := []string{"put refused A8", "get refused A8", "put refused A2"}
	if got := l.auditRules(t); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("audit lines = %q, want %q", got, want)
	}
}

// No seam at all: the daemon's own owner read and user id. The test's user
// wrote the policy, and it is the daemon's user.
func TestCPWiredDaemonRefusesAPolicyItsUserOwns(t *testing.T) {
	l := startCPDaemon(t, nil)
	l.writePolicy(t, 0o444)
	if got, want := l.call(t, daemonrpc.MethodFilePut), "refused: A1 (the policy file is owned by the daemon's user)"; got != want {
		t.Errorf("a policy the daemon's user wrote: error = %q, want %q", got, want)
	}
}

// The write check here is the kernel's own, not the seam: only the owner is
// faked, since a test cannot create a file another user owns.
func TestCPWiredDaemonRefusesAPolicyItsUserCanWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write every file")
	}
	l := startCPDaemon(t, func(w *CPWiring) {
		w.env.OwnerOf = func(os.FileInfo) int { return os.Geteuid() + 1 }
	})
	l.writePolicy(t, 0o644)
	if got, want := l.call(t, daemonrpc.MethodFilePut), "refused: A1 (the policy file is writable by the daemon's user)"; got != want {
		t.Errorf("writable policy file: error = %q, want %q", got, want)
	}
	if err := os.Chmod(l.w.PolicyPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if got, want := l.call(t, daemonrpc.MethodFilePut), "refused: A1 (a parent directory of the policy is writable by the daemon's user)"; got != want {
		t.Errorf("writable parent: error = %q, want %q", got, want)
	}
}

func TestCPWiredDaemonWithNoAuditFileRefusesEveryCall(t *testing.T) {
	l := startCPDaemon(t, func(w *CPWiring) {
		// A directory cannot be opened as the audit file.
		w.AuditFile = w.Home
		ownerHeld(w)
	})
	l.writePolicy(t, 0o644)
	if got, want := l.call(t, daemonrpc.MethodFilePut), "refused: A2 (cp is not set up on this daemon)"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}

func TestCPWiredDaemonChecksJailsAgainstMarvelsOwnRoots(t *testing.T) {
	l := startCPDaemon(t, nil)
	if l.d.cp == nil || l.d.cp.guard.env.Roots == nil {
		t.Fatal("the daemon built no cp service with a list of marvel's own roots")
	}
	work := t.TempDir()
	for _, r := range l.d.cp.guard.env.Roots() {
		if r.Class == "seat workdir" {
			t.Fatalf("a daemon with no seat lists the workdir %q", r.Path)
		}
	}
	// The seat starts after the list was first read: it is read on each call.
	if err := l.d.store.CreateSession(&api.Session{Name: "s1", Workspace: "ws", WorkDir: work}); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range l.d.cp.guard.env.Roots() {
		got[r.Class] = r.Path
	}
	for class, path := range map[string]string{
		"marvel home":        l.w.Home,
		"company store":      l.w.CompanyStore,
		"sessions directory": filepath.Join(l.w.RunDir, "sessions"),
		"seat workdir":       work,
	} {
		if got[class] != path {
			t.Errorf("root %q = %q, want %q", class, got[class], path)
		}
	}
}
