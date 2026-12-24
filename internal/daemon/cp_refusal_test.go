package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// cpMarker is text a caller sends. A refusal that happens before the request is
// read, or because it does not parse, must not copy it into the audit file.
const cpMarker = "zz-caller-text-zz"

func (l *cpLive) auditText(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(l.w.AuditFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func (l *cpLive) cpEvents(kind events.Kind) int {
	n := 0
	for _, e := range l.d.events.Snapshot(events.Filter{}, 0) {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// wantOneRefusal checks the single audit line and event of a call refused
// before the guard: what is known is there, and no text the caller sent.
func (l *cpLive) wantOneRefusal(t *testing.T, kind events.Kind, want cpAuditLine) {
	t.Helper()
	text := l.auditText(t)
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if text == "" || len(lines) != 1 {
		t.Fatalf("want exactly one audit line, got %q", text)
	}
	var got cpAuditLine
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got.Caller != want.Caller || got.Scope != want.Scope || got.Direction != want.Direction || got.Rule != want.Rule || got.Outcome != "refused" {
		t.Errorf("line = %+v, want caller %q scope %q direction %q rule %q", got, want.Caller, want.Scope, want.Direction, want.Rule)
	}
	for _, absent := range []string{cpMarker, `"workspace":`, `"path":`} {
		if strings.Contains(text, absent) {
			t.Errorf("the line holds %q: %s", absent, text)
		}
	}
	if n := l.cpEvents(kind); n != 1 {
		t.Errorf("%s events = %d, want 1", kind, n)
	}
}

func TestCPWiredDaemonAuditsACallAKeysScopeRefuses(t *testing.T) {
	for method, c := range map[string]struct {
		dir  string
		kind events.Kind
	}{
		daemonrpc.MethodFilePut: {"put", events.KindFilePut},
		daemonrpc.MethodFileGet: {"get", events.KindFileGet},
	} {
		t.Run(c.dir, func(t *testing.T) {
			l := startCPDaemon(t, nil)
			req := daemonrpc.Request{Method: method, Params: json.RawMessage(`{"workspace":"` + cpMarker + `","path":"` + cpMarker + `"}`)}
			who := caller{scope: ScopeCredentialPush, fingerprint: cpTestFP}
			resp := l.d.dispatchAs(req, who)
			// The answer on the wire stays the scope refusal.
			if want := `method "` + method + `" is not permitted for a credential-push key`; resp.Error != want {
				t.Errorf("error = %q, want %q", resp.Error, want)
			}
			l.wantOneRefusal(t, c.kind, cpAuditLine{Caller: cpTestFP, Scope: "credential-push", Direction: c.dir, Rule: "A4"})
		})
	}
}

// A scope the daemon does not know is refused the same way.
func TestCPWiredDaemonAuditsACallAnUnknownScopeRefuses(t *testing.T) {
	l := startCPDaemon(t, nil)
	req := daemonrpc.Request{Method: daemonrpc.MethodFilePut, Params: json.RawMessage(`{"path":"` + cpMarker + `"}`)}
	resp := l.d.dispatchAs(req, caller{scope: "bogus", fingerprint: cpTestFP})
	if want := `method "file.put" is not permitted for a bogus key`; resp.Error != want {
		t.Errorf("error = %q, want %q", resp.Error, want)
	}
	l.wantOneRefusal(t, events.KindFilePut, cpAuditLine{Caller: cpTestFP, Scope: "bogus", Direction: "put", Rule: "A4"})
}

func TestCPWiredDaemonAuditsParamsThatDoNotParse(t *testing.T) {
	for method, c := range map[string]struct {
		dir  string
		kind events.Kind
	}{
		daemonrpc.MethodFilePut: {"put", events.KindFilePut},
		daemonrpc.MethodFileGet: {"get", events.KindFileGet},
	} {
		t.Run(c.dir, func(t *testing.T) {
			l := startCPDaemon(t, nil)
			req := daemonrpc.Request{Method: method, Params: json.RawMessage(`{"workspace":7,"path":"` + cpMarker + `"}`)}
			resp := l.d.dispatchAs(req, caller{scope: ScopeFile, fingerprint: cpTestFP})
			if !strings.HasPrefix(resp.Error, "bad params: ") {
				t.Errorf("error = %q, want the bad params answer", resp.Error)
			}
			l.wantOneRefusal(t, c.kind, cpAuditLine{Caller: cpTestFP, Scope: "file", Direction: c.dir, Rule: "params"})
		})
	}
}

// halfWriter writes half of the first line and fails, then fails once more with
// nothing written, as a disk that fills and stays full does.
type halfWriter struct {
	io.WriteCloser
	writes int
}

func (w *halfWriter) Write(p []byte) (int, error) {
	w.writes++
	switch {
	case w.writes == 2:
		return 0, errors.New("no space left on device")
	case w.writes > 2:
		return w.WriteCloser.Write(p)
	}
	n, err := w.WriteCloser.Write(p[:len(p)/2])
	if err != nil {
		return n, err
	}
	return n, errors.New("no space left on device")
}

func TestCPAuditLineAfterAShortWriteStartsANewLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cp-audit.jsonl")
	a, err := openCPAudit(path, cpAuditOptions{DaemonID: "d"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	a.w = &halfWriter{WriteCloser: a.w}
	if err := a.Append(cpAuditLine{Rule: "first"}); err == nil {
		t.Fatal("a half-written line was reported as written")
	}
	if err := a.Append(cpAuditLine{Rule: "lost"}); err == nil {
		t.Fatal("a line that wrote nothing was reported as written")
	}
	for _, rule := range []string{"second", "third"} {
		if err := a.Append(cpAuditLine{Rule: rule}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want the torn one and two whole ones: %q", len(lines), data)
	}
	for i, rule := range []string{"second", "third"} {
		var got cpAuditLine
		if err := json.Unmarshal([]byte(lines[i+1]), &got); err != nil || got.Rule != rule {
			t.Errorf("line %d = %q, want the whole %s line (%v)", i+1, lines[i+1], rule, err)
		}
	}
}

// A half line left by a write before a restart must not take the next line.
func TestCPAuditOpenStartsANewLineAfterAHalfLine(t *testing.T) {
	for name, c := range map[string]struct {
		left  string
		lines int
	}{
		"half line":  {`{"rule":"old`, 2},
		"whole line": {`{"rule":"old"}` + "\n", 2},
		"empty file": {"", 1},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cp-audit.jsonl")
			if err := os.WriteFile(path, []byte(c.left), 0o600); err != nil {
				t.Fatal(err)
			}
			a, err := openCPAudit(path, cpAuditOptions{DaemonID: "d"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Close() })
			if err := a.Append(cpAuditLine{Rule: "new"}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			var got cpAuditLine
			if len(lines) != c.lines || json.Unmarshal([]byte(lines[len(lines)-1]), &got) != nil || got.Rule != "new" {
				t.Errorf("file = %q, want %d lines, the last one the whole new line", data, c.lines)
			}
		})
	}
}
