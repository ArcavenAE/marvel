package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A name that appears after the call began is an existing file by the time the
// put is placed, so the grant is asked for under the placement lock.
func TestCPPutWithoutTheGrantCannotReplaceAFileThatJustAppeared(t *testing.T) {
	for _, stage := range []string{"temp-written", "the lock"} {
		t.Run(stage, func(t *testing.T) {
			f := newPutFixture(t)
			appear := func() {
				if err := os.WriteFile(filepath.Join(f.jail, "a.txt"), []byte("old content"), 0o600); err != nil {
					t.Error(err)
				}
			}
			if stage == "the lock" {
				f.svc.flock = func(rd *os.File, wait time.Duration) error { appear(); return cpFlock(rd, wait) }
			} else {
				f.svc.hook = func(s string) error {
					if s == stage {
						appear()
					}
					return nil
				}
			}
			_, err := f.put(replaceReq("a.txt", "new"))
			wantCPRefusal(t, err, "A3")
			if got := f.read("a.txt"); got != "old content" {
				t.Errorf("the file reads %q, want the old bytes", got)
			}
		})
	}
}

// The policy is read on every call, so a grant taken away is gone at once.
func TestCPPutReplaceGrantTakenAwayIsGoneOnTheNextCall(t *testing.T) {
	f := newPutFixture(t)
	f.allowReplace()
	f.mustPut(putReq("a.txt", "first"))
	f.mustPut(replaceReq("a.txt", "old content"))
	f.writePolicy(f.policyDoc())
	f.wantReplaceRefused(f.caller())
}

// A grant holds in its own workspace and for the key that has it, whichever of
// the two scopes that may call cp the key has.
func TestCPPutReplaceGrantIsPerWorkspaceAndForEitherScope(t *testing.T) {
	fileKey := caller{scope: ScopeFile, fingerprint: cpTestFP}
	t.Run("another workspace", func(t *testing.T) {
		f := newPutFixture(t)
		f.writePolicy(f.policyDoc() + "\n[workspaces.ws2]\njail = \"" + t.TempDir() +
			"\"\ndirections = [\"put\", \"get\"]\n" + strings.ReplaceAll(cpRow(cpTestFP, cpPutGet, cpGranted), "workspaces.ws.", "workspaces.ws2."))
		f.mustPut(putReq("a.txt", "old content"))
		f.wantReplaceRefused(f.caller())
	})
	t.Run("file key, no grant", func(t *testing.T) {
		f := newPutFixture(t)
		f.mustPut(putReq("a.txt", "old content"))
		f.wantReplaceRefused(fileKey)
	})
	t.Run("file key, grant", func(t *testing.T) {
		f := newPutFixture(t)
		f.allowReplace()
		f.mustPut(putReq("a.txt", "old content"))
		if res, err := f.svc.Put(fileKey, replaceReq("a.txt", "new")); err != nil || !res.Replaced {
			t.Errorf("result %+v, %v, want a replace", res, err)
		}
	})
}

// The refusal says nothing about the file that is there: not its size, digest,
// mode or time, in the answer, the audit file, an event or the daemon log.
func TestCPPutReplaceRefusalTellsNothingOfTheOldFile(t *testing.T) {
	f := newPutFixture(t)
	old := strings.Repeat("x", 1234567)
	f.mustPut(putReq("a.txt", old))
	fi, err := os.Stat(filepath.Join(f.jail, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines, evs := len(f.putLines()), len(f.events.all())
	res, err := f.put(replaceReq("a.txt", "new"))
	wantCPRefusal(t, err, "A3")
	if res != (api.FilePutResult{}) {
		t.Errorf("a refusal came back with a result: %+v", res)
	}
	said := fmt.Sprintf("%v\n%v\n%+v\n%v", err, f.putLines()[lines:], f.events.all()[evs:], f.logLines())
	for _, s := range []string{"1234567", digestOf(old), fi.Mode().String(), fmt.Sprint(fi.ModTime().Unix())} {
		if strings.Contains(said, s) {
			t.Errorf("the refusal tells %q of the old file:\n%s", s, said)
		}
	}
}

// With no request to replace, the answer stays O1, grant or no grant.
func TestCPPutPlainPutOfAnExistingNameStaysO1(t *testing.T) {
	for _, granted := range []bool{false, true} {
		f := newPutFixture(t)
		if granted {
			f.allowReplace()
		}
		f.mustPut(putReq("a.txt", "old content"))
		_, err := f.put(putReq("a.txt", "new"))
		wantCPRefusal(t, err, "O1")
		if got := f.read("a.txt"); got != "old content" {
			t.Errorf("granted %v: the file reads %q", granted, got)
		}
	}
}
