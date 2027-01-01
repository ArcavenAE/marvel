package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Replacing an existing file needs its own grant, replace = true on the
// caller's row of the owner's policy (docs/design/marvel-cp.md, A3 and O2).
// It is off by default: without it a name that exists is refused, whatever the
// request asks for.

const cpTestOtherFP = "SHA256:test-key-two"

// cpRow is one caller row of the test policy. extra is added to the row as it
// stands.
func cpRow(id, directions, extra string) string {
	return "\n[[workspaces.ws.callers]]\nid = \"" + id + "\"\ndirections = " + directions + "\n" + extra
}

const (
	cpPutGet  = `["put", "get"]`
	cpGetOnly = `["get"]`
	cpGranted = "replace = true\n"
)

// policyWith is the fixture's workspace with the given caller rows.
func (f *cpFixture) policyWith(rows ...string) string {
	head, _, ok := strings.Cut(f.policyDoc(), "\n[[")
	if !ok {
		f.t.Fatal("the fixture policy has no caller row")
	}
	return head + strings.Join(rows, "")
}

// allowReplace gives the fixture's one caller the replace grant.
func (f *cpFixture) allowReplace() {
	f.writePolicy(f.policyWith(cpRow(cpTestFP, cpPutGet, cpGranted)))
}

// wantReplaceRefused checks one refused replace of a.txt, which holds "old content":
// the A3 refusal, the old bytes in place, no temporary file and exactly one audit line.
func (f *putFixture) wantReplaceRefused(c caller) {
	f.t.Helper()
	const rel, old = "a.txt", "old content"
	before := len(f.putLines())
	_, err := f.svc.Put(c, replaceReq(rel, "replacement"))
	wantCPRefusal(f.t, err, "A3")
	if got := f.read(rel); got != old {
		f.t.Errorf("a refused replace left %q, want the old bytes %q", got, old)
	}
	if left := f.tempLeft(); len(left) != 0 {
		f.t.Errorf("a refused replace left %v", left)
	}
	added := f.putLines()[before:]
	if len(added) != 1 || added[0]["outcome"] != "refused" || added[0]["rule"] != "A3" {
		f.t.Fatalf("a refused replace wrote %v, want one A3 refusal line", added)
	}
	for _, k := range []string{"sha256", "old_sha256", "old_size"} {
		if _, ok := added[0][k]; ok {
			f.t.Errorf("a refused replace's line carries %s: %v", k, added[0])
		}
	}
}

// A caller with put and no grant cannot replace, and can still write a name
// that does not exist, with or without asking to replace.
func TestCPPutWithoutTheGrantCannotReplace(t *testing.T) {
	f := newPutFixture(t)
	f.mustPut(putReq("a.txt", "old content"))
	if res := f.mustPut(replaceReq("b.txt", "fresh")); res.Replaced {
		t.Errorf("a new name came back as a replace: %+v", res)
	}
	f.mustPut(putReq("c.txt", "fresh too"))
	f.wantReplaceRefused(f.caller())
}

// replace = false is the same as no key.
func TestCPPutReplaceGrantSetFalseCannotReplace(t *testing.T) {
	f := newPutFixture(t)
	f.writePolicy(f.policyWith(cpRow(cpTestFP, cpPutGet, "replace = false\n")))
	f.mustPut(putReq("a.txt", "old content"))
	f.wantReplaceRefused(f.caller())
}

