package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// Once the pane is up the password file is the seat's. A store write that
// fails after that leaves it in place.
func TestPreflightFailedRecordWriteKeepsARunningSeatsPasswordFile(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	_ = f.mgr.Create(builderSession())
	checkEnded(t, f.mgr)
	path := f.passPath(t)
	launchDir := f.mgr.launchDir(builderSession().Key())
	// Set once the pane is up: a write that fails before it makes no pane.
	f.mgr.PreflightHook = func(call string) {
		if call == "attach" {
			f.mgr.store.SessionUpdateFault = func() error { return errors.New("the disk is full") }
		}
	}
	err := f.mgr.Create(builderSession())
	if err == nil || !strings.Contains(err.Error(), "the disk is full") {
		t.Fatalf("the start returned %v, want the failed record write", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != seatPassword {
		t.Errorf("the running seat's password file is gone or changed: %v", err)
	}
	if _, err := os.Stat(launchDir); err != nil {
		t.Errorf("the running seat's launch files are gone: %v", err)
	}
	// What the role does next, for the report.
	other := builderSession()
	other.Name = "squad-builder-g1-1"
	t.Logf("next start of the role: %v; holds: %v", f.mgr.Create(other), f.mgr.LibraryHolds())
}

// linkedLayout is a folder reached by a link, holding a relative link that
// leaves it:
//
//	<root>/current            -> releases/1
//	<root>/releases/1/<name>  -> ../shared/<name>
//
// The system runs <root>/releases/shared/<name>. path is <root>/current/<name>.
func linkedLayout(t *testing.T, name string) (root, path string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"releases/1", "releases/shared", "shared"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link(t, filepath.Join("releases", "1"), filepath.Join(root, "current"))
	link(t, filepath.Join("..", "shared", name), filepath.Join(root, "releases", "1", name))
	return root, filepath.Join(root, "current", name)
}

func link(t *testing.T, target, at string) {
	t.Helper()
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

func (f *preFixture) list(path string) {
	f.host.tools["check"], f.host.checks[0].Path = path, path
}

// A relative link is followed from the real folder that holds it, and the
// file found that way is the one run.
func TestPreflightRelativeLinkInALinkedFolderRunsTheRealFile(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	root, path := linkedLayout(t, "check")
	real := filepath.Join(root, "releases", "shared", "check")
	writeStub(t, real, f.out, fmt.Sprintf("printf '%%s' \"$0\" > '%s/zero'", f.out))
	f.list(path)
	mustStart(t, tried(t, f.mgr))
	if got := f.read(t, "zero"); got != real {
		t.Errorf("the check ran %q, want the resolved file %q", got, real)
	}
}

// The file the system would run is the one checked: a safe file at the path as
// spelled does not stand in for it.
func TestPreflightRelativeLinkInALinkedFolderChecksTheRealFile(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	root, path := linkedLayout(t, "check")
	writeStub(t, filepath.Join(root, "shared", "check"), f.out, "exit 0")
	real := filepath.Join(root, "releases", "shared", "check")
	writeStub(t, real, f.out, "exit 0")
	if err := os.Chmod(real, 0o777); err != nil {
		t.Fatal(err)
	}
	f.list(path)
	wantRefused(t, tried(t, f.mgr), "writable by everyone")
	f.notRun(t)
}

// The resolved program is started under the name the host lists, so a program
// that reads its own name sees what was written.
func TestPreflightResolvedProgramKeepsTheNameAsWritten(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	root, path := linkedLayout(t, "shell")
	link(t, "/bin/bash", filepath.Join(root, "releases", "shared", "shell"))
	f.list(path)
	rerecipe(t, f.host.libHost, launchRecipe+fmt.Sprintf(
		"\n[preflight]\ncommand = [\"tool:check\", \"-c\", \"printf '%%s' \\\"$0\\\" > '%s/zero'\"]\ntimeout = \"%s\"\n", f.out, loadedStartLimit))
	mustStart(t, tried(t, f.mgr))
	if got := f.read(t, "zero"); got != path {
		t.Errorf("the program was named %q, want %q", got, path)
	}
}

// Every folder a folder link leads through is checked, not only the last.
func TestPreflightFolderLinkThroughAnOpenFolderIsNotRun(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"safe/bin", "open", "a"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "open"), 0o777); err != nil {
		t.Fatal(err)
	}
	writeStub(t, filepath.Join(root, "safe", "bin", "check"), f.out, "exit 0")
	link(t, filepath.Join("..", "safe", "bin"), filepath.Join(root, "open", "hop"))
	link(t, filepath.Join("..", "open", "hop"), filepath.Join(root, "a", "mid"))
	f.list(filepath.Join(root, "a", "mid", "check"))
	wantRefused(t, tried(t, f.mgr), "writable by everyone")
	f.notRun(t)
}

// bareBus is a bus whose address cannot be parted from its password.
type bareBus struct{ roleBus }

func (bareBus) URL() string { return "urluser:url-secret-5a@127.0.0.1:4222" }

// With no address left, the check is refused: an empty one would send it to
// another bus.
func TestPreflightWithNoUsableBusAddressIsRefused(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	f.mgr.Bus = bareBus{}
	err := tried(t, f.mgr)
	wantRefused(t, err, "bus address")
	f.notRun(t)
	if strings.Contains(err.Error(), "url-secret-5a") {
		t.Errorf("the refusal quotes the password: %v", err)
	}
}

func TestPreflightMoreSecretNamesAreWithheld(t *testing.T) {
	const marker = "secret-marker-4be"
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	names := []string{"PASSPHRASE", "gpg_passphrase", "APIKEY", "OPENAI_APIKEY", "ACME_CREDS", "GH_PAT"}
	f.host.checks[0].Env = names
	editBuilder(t, f.mgr, func(r *api.Role) {
		r.Runtime.Env = map[string]string{}
		for _, n := range names {
			r.Runtime.Env[n] = marker
		}
	})
	mustStart(t, tried(t, f.mgr))
	env := f.env(t)
	for _, n := range names {
		if _, ok := env[n]; ok {
			t.Errorf("a listed secret name was passed: %s", n)
		}
	}
}

// A program named by a parameter is reported as written, never as expanded.
func TestPreflightUnlistedParameterProgramIsReportedAsWritten(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	rerecipe(t, f.host.libHost, launchRecipe+"\n[preflight]\ncommand = [\"{param:scope}\"]\n")
	err := tried(t, f.mgr)
	wantRefused(t, err, "{param:scope}", "allowed checks")
	seen := []string{err.Error()}
	for _, h := range f.mgr.LibraryHolds() {
		seen = append(seen, h.Reason)
	}
	for _, s := range seen {
		if strings.Contains(s, scopeValue) {
			t.Errorf("a parameter's value was kept: %s", s)
		}
	}
}

// A check that does not end after its kill is said so, and still waited for.
func TestPreflightSlowExitAfterAKillIsLogged(t *testing.T) {
	logs := captureLog(t)
	exited := make(chan error)
	go func() {
		time.Sleep(300 * time.Millisecond)
		exited <- nil
	}()
	if err := awaitExit(exited, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "has not ended") {
		t.Errorf("a slow exit was not logged: %q", logs.String())
	}
}

// A stop waits for a launch that has taken the password file and has no pane
// yet.
func TestPreflightStopWaitsForALaunchHoldingThePasswordFile(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	_ = f.mgr.Create(builderSession())
	checkEnded(t, f.mgr)
	path := f.passPath(t)
	reached, release := make(chan struct{}), make(chan struct{})
	f.mgr.SpawnGate = func() string {
		close(reached)
		<-release
		return ""
	}
	started := make(chan error, 1)
	go func() { started <- f.mgr.Create(builderSession()) }()
	select {
	case <-reached:
	case err := <-started:
		t.Fatalf("the launch did not reach the gate: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the launch did not reach the gate")
	}
	stopped := make(chan struct{})
	go func() {
		f.mgr.StopChecks()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Error("the stop returned while a launch held the password file")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	mustStart(t, <-started)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop did not return once the pane was up")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the seat's password file is gone: %v", err)
	}
}

