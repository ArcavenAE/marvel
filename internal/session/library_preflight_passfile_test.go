package session

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// seatPassword is what preBus hands the builder's user.
const seatPassword = "team-pw"

// keepsPass is a stub body that keeps a copy of the password file it was
// pointed at, with its mode.
func (f *preFixture) keepsPass() string {
	return fmt.Sprintf(`[ -n "$DIRECTOR_NATS_PASS_FILE" ] && /bin/cp -p "$DIRECTOR_NATS_PASS_FILE" '%s/pass'`, f.out)
}

// passFixture is a check on an authenticated bus, with a secrets directory.
func passFixture(t *testing.T, body, timeout string) *preFixture {
	t.Helper()
	f := preflightFixture(t, "exit 0", timeout)
	f.mgr.Bus = preBus{}
	f.mgr.TokenDir = filepath.Join(t.TempDir(), "secrets")
	writeStub(t, f.stub, f.out, f.keepsPass()+"\n"+body)
	return f
}

func (f *preFixture) passPath(t *testing.T) string {
	t.Helper()
	path := f.env(t)["DIRECTOR_NATS_PASS_FILE"]
	if path == "" {
		t.Fatal("the check was not given the seat's password file")
	}
	if filepath.Dir(path) != f.mgr.TokenDir {
		t.Fatalf("the password file %s is not in the secrets directory %s", path, f.mgr.TokenDir)
	}
	return path
}

// passwordFiles lists the files of the secrets directory that hold the
// password.
func (f *preFixture) passwordFiles(t *testing.T) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(f.mgr.TokenDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && string(data) == seatPassword {
			found = append(found, path)
		}
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return found
}

func wantNoFile(t *testing.T, path, after string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the password file is still there after %s: %s", after, path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func wantFile(t *testing.T, path, after string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != seatPassword {
		t.Fatalf("a seat's password file did not survive %s: %v", after, err)
	}
}

// later moves the manager's clock past the life of a pass.
func later(mgr *Manager) {
	at := time.Now().Add(libraryPassFresh + time.Second)
	mgr.Clock = func() time.Time { return at }
}

// The file the check saw is the one the launch records and uses, and only one
// is made.
func TestPreflightPassFileIsTheOneTheLaunchUses(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	mustStart(t, tried(t, f.mgr))
	path := f.passPath(t)

	seen, err := os.Stat(filepath.Join(f.out, "pass"))
	if err != nil {
		t.Fatalf("the check could not read the file: %v", err)
	}
	if got := seen.Mode().Perm(); got != 0o600 {
		t.Errorf("the file the check saw has mode %o", got)
	}
	wantFile(t, filepath.Join(f.out, "pass"), "the check's copy")
	sess, err := f.mgr.store.GetSession(builderSession().Key())
	if err != nil {
		t.Fatal(err)
	}
	if sess.PassPath != path {
		t.Errorf("the launch records %s, the check saw %s", sess.PassPath, path)
	}
	_, env := f.mgr.driver.(*fake.Driver).Launched(sess.PaneID)
	if env[busPassFileEnv] != path {
		t.Errorf("the seat is given %s, the check saw %s", env[busPassFileEnv], path)
	}
	if got := f.passwordFiles(t); len(got) != 1 || got[0] != path {
		t.Errorf("files holding the password: %v, want only %s", got, path)
	}
}

// A check that refuses, fails or times out takes its file with it.
func TestPreflightPassFileGoesWhenTheCheckDoesNotPass(t *testing.T) {
	// A stub that exits gets a limit it cannot reach on a loaded host.
	for name, c := range map[string]struct{ body, limit string }{
		"refused":     {"exit 1", "10s"},
		"unreachable": {"exit 75", "10s"},
		"timed out":   {"exec /bin/sleep 30", "6s"},
	} {
		t.Run(name, func(t *testing.T) {
			f := passFixture(t, c.body, c.limit)
			if err := tried(t, f.mgr); err == nil {
				t.Fatal("the role started")
			}
			wantNoFile(t, f.passPath(t), name)
			if got := f.passwordFiles(t); len(got) != 0 {
				t.Errorf("files holding the password: %v", got)
			}
		})
	}
}

// A launch that fails after the check takes the file with it.
func TestPreflightPassFileGoesWhenTheLaunchIsRefused(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	f.host.spawnLog = os.DevNull
	wantRefused(t, tried(t, f.mgr), "regular file")
	wantNoFile(t, f.passPath(t), "a refused launch")
}

// unused asks once and lets the check pass without taking the pass.
func (f *preFixture) unused(t *testing.T) string {
	t.Helper()
	_ = f.mgr.Create(builderSession())
	checkEnded(t, f.mgr)
	path := f.passPath(t)
	wantFile(t, path, "a passing check")
	return path
}

// A pass nobody uses loses its file when it runs out, without another ask.
func TestPreflightPassFileGoesWhenAPassIsNeverUsed(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	path := f.unused(t)
	f.mgr.ExpirePasses()
	wantFile(t, path, "an expiry pass inside its 30s")
	later(f.mgr)
	f.mgr.ExpirePasses()
	wantNoFile(t, path, "the pass ran out")
}

