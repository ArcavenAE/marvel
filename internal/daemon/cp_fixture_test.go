package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/events"
)

// The cp guard tests run on scratch directories. The host seams (who the
// daemon is, who owns a file, what the kernel says the daemon may write) are
// injected, so an ancestor owned by another user or an ACL that lets the daemon
// write runs without privileges.

const cpTestFP = "SHA256:test-key-one"

type cpEventLog struct {
	mu sync.Mutex
	ev []events.Event
}

func (l *cpEventLog) Emit(e events.Event) { l.mu.Lock(); l.ev = append(l.ev, e); l.mu.Unlock() }

func (l *cpEventLog) all() []events.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]events.Event(nil), l.ev...)
}

type cpFixture struct {
	t          *testing.T
	root       string
	policyPath string
	jail       string
	logDir     string
	auditPath  string
	audit      *cpAudit
	env        cpEnv
	guard      *cpGuard
	events     *cpEventLog
	logMu      sync.Mutex
	logs       []string
	bound      int64
	e1         bool
	// daemonOwned and writable name base names the fake host treats as owned by
	// the daemon's user and as writable by it.
	clock       time.Time
	daemonOwned map[string]bool
	writable    map[string]bool
	// accessErr names base names whose write-access check fails with an error
	// the kernel gives for no clear answer (EIO, say), not a plain no.
	accessErr map[string]error
}

const cpTestDaemonUID = 4242

func newCPFixture(t *testing.T) *cpFixture {
	t.Helper()
	// A real path: the policy path must be its own real path (A1), and
	// t.TempDir on macOS goes through a link.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &cpFixture{
		t: t, root: root, bound: 24 << 20, e1: true, clock: time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC),
		daemonOwned: map[string]bool{}, writable: map[string]bool{}, accessErr: map[string]error{}, events: &cpEventLog{},
	}
	f.policyPath = filepath.Join(root, "policy", "policy.toml")
	f.jail = filepath.Join(root, "jail")
	f.logDir = filepath.Join(root, "log")
	f.auditPath = filepath.Join(f.logDir, "cp-audit.log")
	for _, d := range []string{filepath.Dir(f.policyPath), f.jail, f.logDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.env = cpEnv{
		UID: func() int { return cpTestDaemonUID },
		OwnerOf: func(fi os.FileInfo) int {
			if f.daemonOwned[fi.Name()] {
				return cpTestDaemonUID
			}
			return 0
		},
		Writable: func(p string) (bool, error) {
			if err, ok := f.accessErr[filepath.Base(p)]; ok {
				return false, err
			}
			return f.writable[filepath.Base(p)], nil
		},
		E1:    func() bool { return f.e1 },
		Bound: func() int64 { return f.bound },
		Now:   func() time.Time { return f.clock },
		Roots: func() []cpRoot { return nil },
	}
	f.writePolicy(f.policyDoc())
	f.openAudit()
	f.rebuild()
	return f
}

func (f *cpFixture) openAudit() {
	f.t.Helper()
	a, err := openCPAudit(f.auditPath, cpAuditOptions{DaemonID: "daemon-test", Now: f.env.Now})
	if err != nil {
		f.t.Fatalf("open audit: %v", err)
	}
	f.t.Cleanup(func() { _ = a.Close() })
	f.audit = a
}

func (f *cpFixture) rebuild() {
	f.guard = newCPGuard(f.policyPath, f.env, f.audit, func(format string, args ...any) {
		f.logMu.Lock()
		f.logs = append(f.logs, fmt.Sprintf(format, args...))
		f.logMu.Unlock()
	}, f.events)
}

func (f *cpFixture) logLines() []string {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	return append([]string(nil), f.logs...)
}

// policyDoc is a valid policy: workspace ws, both directions, one key allowed
// both ways over the whole jail.
func (f *cpFixture) policyDoc() string {
	return fmt.Sprintf(`enabled = true

[workspaces.ws]
jail = %q
directions = ["put", "get"]

[[workspaces.ws.callers]]
id = %q
directions = ["put", "get"]
`, f.jail, cpTestFP)
}

func (f *cpFixture) writePolicy(doc string) {
	f.t.Helper()
	if err := os.WriteFile(f.policyPath, []byte(doc), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cpFixture) call(method, path string) cpCall {
	return cpCall{
		Method: method, Workspace: "ws", Path: path, Declared: 5,
		Caller: caller{scope: ScopeAdmin, fingerprint: cpTestFP},
	}
}

// auditLines reads the audit file back as decoded JSON objects.
func (f *cpFixture) auditLines() []map[string]any {
	f.t.Helper()
	fh, err := os.Open(f.auditPath)
	if err != nil {
		return nil
	}
	defer func() { _ = fh.Close() }()
	var out []map[string]any
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			f.t.Fatalf("audit line %q is not JSON: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func wantCPRefusal(t *testing.T, err error, rule string) cpRefusal {
	t.Helper()
	if err == nil {
		t.Fatalf("call passed, want a %s refusal", rule)
	}
	r, ok := err.(*cpRefusal)
	if !ok {
		t.Fatalf("error %v is %T, want *cpRefusal", err, err)
	}
	if r.Rule != rule {
		t.Fatalf("refused by %s (%s), want %s", r.Rule, r.Detail, rule)
	}
	return *r
}

func noPathText(t *testing.T, what, text string, bad ...string) {
	t.Helper()
	for _, b := range bad {
		if b != "" && strings.Contains(text, b) {
			t.Errorf("%s %q repeats %q", what, text, b)
		}
	}
}