// A stop that begins once a launch has its pass does not return until the
// password file is the seat's or is gone.
func TestPreflightStopBegunAtTheHandoverWaitsForTheLaunch(t *testing.T) {
	for name, fails := range map[string]bool{"the seat starts": false, "the launch is refused": true} {
		t.Run(name, func(t *testing.T) {
			f := passFixture(t, "exit 0", loadedStartLimit)
			_ = f.mgr.Create(builderSession())
			checkEnded(t, f.mgr)
			path := f.passPath(t)
			stopped := make(chan struct{})
			f.mgr.PreflightHook = func(call string) {
				if call != "handover" {
					return
				}
				go func() {
					f.mgr.StopChecks()
					close(stopped)
				}()
				select {
				case <-stopped:
					t.Error("the stop returned while the launch held the password file")
				case <-time.After(300 * time.Millisecond):
				}
				if fails {
					// The pass is now too old to start from.
					late := time.Now().Add(2 * libraryPassFresh)
					f.mgr.Clock = func() time.Time { return late }
				}
			}
			err := f.mgr.Create(builderSession())
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("the stop did not return once the launch was over")
			}
			_, statErr := os.Stat(path)
			if fails {
				if err == nil || !os.IsNotExist(statErr) {
					t.Errorf("start %v, file %v; want a refusal and no file", err, statErr)
				}
				return
			}
			mustStart(t, err)
			if statErr != nil {
				t.Errorf("the seat's password file is gone: %v", statErr)
			}
		})
	}
}

// In a folder with the sticky bit others can add their own links, so the
// owner of a link counts.
func TestPreflightAnotherUsersLinkInAStickyFolderIsNotRun(t *testing.T) {
	f := preflightFixture(t, "exit 0", loadedStartLimit)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(root, "check-link")
	link(t, f.stub, theirs)
	f.list(theirs)
	was := preflightOwner
	t.Cleanup(func() { preflightOwner = was })
	preflightOwner = func(path string, fi fs.FileInfo) (int, bool) {
		if path == theirs {
			return os.Getuid() + 1, true
		}
		return was(path, fi)
	}
	wantRefused(t, tried(t, f.mgr), "owned by neither root nor marvel's user")
	f.notRun(t)
}
