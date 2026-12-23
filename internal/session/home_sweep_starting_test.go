package session

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// startingManager is a manager that can run a codex seat through Create over
// the driver, with its homes in the test's own base. No harness is run.
func startingManager(t *testing.T, driver TmuxDriver) (*Manager, *api.Session) {
	t.Helper()
	t.Setenv("CODEX_HOME", loginDir(t))
	store := api.NewStore()
	mgr := NewManager(store, driver)
	mgr.HarnessHomeDir = t.TempDir()
	if err := os.Chmod(mgr.HarnessHomeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.ProjectionDir = t.TempDir()
	mgr.skipBaseCheck = true
	mgr.socketLimitOverride = 1 << 20

	m, err := api.ParseManifestBytes([]byte(sessionIDManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(store); err != nil {
		t.Fatal(err)
	}
	sess := sessionFor("coder", "codex")
	sess.Runtime.Command = "/bin/sleep"
	return mgr, sess
}

// ownSweeper is the manager's sweeper, looking only in the test's own base.
func ownSweeper(mgr *Manager) homeSweeper {
	s := mgr.homeSweeper()
	s.bases, s.tmpDir = []string{mgr.HarnessHomeDir}, ""
	return s
}

// listedLive checks that the sweep listed the home as live and left it there.
func listedLive(t *testing.T, got HomeSweep, home string) {
	t.Helper()
	for _, e := range got.Homes {
		if e.Path == home {
			if e.State != HomeLive || e.Removed {
				t.Errorf("listed %q (%s), removed %v, want live", e.State, e.Why, e.Removed)
			}
			if _, err := os.Lstat(home); err != nil {
				t.Errorf("the home of the starting seat is gone: %v", err)
			}
			return
		}
	}
	t.Errorf("the sweep did not list %s: %+v", home, got.Homes)
}

// A sweep that reaches the lock while the home is being prepared lists it as
// live. The guard for the mark itself is the pane spawn case below: without the
// mark this one can still pass, when the record is committed first.
func TestSweepLeavesTheHomeOfAStartingSeat(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, sess := startingManager(t, fake.New())

	// trying is closed just before the sweep tries the lock, so the launch does
	// not go on before the sweep is there.
	swept, trying := make(chan struct{}), make(chan struct{})
	var got HomeSweep
	linked := false
	mgr.homeLinked = func() {
		linked = true
		go func() {
			defer close(swept)
			s := ownSweeper(mgr)
			hold := s.hold
			s.hold = func() func() {
				close(trying)
				return hold()
			}
			got = s.sweep(true)
		}()
		select {
		case <-trying:
		case <-time.After(10 * time.Second):
			t.Error("the sweep never reached the home")
		}
	}

	if err := mgr.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !linked {
		t.Fatal("the launch made no codex home")
	}
	select {
	case <-swept:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep did not finish after the seat had started")
	}

	listedLive(t, got, sess.HarnessHome)
}

// spawnSweep runs during while the pane is being spawned.
type spawnSweep struct {
	TmuxDriver
	during func()
}

func (d *spawnSweep) NewPaneAt(session, command, title, dir string, envs map[string]string, keepOnExit bool) (string, error) {
	d.during()
	return d.TmuxDriver.NewPaneAt(session, command, title, dir, envs, keepOnExit)
}

func TestSweepDuringThePaneSpawnListsTheHomeAsLive(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	driver := &spawnSweep{TmuxDriver: fake.New()}
	mgr, sess := startingManager(t, driver)
	ran := false
	driver.during = func() {
		ran = true
		s := ownSweeper(mgr)
		listedLive(t, s.sweep(true), sess.HarnessHome)
	}
	if err := mgr.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !ran {
		t.Fatal("no pane was spawned")
	}
}

// markedHome is a home in the test's base, marked as a starting seat's.
func markedHome(t *testing.T) (*Manager, *api.Session, string) {
	t.Helper()
	mgr, sess := startingManager(t, fake.New())
	home := filepath.Join(mgr.HarnessHomeDir, "0123456789ab")
	mkPrivate(t, home)
	return mgr, sess, home
}

// A seat finishes starting between two of the sweep's reads: its record is
// committed and its mark dropped.
func TestSweepKeepsAHomeWhoseSeatFinishesStartingBetweenTheReads(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, sess, home := markedHome(t)
	mgr.markStarting(sess.Key(), home)
	s := ownSweeper(mgr)

	held, finished := false, false
	finish := func() {
		if !held || finished {
			return
		}
		finished = true
		sess.HarnessHome = home
		if err := mgr.store.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
		mgr.doneStarting(sess.Key())
	}
	starting, recorded, hold := s.starting, s.recordedNow, s.hold
	s.hold = func() func() { release := hold(); held = true; return release }
	s.starting = func() []string { v := starting(); finish(); return v }
	s.recordedNow = func() []string { v := recorded(); finish(); return v }

	got := s.sweep(true)
	if !finished {
		t.Fatal("the seat never finished starting")
	}
	listedLive(t, got, home)
}

// The home at the path is another directory by the time the sweep stops
// waiting, and it belongs to a starting seat.
func TestSweepLooksAgainAtTheHomeAfterItWaits(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, sess, home := markedHome(t)
	s := ownSweeper(mgr)
	hold := s.hold
	s.hold = func() func() {
		release := hold()
		if err := os.Rename(home, home+".before"); err != nil {
			t.Fatal(err)
		}
		mkPrivate(t, home)
		mgr.markStarting(sess.Key(), home)
		return release
	}

	listedLive(t, s.sweep(true), home)
}

// The last check before a removal reads the starting homes too.
func TestSweepChecksTheStartingHomesBeforeItRemoves(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, _, home := markedHome(t)
	s := ownSweeper(mgr)
	reads := 0
	s.starting = func() []string {
		reads++
		if reads == 1 {
			return nil
		}
		return []string{home}
	}

	s.sweep(true)
	if _, err := os.Lstat(home); err != nil {
		t.Errorf("a home listed as starting at the last check was removed: %v", err)
	}
}

// heldRemoval starts a confirmed sweep that stops inside the removal of the one
// home there is to remove, and returns what lets it finish.
func heldRemoval(t *testing.T, mgr *Manager) (release func()) {
	t.Helper()
	s := ownSweeper(mgr)
	entered, gate, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	enter := sync.OnceFunc(func() { close(entered) })
	s.removeAll = func(path string) error {
		enter()
		<-gate
		return os.RemoveAll(path)
	}
	go func() {
		defer close(done)
		s.sweep(true)
	}()
	release = sync.OnceFunc(func() { close(gate); <-done })
	t.Cleanup(release)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep removed nothing")
	}
	return release
}

// launchDuringRemoval plans a launch and fails if it waits for the removal.
func launchDuringRemoval(t *testing.T, mgr *Manager, sess *api.Session) launchPlan {
	t.Helper()
	got := make(chan launchPlan, 1)
	go func() { got <- mgr.planLaunch(sess) }()
	select {
	case plan := <-got:
		return plan
	case <-time.After(5 * time.Second):
		t.Fatal("the launch waited for the removal")
		return launchPlan{}
	}
}

func TestLaunchGetsThroughWhileAHomeIsRemoved(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, sess, _ := markedHome(t) // an orphan: nothing marks it here
	heldRemoval(t, mgr)

	if plan := launchDuringRemoval(t, mgr, sess); plan.homeRefusal != "" || sess.HarnessHome == "" {
		t.Errorf("refusal %q, home %q", plan.homeRefusal, sess.HarnessHome)
	}
}

func TestLaunchDoesNotTakeAHomeBeingRemoved(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, sess, home := markedHome(t)
	login := os.Getenv("CODEX_HOME")
	if err := os.Symlink(filepath.Join(login, "auth.json"), filepath.Join(home, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := mgr.store.PutCodexHome(api.CodexHome{Session: sess.Key(), Login: login, Path: home}); err != nil {
		t.Fatal(err)
	}
	heldRemoval(t, mgr)

	if plan := launchDuringRemoval(t, mgr, sess); plan.homeRefusal != "" || sess.HarnessHome == home {
		t.Errorf("refusal %q, home %q, want another home than %q", plan.homeRefusal, sess.HarnessHome, home)
	}
}

// A goose home is named from the seat, so there is no other to give it: the
// seat is held, without waiting, and starts once the removal is over.
func TestLaunchIsHeldWhileItsNamedHomeIsRemoved(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, _ := startingManager(t, fake.New())
	sess := sessionFor("coder", "goose")
	home := mgr.harnessHomeFor(sess.Key())
	mkPrivate(t, home)
	release := heldRemoval(t, mgr)

	if plan := launchDuringRemoval(t, mgr, sess); !strings.Contains(plan.homeRefusal, "being removed") {
		t.Errorf("refusal = %q, want the seat held while its home is removed", plan.homeRefusal)
	}
	release()
	sess = sessionFor("coder", "goose")
	if plan := mgr.planLaunch(sess); plan.homeRefusal != "" || sess.HarnessHome != home {
		t.Errorf("after the removal: refusal %q, home %q", plan.homeRefusal, sess.HarnessHome)
	}
}
