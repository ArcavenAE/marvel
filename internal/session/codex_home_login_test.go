package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A codex home belongs to one seat and one login
// (docs/design/codex-account-failover.md section 2.2 step 4). Every login file
// here is made up and lives under a test's own temp directory. None of these
// tests is parallel: each sets CODEX_HOME for the process.

const serverSocket = "app-server-control/app-server-control.sock"

func codexManager(t *testing.T) *Manager {
	t.Helper()
	mgr := homeManager(t)
	mgr.socketLimitOverride = 1 << 20 // temp directories are long
	return mgr
}

// loginDir makes a login directory with a made-up auth.json and returns it.
func loginDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"made_up":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func launchCodex(t *testing.T, mgr *Manager) string {
	t.Helper()
	sess := sessionFor("coder", "codex")
	if plan := mgr.planLaunch(sess); plan.homeRefusal != "" {
		t.Fatalf("launch refused: %s", plan.homeRefusal)
	}
	if sess.HarnessHome == "" {
		t.Fatal("the launch got no codex home")
	}
	return sess.HarnessHome
}

// notUsed checks that got is not the rejected home, and that a server which
// appears late in the rejected home is not at the new seat's socket path.
func notUsed(t *testing.T, rejected, got string) {
	t.Helper()
	if got == rejected {
		t.Fatalf("the rejected home was used again: %s", got)
	}
	sock := filepath.Join(rejected, serverSocket)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err == nil {
		_ = os.WriteFile(sock, nil, 0o600)
	}
	if _, err := os.Lstat(filepath.Join(got, serverSocket)); err == nil {
		t.Errorf("a server left in %s is at the new seat's socket path", rejected)
	}
}

func linkTo(t *testing.T, home string) string {
	t.Helper()
	target, err := os.Readlink(filepath.Join(home, "auth.json"))
	if err != nil {
		t.Fatalf("auth.json in %s is not a link: %v", home, err)
	}
	return target
}

func TestCodexHomeIsNotReusedAfterTheLoginChanges(t *testing.T) {
	mgr := codexManager(t)
	a, b := loginDir(t), loginDir(t)
	t.Setenv("CODEX_HOME", a)
	first := launchCodex(t, mgr)

	t.Setenv("CODEX_HOME", b)
	second := launchCodex(t, mgr)

	notUsed(t, first, second)
	if got := linkTo(t, second); got != filepath.Join(b, "auth.json") {
		t.Errorf("the new home links %q, want the new login", got)
	}
	if got := linkTo(t, first); got != filepath.Join(a, "auth.json") {
		t.Errorf("the old link changed to %q", got)
	}

	// Back on the first login the seat returns to its first home.
	t.Setenv("CODEX_HOME", a)
	if third := launchCodex(t, mgr); third != first {
		t.Errorf("back on the first login the home is %q, want %q", third, first)
	}
}

func TestCodexHomeWithNoRecordIsNotUsed(t *testing.T) {
	mgr := codexManager(t)
	a := loginDir(t)
	t.Setenv("CODEX_HOME", a)
	sess := sessionFor("coder", "codex")
	old := mgr.harnessHomeFor(sess.Key())
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(a, "auth.json"), filepath.Join(old, "auth.json")); err != nil {
		t.Fatal(err)
	}
	sess.HarnessHome = old

	mgr.planLaunch(sess)

	notUsed(t, old, sess.HarnessHome)
}

