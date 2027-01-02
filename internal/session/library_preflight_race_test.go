package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A second start under a live seat's name that passes its check is refused at
// the record, and removes only its own file.
func TestPreflightASecondStartThatPassesKeepsTheLiveSeatsFile(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	mustStart(t, tried(t, f.mgr))
	live := f.passPath(t)
	f.out = t.TempDir()
	writeStub(t, f.stub, f.out, f.keepsPass()+"\nexit 0")
	err := tried(t, f.mgr)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("the second start answered %v, want the record to exist", err)
	}
	second := f.passPath(t)
	if second == live {
		t.Fatalf("the second check was given the live seat's file %s", live)
	}
	wantNoFile(t, second, "a start refused at the record")
	wantFile(t, live, "a second start under the same name")
}

// midLaunch calls then once, after the pass is taken and before the pane.
type midLaunch struct {
	*checkHost
	then func()
}

func (h *midLaunch) SpawnLog() (string, error) {
	if then := h.then; then != nil {
		h.then = nil
		then()
	}
	return h.checkHost.SpawnLog()
}

// Between taking the pass and starting the pane the file is the launch's: a
// seat that starts has it, and one that does not leaves none.
func TestPreflightAResetOrExpiryDuringALaunch(t *testing.T) {
	for name, c := range map[string]struct {
		then func(f *preFixture) error
		// starts says the launch must succeed, and refused what it must say.
		starts  bool
		refused string
	}{
		// The clock goes back, so only the expiry acts on the launch.
		"the 30s expiry": {then: func(f *preFixture) error {
			was := f.mgr.Clock
			later(f.mgr)
			f.mgr.ExpirePasses()
			f.mgr.Clock = was
			return nil
		}, starts: true},
		// The clock stays on, so the pass is too old when the pane is asked for.
		"a pass that aged past 30s": {then: func(f *preFixture) error {
			later(f.mgr)
			f.mgr.ExpirePasses()
			return nil
		}, refused: "too old"},
		"a reset": {then: func(f *preFixture) error {
			_, err := f.mgr.ReleaseLibraryHold("acme", "squad", "builder")
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := passFixture(t, "exit 0", loadedStartLimit)
			host := &midLaunch{checkHost: f.host}
			f.mgr.Libraries = host
			ran := false
			host.then = func() {
				ran = true
				if err := c.then(f); err != nil {
					t.Error(err)
				}
			}
			err := tried(t, f.mgr)
			path := f.passPath(t)
			if !ran {
				t.Fatalf("the launch never got past its pass: %v", err)
			}
			if c.starts {
				mustStart(t, err)
			}
			if c.refused != "" && (err == nil || !strings.Contains(err.Error(), c.refused)) {
				t.Fatalf("the launch answered %v, want %q", err, c.refused)
			}
			if err == nil {
				wantFile(t, path, name+" during the launch")
			} else {
				wantNoFile(t, path, name+" that refused the launch")
			}
		})
	}
}

// A check put out of date while it runs leaves no file once it ends.
func TestPreflightPassFileGoesWhenARunningCheckIsPutOutOfDate(t *testing.T) {
	for name, act := range map[string]func(t *testing.T, f *preFixture){
		"a reset": func(t *testing.T, f *preFixture) {
			if _, err := f.mgr.ReleaseLibraryHold("acme", "squad", "builder"); err != nil {
				t.Fatal(err)
			}
		},
		"an apply": func(t *testing.T, f *preFixture) {
			editBuilder(t, f.mgr, roleParam("scope", "another"))
			_ = f.mgr.Create(builderSession())
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := passFixture(t, "exit 0", "1m")
			gate := filepath.Join(t.TempDir(), "gate")
			writeStub(t, f.stub, f.out, fmt.Sprintf(
				"echo $$ > '%s/child'\ni=0\nwhile [ ! -f '%s' ] && [ $i -lt 500 ]; do /bin/sleep 0.02; i=$((i+1)); done", f.out, gate))
			t.Cleanup(f.mgr.StopChecks)
			_ = f.mgr.Create(builderSession())
			f.childPID(t)
			path := f.passPath(t)
			wantFile(t, path, "the start of a check")
			act(t, f)
			libWrite(t, gate, "go\n")
			wantNoFile(t, path, name+" while the check ran")
		})
	}
}

// An apply that changes what a check read, applied as the daemon applies it,
// drops the unused pass and its file.
func TestPreflightPassFileGoesWhenAnApplyChangesTheInputs(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	path := f.unused(t)
	m, err := api.ParseManifestBytes([]byte(fmt.Sprintf(`
[workspace]
name = "acme"

[[team]]
name = "squad"
company = %q
recipes = %q

  [[team.role]]
  name = "builder"
  replicas = 1
  definition = "role/builder"
  recipe = "seat"
  params = { scope = "another", quiet = true }
`, libName, recLib)))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.WithApplyLock(func() error { return m.Apply(f.mgr.store) }); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(45 * time.Second)
	for {
		err := f.mgr.Create(builderSession())
		if err == nil || !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
			mustStart(t, err)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	wantNoFile(t, path, "an apply that changed the inputs")
	if _, err := os.Stat(filepath.Join(f.out, "args")); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "args"); !strings.Contains(got, "another") {
		t.Errorf("the seat started on the check of the old inputs: %q", got)
	}
}

// A [preflight] that names no command is refused, not passed over.
func TestPreflightWithNoCommandIsRefused(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	rerecipe(t, f.host.libHost, launchRecipe+"\n[preflight]\ntimeout = \""+loadedStartLimit+"\"\n")
	wantRefused(t, tried(t, f.mgr), "preflight.command")
	f.notRun(t)
}
