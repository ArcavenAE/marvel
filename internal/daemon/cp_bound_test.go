package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Text a caller chose, the path and the workspace name, reaches the audit file
// and the events before the policy has said it may. The audit writer keeps a
// few small files and drops the oldest lines, so an unbounded line lets a
// caller's padding rotate the owner's record away. Past C2's length the line
// carries a digest and a length and none of the text; an event carries the
// workspace only when the policy names it.

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func auditFileSize(t *testing.T, f *cpFixture) int64 {
	t.Helper()
	fi, err := os.Stat(f.auditPath)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func TestCPGuardOverLengthPathIsRecordedAsADigestAndALength(t *testing.T) {
	long := strings.Repeat("zz-pad/", 4000) + "a.txt"
	for _, tc := range []struct {
		name string
		mod  func(*cpCall)
		rule string
	}{
		{"a named workspace, refused by the path rules", func(*cpCall) {}, "C2"},
		{"a workspace the policy does not name", func(c *cpCall) { c.Workspace = "other" }, "A3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCPFixture(t)
			c := f.call("file.put", long)
			tc.mod(&c)
			_, err := f.guard.Admit(c)
			wantCPRefusal(t, err, tc.rule)
			lines := f.auditLines()
			if len(lines) != 1 {
				t.Fatalf("%d audit lines, want 1", len(lines))
			}
			l := lines[0]
			if p, _ := l["path"].(string); p != "" {
				t.Errorf("the line carries %d bytes of the path, want none", len(p))
			}
			if l["path_len"] != float64(len(long)) {
				t.Errorf("path_len %v, want %d", l["path_len"], len(long))
			}
			if l["path_sha256"] != sha256Hex(long) {
				t.Errorf("path_sha256 %v, want the digest of the path", l["path_sha256"])
			}
			if n := auditFileSize(t, f); n > 2048 {
				t.Errorf("the audit file is %d bytes after one refusal, want a bounded line", n)
			}
			raw, _ := os.ReadFile(f.auditPath)
			noPathText(t, "audit file", string(raw), "zz-pad")
		})
	}
}

// C2's path limit is 1024 bytes: a path at the limit is recorded as written, and
// one byte past it is a digest.
func TestCPGuardPathAtTheLimitIsRecordedAndPastItIsNot(t *testing.T) {
	f := newCPFixture(t)
	at := strings.Repeat("a/", 510) + ".env"
	past := strings.Repeat("a/", 511) + ".env"
	if len(at) != 1024 || len(past) != 1026 {
		t.Fatalf("test paths are %d and %d bytes, want 1024 and 1026", len(at), len(past))
	}
	_, err := f.guard.Admit(f.call("file.put", at))
	wantCPRefusal(t, err, "K1")
	_, err = f.guard.Admit(f.call("file.put", past))
	wantCPRefusal(t, err, "C2")
	lines := f.auditLines()
	if len(lines) != 2 {
		t.Fatalf("%d audit lines, want 2", len(lines))
	}
	if lines[0]["path"] != at || lines[0]["path_sha256"] != nil {
		t.Errorf("a path at the limit: line %v, want the path as written and no digest field", lines[0])
	}
	if p, _ := lines[1]["path"].(string); p != "" || lines[1]["path_len"] != float64(len(past)) {
		t.Errorf("a path past the limit: line %v, want a length and no path", lines[1])
	}
}

func TestCPGuardOverLengthWorkspaceIsRecordedAsADigestAndALength(t *testing.T) {
	f := newCPFixture(t)
	long := strings.Repeat("w", 5000)
	c := f.call("file.put", "a.txt")
	c.Workspace = long
	_, err := f.guard.Admit(c)
	wantCPRefusal(t, err, "A3")
	l := f.auditLines()[0]
	if w, _ := l["workspace"].(string); w != "" {
		t.Errorf("the line carries %d bytes of the workspace, want none", len(w))
	}
	if l["workspace_len"] != float64(len(long)) || l["workspace_sha256"] != sha256Hex(long) {
		t.Errorf("line %v lacks the workspace's length and digest", l)
	}
	if n := auditFileSize(t, f); n > 2048 {
		t.Errorf("the audit file is %d bytes after one refusal, want a bounded line", n)
	}
	evs := f.events.all()
	if len(evs) != 1 || evs[0].Workspace != "" {
		t.Errorf("events %+v, want one with no workspace", evs)
	}
}