// Every way a pass is put out of date removes its file. A reset-health, a
// removed role and a role scaled to zero all arrive by ReleaseLibraryHold.
func TestPreflightPassFileGoesWhenThePassIsPutOutOfDate(t *testing.T) {
	acts := map[string]func(t *testing.T, f *preFixture){
		"reset, removal or scale to zero": func(t *testing.T, f *preFixture) {
			if _, err := f.mgr.ReleaseLibraryHold("acme", "squad", "builder"); err != nil {
				t.Fatal(err)
			}
		},
		"an apply": func(t *testing.T, f *preFixture) {
			editBuilder(t, f.mgr, roleParam("scope", "another"))
			_ = f.mgr.Create(builderSession())
		},
		"cleared refusals": func(_ *testing.T, f *preFixture) {
			f.mgr.ClearPlacementRefusal("acme", "squad", "builder")
		},
	}
	for name, act := range acts {
		t.Run(name, func(t *testing.T) {
			f := passFixture(t, "exit 0", loadedStartLimit)
			path := f.unused(t)
			act(t, f)
			wantNoFile(t, path, name)
		})
	}
}

// A file the launch has taken over belongs to a live seat: nothing that drops a
// pass removes it.
func TestPreflightPassFileOfALaunchedSeatIsNeverRemoved(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	mustStart(t, tried(t, f.mgr))
	path := f.passPath(t)

	later(f.mgr)
	f.mgr.ExpirePasses()
	wantFile(t, path, "the timer")
	if _, err := f.mgr.ReleaseLibraryHold("acme", "squad", "builder"); err != nil {
		t.Fatal(err)
	}
	wantFile(t, path, "a reset, removal or scale to zero")
	f.mgr.ClearPlacementRefusal("acme", "squad", "builder")
	wantFile(t, path, "cleared refusals")
	editBuilder(t, f.mgr, roleParam("scope", "another"))
	_ = f.mgr.Create(builderSession())
	wantFile(t, path, "an apply")
	f.mgr.StopChecks()
	wantFile(t, path, "a stop")
}

// A check for the same session key makes a file of its own and leaves a live
// seat's alone.
func TestPreflightALiveSeatUnderTheSameKeyKeepsItsFile(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	mustStart(t, tried(t, f.mgr))
	live := f.passPath(t)

	f.out = t.TempDir()
	writeStub(t, f.stub, f.out, f.keepsPass()+"\nexit 1")
	if err := tried(t, f.mgr); err == nil {
		t.Fatal("the second start was not refused")
	}
	second := f.passPath(t)
	if second == live {
		t.Fatalf("the second check was given the live seat's file %s", live)
	}
	wantNoFile(t, second, "a refusal")
	wantFile(t, live, "a check of the same key")
}

// A daemon killed between the write and the removal leaves a file no record
// names, and the next start's sweep removes it.
func TestPreflightPassFileLeftByAKilledDaemonIsSwept(t *testing.T) {
	t.Setenv(paths.HomeEnv, shortHome(t))
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	f := passFixture(t, "exit 0", "1m")
	f.mgr.TokenDir = layout.SecretsDir()
	// The sweep needs a store that names a seat.
	mustStart(t, start(f.mgr, "plain"))
	writeStub(t, f.stub, f.out, fmt.Sprintf("/bin/sleep 30 &\necho $! > '%s/child'\nwait", f.out))
	t.Cleanup(f.mgr.StopChecks)
	_ = f.mgr.Create(builderSession())
	f.childPID(t)
	path := f.passPath(t)
	wantFile(t, path, "the start of a check")

	next := NewManager(f.mgr.store, fake.New())
	next.TokenDir = layout.SecretsDir()
	next.Events = events.NewRing(32)
	next.SweepSecretFiles()
	wantNoFile(t, path, "a restart")
}

// The password is in no argument, environment value, event, hold, log or error,
// also when the check prints it.
func TestPreflightPasswordValueStaysInItsFile(t *testing.T) {
	logs := captureLog(t)
	f := passFixture(t, `/bin/cat "$DIRECTOR_NATS_PASS_FILE"; /bin/cat "$DIRECTOR_NATS_PASS_FILE" >&2; exit 1`, loadedStartLimit)
	err := tried(t, f.mgr)
	if err == nil {
		t.Fatal("the role started")
	}
	f.passPath(t)
	seen := []string{err.Error(), logs.String(), f.read(t, "args"), f.read(t, "env")}
	for _, h := range f.mgr.LibraryHolds() {
		seen = append(seen, h.Reason)
	}
	for _, e := range f.mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 32) {
		seen = append(seen, fmt.Sprintf("%+v", e))
	}
	for _, s := range seen {
		if strings.Contains(s, seatPassword) {
			t.Errorf("the password is outside its file: %s", s)
		}
	}
}

// A check that rewrites the file and takes away its permissions changes
// nothing in what marvel does, and what it wrote appears nowhere.
func TestPreflightAFileTheCheckSpoilsChangesNothing(t *testing.T) {
	const marker = "spoiled-marker-3e8"
	logs := captureLog(t)
	f := passFixture(t, fmt.Sprintf(`printf %s > "$DIRECTOR_NATS_PASS_FILE"; /bin/chmod 000 "$DIRECTOR_NATS_PASS_FILE"; exit 0`, marker), loadedStartLimit)
	mustStart(t, tried(t, f.mgr))
	path := f.passPath(t)
	seen := []string{logs.String()}
	for _, e := range f.mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 32) {
		seen = append(seen, fmt.Sprintf("%+v", e))
	}
	for _, s := range seen {
		if strings.Contains(s, marker) {
			t.Errorf("what the check wrote appears: %s", s)
		}
	}
	wantFile(t, path, "a check that spoiled it: the launch writes the seat's password")
}

// roleParam sets one of the role's parameters, on a map of its own.
func roleParam(name string, value any) func(*api.Role) {
	return func(r *api.Role) {
		params := map[string]any{name: value}
		for k, v := range r.Params {
			if k != name {
				params[k] = v
			}
		}
		r.Params = params
	}
}