func TestCodexHomeThatIsNotAsMarvelLeftItIsNotUsed(t *testing.T) {
	other := filepath.Join(t.TempDir(), "auth.json")
	for name, alter := range map[string]func(t *testing.T, home string){
		"link removed": func(t *testing.T, home string) {
			if err := os.Remove(filepath.Join(home, "auth.json")); err != nil {
				t.Fatal(err)
			}
		},
		"link points elsewhere": func(t *testing.T, home string) {
			link := filepath.Join(home, "auth.json")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, link); err != nil {
				t.Fatal(err)
			}
		},
		"file put there and removed": func(t *testing.T, home string) {
			link := filepath.Join(home, "auth.json")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(link, []byte("made up"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
		},
		"home gone": func(t *testing.T, home string) {
			if err := os.Rename(home, home+".moved"); err != nil {
				t.Fatal(err)
			}
		},
		"home not private": func(t *testing.T, home string) {
			if err := os.Chmod(home, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := codexManager(t)
			a := loginDir(t)
			t.Setenv("CODEX_HOME", a)
			first := launchCodex(t, mgr)
			alter(t, first)

			second := launchCodex(t, mgr)

			notUsed(t, first, second)
			if got := linkTo(t, second); got != filepath.Join(a, "auth.json") {
				t.Errorf("the new home links %q, want the login", got)
			}
			if name == "link points elsewhere" && linkTo(t, first) != other {
				t.Errorf("the altered link was changed")
			}
		})
	}
}

func TestCodexHomeUnderTheFallbackBaseIsNew(t *testing.T) {
	mgr, b := recheckManager(t)
	mgr.socketLimitOverride = 1 << 20
	t.Setenv("CODEX_HOME", loginDir(t))
	first := launchCodex(t, mgr)

	if err := os.Rename(b.durable, b.durable+".moved"); err != nil {
		t.Fatal(err)
	}
	plant(t, b.durable)
	sameName := filepath.Join(b.legacy, filepath.Base(first))
	mkPrivate(t, sameName)

	second := launchCodex(t, mgr)
	if !underBase(second, b.legacy) || second == sameName {
		t.Errorf("home = %q, want a new one under %q and not %q", second, b.legacy, sameName)
	}
}

// crash runs one launch that stops where a seam panics.
func crash(t *testing.T, mgr *Manager) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("the launch ran to the end, so it does not record the home and link it before launching")
		}
	}()
	mgr.planLaunch(sessionFor("coder", "codex"))
}

func onlyEntry(t *testing.T, dir string) string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("%d entries in %s, want 1", len(list), dir)
	}
	return filepath.Join(dir, list[0].Name())
}

func TestCodexLaunchThatStopsHalfway(t *testing.T) {
	stop := func() { panic("stopped") }
	for name, tc := range map[string]struct {
		arm  func(*Manager)
		same bool
	}{
		"after the directory": {func(m *Manager) { m.homeRecordPut = func(string, string, string) error { stop(); return nil } }, false},
		"after the record":    {func(m *Manager) { m.homeSymlink = func(string, string) error { stop(); return nil } }, false},
		"after the link":      {func(m *Manager) { m.homeLinked = stop }, true},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := codexManager(t)
			t.Setenv("CODEX_HOME", loginDir(t))
			tc.arm(mgr)
			crash(t, mgr)
			left := onlyEntry(t, mgr.HarnessHomeDir)
			mgr.homeRecordPut, mgr.homeSymlink, mgr.homeLinked = nil, nil, nil

			if got := launchCodex(t, mgr); (got == left) != tc.same {
				t.Errorf("next launch uses %q, left behind %q, want same = %v", got, left, tc.same)
			}
		})
	}
}

func TestCodexHomeNameThatIsTakenIsNotUsed(t *testing.T) {
	mgr := codexManager(t)
	t.Setenv("CODEX_HOME", loginDir(t))
	taken := filepath.Join(mgr.HarnessHomeDir, "aaaaaaaaaaaa")
	mkPrivate(t, taken)
	names := []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}
	mgr.newHomeName = func() string {
		n := names[0]
		if len(names) > 1 {
			names = names[1:]
		}
		return n
	}

	if got, want := launchCodex(t, mgr), filepath.Join(mgr.HarnessHomeDir, "bbbbbbbbbbbb"); got != want {
		t.Errorf("home = %q, want %q", got, want)
	}
	if n := entries(t, taken); n != 0 {
		t.Errorf("the taken directory holds %d entries, want 0", n)
	}
}

func TestCodexStepThatKeepsFailingHoldsTheSeatAndLeavesOneDirectory(t *testing.T) {
	fault := errors.New("injected")
	for name, tc := range map[string]struct{ arm, clear func(*Manager) }{
		"the record cannot be stored": {
			func(m *Manager) { m.homeRecordPut = func(string, string, string) error { return fault } },
			func(m *Manager) { m.homeRecordPut = nil },
		},
		"the link cannot be made": {
			func(m *Manager) { m.homeSymlink = func(string, string) error { return fault } },
			func(m *Manager) { m.homeSymlink = nil },
		},
		"the directory is not private": {
			func(m *Manager) { m.ownerCheck = func(os.FileInfo) bool { return false } },
			func(m *Manager) { m.ownerCheck = nil },
		},
	} {
		for _, removable := range []bool{true, false} {
			sub := name + ", removable"
			if !removable {
				sub = name + ", not removable"
			}
			t.Run(sub, func(t *testing.T) {
				mgr := codexManager(t)
				t.Setenv("CODEX_HOME", loginDir(t))
				tc.arm(mgr)
				if !removable {
					mgr.homeRemove = func(string) error { return fault }
				}
				for range 20 {
					if plan := mgr.planLaunch(sessionFor("coder", "codex")); plan.homeRefusal == "" {
						t.Fatal("the seat was not held")
					}
				}
				if n := entries(t, mgr.HarnessHomeDir); n > 1 {
					t.Errorf("%d directories left, want at most 1", n)
				}
				tc.clear(mgr)
				mgr.homeRemove = nil
				got := launchCodex(t, mgr)
				linkTo(t, got)
				if n := entries(t, mgr.HarnessHomeDir); n != 1 {
					t.Errorf("%d directories after the fault cleared, want 1", n)
				}
			})
		}
	}
}

