package session

import (
	"os"
	"path/filepath"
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

// The home sweep leaves a home alone while its seat is starting.
func TestSweepLeavesTheHomeOfAStartingSeat(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, sess := startingManager(t, fake.New())

	swept := make(chan struct{})
	var got HomeSweep
	linked := false
	mgr.homeLinked = func() {
		linked = true
		go func() {
			defer close(swept)
			s := ownSweeper(mgr)
			got = s.sweep(true)
		}()
		// Give the sweep the chance to finish while the seat is still starting.
		select {
		case <-swept:
		case <-time.After(500 * time.Millisecond):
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