// A workspace name at the limit is recorded as written. The limit is the same
// 255 bytes C2 gives a component.
func TestCPGuardWorkspaceAtTheLimitIsRecorded(t *testing.T) {
	f := newCPFixture(t)
	at := strings.Repeat("w", 255)
	c := f.call("file.put", "a.txt")
	c.Workspace = at
	_, err := f.guard.Admit(c)
	wantCPRefusal(t, err, "A3")
	if l := f.auditLines()[0]; l["workspace"] != at || l["workspace_sha256"] != nil {
		t.Errorf("line %v, want the workspace as written and no digest field", l)
	}
}

// The event leaves the host, so it names a workspace only when the owner's
// policy does. The audit file stays local and keeps the name a caller gave.
func TestCPGuardEventCarriesTheWorkspaceOnlyWhenThePolicyNamesIt(t *testing.T) {
	f := newCPFixture(t)
	c := f.call("file.put", "auth.json")
	_, err := f.guard.Admit(c)
	wantCPRefusal(t, err, "K1")
	c.Workspace = "not-in-the-policy"
	_, err = f.guard.Admit(c)
	wantCPRefusal(t, err, "A3")
	evs := f.events.all()
	if len(evs) != 2 {
		t.Fatalf("%d events, want 2", len(evs))
	}
	if evs[0].Workspace != "ws" {
		t.Errorf("a refusal in a named workspace has event workspace %q, want ws", evs[0].Workspace)
	}
	if evs[1].Workspace != "" {
		t.Errorf("a refusal in an unnamed workspace has event workspace %q, want none", evs[1].Workspace)
	}
	if got := f.auditLines()[1]["workspace"]; got != "not-in-the-policy" {
		t.Errorf("the audit line's workspace is %v, want the name the caller gave", got)
	}
}

// With no readable policy nothing names any workspace.
func TestCPGuardEventHasNoWorkspaceWhenThePolicyIsOff(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy("enabled = false\n")
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	wantCPRefusal(t, err, "A2")
	evs := f.events.all()
	if len(evs) != 1 || evs[0].Workspace != "" {
		t.Errorf("events %+v, want one with no workspace", evs)
	}
	if got := f.auditLines()[0]["workspace"]; got != "ws" {
		t.Errorf("the audit line's workspace is %v, want ws", got)
	}
}

// An event for an over-length path carries the digest and length of the real
// path, as the audit line does, and none of its text. An event is the one record
// that leaves the host, so a digest of nothing there would be a wrong record.
func TestCPGuardEventForAnOverLengthPathCarriesTheRealDigestAndLength(t *testing.T) {
	long := strings.Repeat("zz-pad/", 4000) + "a.txt"
	f := newCPFixture(t)
	_, err := f.guard.Admit(f.call("file.put", long))
	wantCPRefusal(t, err, "C2")
	evs := f.events.all()
	if len(evs) != 1 {
		t.Fatalf("%d events, want 1", len(evs))
	}
	msg := evs[0].Message
	if want := "path_sha256=" + sha256Hex(long); !strings.Contains(msg, want) {
		t.Errorf("event %q lacks %q", msg, want)
	}
	if want := fmt.Sprintf("path_len=%d", len(long)); !strings.Contains(msg, want) {
		t.Errorf("event %q lacks %q", msg, want)
	}
	b, _ := json.Marshal(evs[0])
	noPathText(t, "event", string(b), "zz-pad")
}

// The first rejected values: a path of 1025 bytes and a workspace of 256 are one
// byte past each limit, so a cut written one byte too wide records them as
// written. The tests before this pin 1024 and 1026 and 255 and 5000, which a cut
// at max+1 still passes.
func TestCPGuardFirstBytePastThePathLimitIsADigest(t *testing.T) {
	f := newCPFixture(t)
	first := strings.Repeat("a/", 510) + "a.env"
	if len(first) != 1025 {
		t.Fatalf("test path is %d bytes, want 1025", len(first))
	}
	_, err := f.guard.Admit(f.call("file.put", first))
	wantCPRefusal(t, err, "C2")
	l := f.auditLines()[0]
	if p, _ := l["path"].(string); p != "" || l["path_len"] != float64(len(first)) || l["path_sha256"] != sha256Hex(first) {
		t.Errorf("a path one byte past the limit: line %v, want a digest and a length and no path", l)
	}
}

func TestCPGuardFirstByteOverTheWorkspaceLimitIsADigest(t *testing.T) {
	f := newCPFixture(t)
	first := strings.Repeat("w", 256)
	c := f.call("file.put", "a.txt")
	c.Workspace = first
	_, err := f.guard.Admit(c)
	wantCPRefusal(t, err, "A3")
	l := f.auditLines()[0]
	if w, _ := l["workspace"].(string); w != "" || l["workspace_len"] != float64(256) || l["workspace_sha256"] != sha256Hex(first) {
		t.Errorf("a workspace of 256 bytes: line %v, want a digest and a length and no name", l)
	}
}