// The grant is the row's own: it helps no other key and not the local socket,
// and a grant on the local row helps no key.
func TestCPPutReplaceGrantIsPerCaller(t *testing.T) {
	keyOne := caller{scope: ScopeAdmin, fingerprint: cpTestFP}
	keyTwo := caller{scope: ScopeAdmin, fingerprint: cpTestOtherFP}
	local := caller{scope: ScopeAdmin, local: true}
	for _, tc := range []struct {
		name    string
		granted string
		holder  caller
		others  []caller
	}{
		{"granted to a key", cpTestFP, keyOne, []caller{keyTwo, local}},
		{"granted to local", "local", local, []caller{keyOne, keyTwo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPutFixture(t)
			var rows []string
			for _, id := range []string{cpTestFP, cpTestOtherFP, "local"} {
				extra := ""
				if id == tc.granted {
					extra = cpGranted
				}
				rows = append(rows, cpRow(id, cpPutGet, extra))
			}
			f.writePolicy(f.policyWith(rows...))
			f.mustPut(putReq("a.txt", "old content"))
			for _, c := range tc.others {
				f.wantReplaceRefused(c)
			}
			res, err := f.svc.Put(tc.holder, replaceReq("a.txt", "new"))
			if err != nil {
				t.Fatalf("the caller with the grant was refused: %v", err)
			}
			if !res.Replaced || f.read("a.txt") != "new" {
				t.Errorf("result %+v, file %q, want a replace", res, f.read("a.txt"))
			}
		})
	}
}

// The grant alone allows no write: a row without put gives nothing, and it
// does not lend the grant to another row of the same caller that has put.
func TestCPPutReplaceGrantWithoutPutGivesNothing(t *testing.T) {
	t.Run("no put at all", func(t *testing.T) {
		f := newPutFixture(t)
		f.writePolicy(f.policyWith(cpRow(cpTestFP, cpGetOnly, cpGranted)))
		_, err := f.put(replaceReq("a.txt", "new"))
		wantCPRefusal(t, err, "A3")
		if f.exists("a.txt") {
			t.Error("a caller with no put wrote a file")
		}
	})
	t.Run("put on another row", func(t *testing.T) {
		f := newPutFixture(t)
		f.writePolicy(f.policyWith(cpRow(cpTestFP, cpGetOnly, cpGranted), cpRow(cpTestFP, `["put"]`, "")))
		f.mustPut(putReq("a.txt", "old content"))
		f.wantReplaceRefused(f.caller())
	})
}

// The grant is a boolean on a caller's row. Any other type refuses the whole
// policy, and so does another spelling or another place.
func TestCPPolicyReplaceGrantIsABooleanOnTheCallerRow(t *testing.T) {
	f := newCPFixture(t)
	if _, err := decodeCPPolicy([]byte(f.policyWith(cpRow(cpTestFP, cpPutGet, cpGranted)))); err != nil {
		t.Fatalf("a caller row with replace = true was refused: %v", err)
	}
	for _, v := range []string{`"true"`, "1", `["put"]`} {
		p, err := decodeCPPolicy([]byte(f.policyWith(cpRow(cpTestFP, cpPutGet, "replace = "+v+"\n"))))
		if err == nil || !strings.Contains(err.Error(), "wrong type") {
			t.Errorf("replace = %s gave %v, want a wrong-type refusal", v, err)
		}
		if p.Enabled || len(p.Workspaces) != 0 {
			t.Errorf("replace = %s came back with content: %+v", v, p)
		}
	}
	for name, doc := range map[string]string{
		"another case":     f.policyWith(cpRow(cpTestFP, cpPutGet, "Replace = true\n")),
		"on the workspace": strings.Replace(f.policyDoc(), "\n[[", "replace = true\n\n[[", 1),
	} {
		if _, err := decodeCPPolicy([]byte(doc)); err == nil || !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("%s gave %v, want an unknown-key refusal", name, err)
		}
	}
}

// The refusal comes before the old file is read or hashed: a target the daemon
// cannot open is still refused for the missing grant.
func TestCPPutReplaceIsRefusedBeforeTheOldFileIsRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file with no permission bits")
	}
	f := newPutFixture(t)
	f.mustPut(putReq("a.txt", "old content"))
	target := filepath.Join(f.jail, "a.txt")
	if err := os.Chmod(target, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(target, 0o600) })
	var read bool
	f.svc.hook = func(stage string) error {
		read = read || stage == "predecessor-read"
		return nil
	}
	_, err := f.put(replaceReq("a.txt", "new"))
	wantCPRefusal(t, err, "A3")
	if read {
		t.Error("the old file was read before the refusal")
	}
}
