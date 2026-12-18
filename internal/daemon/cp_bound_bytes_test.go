package daemon

import (
	"fmt"
	"strings"
	"testing"
)

// The limits are in bytes, as C2 gives them. A name of two-byte characters is
// over its limit while its character count is under it, so a cut that counted
// characters would record text a caller chose past the bound. Every other bound
// test uses ASCII, where bytes and characters are the same.

func TestCPGuardWorkspaceOverTheByteLimitIsADigestWhenTheCharacterCountIsNot(t *testing.T) {
	f := newCPFixture(t)
	name := strings.Repeat("\u00e9", 128) // 128 characters, 256 bytes, one over 255
	if len(name) != 256 {
		t.Fatalf("test name is %d bytes, want 256", len(name))
	}
	c := f.call("file.put", "a.txt")
	c.Workspace = name
	_, err := f.guard.Admit(c)
	wantCPRefusal(t, err, "A3")
	l := f.auditLines()[0]
	if w, _ := l["workspace"].(string); w != "" {
		t.Errorf("the line carries %d bytes of the workspace, want none", len(w))
	}
	if l["workspace_len"] != float64(len(name)) || l["workspace_sha256"] != sha256Hex(name) {
		t.Errorf("line %v lacks the workspace's byte length and digest", l)
	}
	if evs := f.events.all(); len(evs) != 1 || evs[0].Workspace != "" {
		t.Errorf("events %+v, want one that names no workspace", evs)
	}
}

func TestCPGuardPathOverTheByteLimitIsADigestWhenTheCharacterCountIsNot(t *testing.T) {
	f := newCPFixture(t)
	path := strings.Repeat("\u00e9", 513) // 513 characters, 1026 bytes, over 1024
	if len(path) != 1026 {
		t.Fatalf("test path is %d bytes, want 1026", len(path))
	}
	_, err := f.guard.Admit(f.call("file.put", path))
	wantCPRefusal(t, err, "C2")
	l := f.auditLines()[0]
	if p, _ := l["path"].(string); p != "" {
		t.Errorf("the line carries %d bytes of the path, want none", len(p))
	}
	if l["path_len"] != float64(len(path)) || l["path_sha256"] != sha256Hex(path) {
		t.Errorf("line %v lacks the path's byte length and digest", l)
	}
	evs := f.events.all()
	if len(evs) != 1 {
		t.Fatalf("%d events, want 1", len(evs))
	}
	if want := fmt.Sprintf("path_sha256=%s path_len=%d", sha256Hex(path), len(path)); !strings.Contains(evs[0].Message, want) {
		t.Errorf("event message %q lacks %q", evs[0].Message, want)
	}
	noPathText(t, "event", evs[0].Message, path)
}