// A folder that could not be removed and then holds something marvel did not
// put there is not launched from. The seat is held until the item is gone or
// the daemon restarts, and nothing in the folder is removed.
func TestCodexLeftoverFolderWithAForeignItemHoldsTheSeat(t *testing.T) {
	mgr := codexManager(t)
	t.Setenv("CODEX_HOME", loginDir(t))
	fault := errors.New("injected")
	mgr.homeSymlink = func(string, string) error { return fault }
	mgr.homeRemove = func(string) error { return fault }
	if plan := mgr.planLaunch(sessionFor("coder", "codex")); plan.homeRefusal == "" {
		t.Fatal("the seat was not held")
	}
	left := onlyEntry(t, mgr.HarnessHomeDir)
	foreign := filepath.Join(left, "foreign")
	if err := os.WriteFile(foreign, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.homeSymlink, mgr.homeRemove = nil, nil

	for range 3 {
		plan := mgr.planLaunch(sessionFor("coder", "codex"))
		if !strings.Contains(plan.homeRefusal, "did not put there") {
			t.Fatalf("refusal = %q, want the seat held over the foreign item", plan.homeRefusal)
		}
	}
	if onlyEntry(t, mgr.HarnessHomeDir) != left || !exists(foreign) {
		t.Errorf("the folder or the item changed")
	}
	// A restarted daemon does not remember the folder and makes another home.
	mgr.pendingHomes = nil
	if got := launchCodex(t, mgr); got == left {
		t.Errorf("home = %q, want a new one", got)
	}
}

// restarted is a manager over the state file at path, as a new daemon has.
func restarted(t *testing.T, path, homes string) *Manager {
	t.Helper()
	mgr := codexManager(t)
	mgr.HarnessHomeDir = homes
	mgr.store = api.NewStore()
	if err := mgr.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	m, err := api.ParseManifestBytes([]byte(sessionIDManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(mgr.store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.store.CloseBolt() })
	return mgr
}

func TestCodexHomeRecordAcrossRestarts(t *testing.T) {
	t.Setenv("CODEX_HOME", loginDir(t))
	homes, state := t.TempDir(), filepath.Join(t.TempDir(), "state.db")
	mgr := restarted(t, state, homes)
	first := launchCodex(t, mgr)
	if err := mgr.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	older, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}

	mgr = restarted(t, state, homes)
	if got := launchCodex(t, mgr); got != first {
		t.Errorf("after a restart the home is %q, want %q", got, first)
	}
	if err := os.Remove(filepath.Join(first, "auth.json")); err != nil {
		t.Fatal(err)
	}
	second := launchCodex(t, mgr)
	notUsed(t, first, second)
	if err := mgr.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}

	// An older copy of the store still names the rejected home.
	if err := os.WriteFile(state, older, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr = restarted(t, state, homes)
	third := launchCodex(t, mgr)
	notUsed(t, first, third)

	// With the record lost the seat gets a new home.
	lost := restarted(t, filepath.Join(t.TempDir(), "empty.db"), homes)
	notUsed(t, third, launchCodex(t, lost))
}

func TestCodexLoginWithNoAuthFileStillGetsTheLink(t *testing.T) {
	mgr := codexManager(t)
	login := t.TempDir()
	t.Setenv("CODEX_HOME", login)
	home := launchCodex(t, mgr)

	if got := linkTo(t, home); got != filepath.Join(login, "auth.json") {
		t.Fatalf("link = %q, want the login's auth.json", got)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(login, "auth.json")); err != nil {
		t.Errorf("a file written through the link did not land in the login directory: %v", err)
	}
	if got := launchCodex(t, mgr); got != home {
		t.Errorf("with nothing changed the home moved to %q", got)
	}
}

func TestCodexHomesDifferAcrossWorkspaces(t *testing.T) {
	mgr := codexManager(t)
	t.Setenv("CODEX_HOME", loginDir(t))
	a, b := sessionFor("coder", "codex"), sessionFor("coder", "codex")
	b.Workspace = a.Workspace + "-two"
	mgr.planLaunch(a)
	mgr.planLaunch(b)
	if a.HarnessHome == "" || a.HarnessHome == b.HarnessHome {
		t.Errorf("homes %q and %q, want two", a.HarnessHome, b.HarnessHome)
	}
}

// Until a login file in a home is handled on its own (CX7), the recorded home
// is used as before and the file is not touched.
func TestCodexHomeWithAFileAtAuthIsStillUsed(t *testing.T) {
	mgr := codexManager(t)
	t.Setenv("CODEX_HOME", loginDir(t))
	first := launchCodex(t, mgr)
	auth := filepath.Join(first, "auth.json")
	if err := os.Remove(auth); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auth, []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := launchCodex(t, mgr); got != first {
		t.Errorf("home = %q, want %q", got, first)
	}
	if b, err := os.ReadFile(auth); err != nil || string(b) != "made up" {
		t.Errorf("the file changed: %q, %v", b, err)
	}
}

func TestRemovingACodexHomeRemovesItsRecord(t *testing.T) {
	mgr := codexManager(t)
	login := loginDir(t)
	t.Setenv("CODEX_HOME", login)
	sess := sessionFor("coder", "codex")
	mgr.planLaunch(sess)
	if path, ok := mgr.store.CodexHome(sess.Key(), login); !ok || path != sess.HarnessHome {
		t.Fatalf("record = %q, %v, want the home %q", path, ok, sess.HarnessHome)
	}

	mgr.doneStarting(sess.Key()) // as Create does once the seat is running
	mgr.reapSeatHome(sess.Key(), sess.HarnessHome)

	if _, err := os.Lstat(sess.HarnessHome); err == nil {
		t.Fatal("the home was not removed")
	}
	if path, ok := mgr.store.CodexHome(sess.Key(), login); ok {
		t.Errorf("the record still names %q", path)
	}
}

func TestOtherRuntimesKeepTheirHomeNames(t *testing.T) {
	// goose always gets a private home. opencode gets one only for a local
	// provider, which no session here can declare; its spec is pinned in
	// internal/runtime.
	mgr := codexManager(t)
	sess := sessionFor("coder", "goose")
	mgr.planLaunch(sess)
	if sess.HarnessHome != mgr.harnessHomeFor(sess.Key()) {
		t.Errorf("goose home = %q, want %q", sess.HarnessHome, mgr.harnessHomeFor(sess.Key()))
	}
}

// The length rule asks whether a new home would fit where it would really be
// made, measured as written and resolved, the way a recorded home is measured.
// A restart then keeps the home it has.
func TestCodexHomeIsKeptWhenANewOneWouldNotFitEither(t *testing.T) {
	// limitBelow is a socket limit that the home in use does not fit under.
	limitBelow := func(t *testing.T, home string) int {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(home)
		if err != nil {
			t.Fatal(err)
		}
		return len(filepath.Join(resolved, serverSocket))
	}
	t.Run("a base behind a link", func(t *testing.T) {
		mgr := codexManager(t)
		t.Setenv("CODEX_HOME", loginDir(t))
		long := filepath.Join(t.TempDir(), strings.Repeat("r", 60))
		mkPrivate(t, long)
		linked := filepath.Join(shortBase(t), "p")
		if err := os.Symlink(long, linked); err != nil {
			t.Fatal(err)
		}
		mgr.HarnessHomeDir = filepath.Join(linked, "h")
		mkPrivate(t, mgr.HarnessHomeDir)
		first := launchCodex(t, mgr)

		mgr.socketLimitOverride = limitBelow(t, first)
		if got := launchCodex(t, mgr); got != first {
			t.Errorf("home = %q, want %q kept", got, first)
		}
	})
	t.Run("the long temporary base", func(t *testing.T) {
		mgr, _ := recheckManager(t)
		mgr.socketLimitOverride = 1 << 20
		t.Setenv("CODEX_HOME", loginDir(t))
		short := shortBase(t)
		long := filepath.Join(t.TempDir(), strings.Repeat("l", 60))
		mkPrivate(t, long)
		mgr.HarnessHomeDir = filepath.Join(short, "h")
		mgr.harnessChain = []string{mgr.HarnessHomeDir, long}
		plant(t, mgr.HarnessHomeDir) // the default base is no longer private
		first := launchCodex(t, mgr)
		if !underBase(first, long) {
			t.Fatalf("home = %q, want it under %q", first, long)
		}

		mgr.socketLimitOverride = limitBelow(t, first)
		if got := launchCodex(t, mgr); got != first {
			t.Errorf("home = %q, want %q kept", got, first)
		}
	})
}
