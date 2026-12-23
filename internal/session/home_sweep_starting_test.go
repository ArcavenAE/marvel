package session

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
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
	return heldRemovalAfter(t, mgr, nil)
}

// heldRemovalAfter is heldRemoval with first, when set, run on the home before
// the removal stops, so a test can hold a removal that is halfway.
func heldRemovalAfter(t *testing.T, mgr *Manager, first func(path string)) (release func()) {
	t.Helper()
	s := ownSweeper(mgr)
	entered, gate, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	enter := sync.OnceFunc(func() { close(entered) })
	s.removeAll = func(path string) error {
		if first != nil {
			first(path)
		}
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

// The removal has taken the directory and has not finished. The launch is held,
// and nothing is made where the home was.
func TestLaunchTouchesNoNamedHomeBeingRemoved(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	for name, skipBaseCheck := range map[string]bool{"base check": false, "no base check": true} {
		t.Run(name, func(t *testing.T) {
			mgr, _ := startingManager(t, fake.New())
			mgr.skipBaseCheck = skipBaseCheck
			sess := sessionFor("coder", "goose")
			home := mgr.harnessHomeFor(sess.Key())
			mkPrivate(t, home)
			heldRemovalAfter(t, mgr, func(path string) {
				if err := os.RemoveAll(path); err != nil {
					t.Error(err)
				}
			})

			if plan := launchDuringRemoval(t, mgr, sess); !strings.Contains(plan.homeRefusal, "being removed") {
				t.Errorf("refusal = %q, want the seat held while its home is removed", plan.homeRefusal)
			}
			if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the launch made the home again while it was being removed: %v", err)
			}
		})
	}
}

// seedingAdapter asks for a home named from the seat and runs seed on it.
type seedingAdapter struct {
	runtime.Adapter
	seed func(dir string) error
}

func (a seedingAdapter) SessionHome(*runtime.LaunchContext) (runtime.SessionHomeSpec, bool) {
	return runtime.SessionHomeSpec{EnvVar: "SEAT_HOME", Seed: a.seed}, true
}

// The removal ends while the home is being prepared. The launch is held, or the
// home it takes is there.
func TestLaunchWhoseHomesRemovalEndsWhileItIsPrepared(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, _ := startingManager(t, fake.New())
	sess := sessionFor("coder", "goose")
	home := mgr.harnessHomeFor(sess.Key())
	mkPrivate(t, home)
	release := heldRemoval(t, mgr)
	adapter := seedingAdapter{seed: func(string) error { release(); return nil }}

	lctx := &runtime.LaunchContext{Session: sess}
	if hold := mgr.prepareSessionHome(lctx, adapter); hold == nil {
		if _, err := os.Stat(lctx.HarnessHomePath); err != nil {
			t.Errorf("the launch takes a home that is not there: %v", err)
		}
	}
}

// A home listed as being removed still matches once its directory is gone,
// however the path to it is spelled.
func TestBeingRemovedMatchesAHomeThatIsGone(t *testing.T) {
	t.Parallel()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for name, spelling := range map[string]struct{ marked, asked string }{
		"same":                {real, real},
		"marked through link": {link, real},
		"asked through link":  {real, link},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := NewManager(api.NewStore(), fake.New())
			marked := filepath.Join(spelling.marked, strings.ReplaceAll(name, " ", "-"))
			asked := filepath.Join(spelling.asked, filepath.Base(marked))
			mkPrivate(t, marked)
			done := mgr.markRemoving(marked)
			if err := os.Remove(marked); err != nil {
				t.Fatal(err)
			}

			if !mgr.beingRemoved(asked) {
				t.Errorf("%s is listed, and %s is not matched", marked, asked)
			}
			if mgr.beingRemoved(asked + "-other") {
				t.Error("another home is matched")
			}
			done()
			if mgr.beingRemoved(asked) {
				t.Error("still matched after the removal ended")
			}
		})
	}
}

// A home being removed needs nothing from anyone, so the hold does not ask for
// the directory to be fixed. Any other hold still does.
func TestHoldForAHomeBeingRemovedAsksNothingOfTheOperator(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, _ := startingManager(t, fake.New())
	sess := sessionFor("coder", "goose")
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + harnessHomeRefusalSuffix
	message := func(why string) string {
		t.Helper()
		if err := mgr.refuseHome(sess, why, events.KindSessionPlacementRefused); err == nil {
			t.Fatal("the seat was not refused")
		}
		mgr.refusedMu.Lock()
		defer mgr.refusedMu.Unlock()
		return mgr.refused[key].Message
	}

	removing := message(removalRefusal(mgr.harnessHomeFor(sess.Key())))
	if strings.Contains(removing, "remove or fix") || !strings.HasSuffix(removing, "(it starts on a later pass)") {
		t.Errorf("a home being removed: %q, want no action asked and a later pass named", removing)
	}
	if other := message("it is not a directory"); !strings.Contains(other, "remove or fix the directory") {
		t.Errorf("another hold: %q, want the directory named for fixing", other)
	}
}

// A home kept from an earlier attempt is not used while it is being removed.
func TestLaunchDoesNotTakeAKeptHomeBeingRemoved(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, sess, home := markedHome(t)
	login := os.Getenv("CODEX_HOME")
	mgr.setPendingHome(api.CodexHome{Session: sess.Key(), Login: login}.Key(), home)
	defer mgr.markRemoving(home)()

	if plan := mgr.planLaunch(sess); plan.homeRefusal != "" || sess.HarnessHome == home {
		t.Errorf("refusal %q, home %q, want another home than %q", plan.homeRefusal, sess.HarnessHome, home)
	}
}

// A second sweep leaves a home to the sweep that is already removing it.
func TestSweepLeavesAHomeAnotherSweepIsRemoving(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	mgr, _, home := markedHome(t)
	heldRemoval(t, mgr)

	got := ownSweeper(mgr).sweep(true)
	for _, e := range got.Homes {
		if e.Path == home {
			if e.Removed || e.Why != "a sweep is already removing it" {
				t.Errorf("removed %v (%s), want it left to the first sweep", e.Removed, e.Why)
			}
			return
		}
	}
	t.Errorf("the second sweep did not list %s: %+v", home, got.Homes)
}
