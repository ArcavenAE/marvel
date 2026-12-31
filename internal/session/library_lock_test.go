package session

import (
	"errors"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// An ad-hoc run launches without the controller's lock, so a launch check can
// run beside an apply that clears a role's refusals.
func TestClearingARefusalBesideACheckDoesNotLockUp(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	wantRefused(t, settled(t, mgr), notYet)
	done := make(chan struct{}, 2)
	go func() {
		for i := 0; i < 20000; i++ {
			_ = start(mgr, "builder")
		}
		done <- struct{}{}
	}()
	go func() {
		for i := 0; i < 20000; i++ {
			mgr.ClearPlacementRefusal("acme", "squad", "other")
		}
		done <- struct{}{}
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("a check and a clear hold each other's lock")
		}
	}
}

// paneHook runs a function while a pane is being made, and can fail it.
type paneHook struct {
	*fake.Driver
	during func()
	err    error
}

func (p *paneHook) NewPaneAt(session, command, title, dir string, envs map[string]string, keepOnExit bool) (string, error) {
	if p.during != nil {
		p.during()
	}
	if p.err != nil {
		return "", p.err
	}
	return p.Driver.NewPaneAt(session, command, title, dir, envs, keepOnExit)
}

// plainBuilder is a manager whose builder role names no definition yet, and the
// apply that gives it one.
func plainBuilder(t *testing.T) (*Manager, *paneHook, func() error) {
	t.Helper()
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	driver := &paneHook{Driver: fake.New()}
	mgr.driver = driver
	define := func(definition string) error {
		return mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error {
			team.Roles[0].Definition = definition
			return nil
		})
	}
	if err := define(""); err != nil {
		t.Fatal(err)
	}
	return mgr, driver, func() error {
		return mgr.WithApplyLock(func() error { return define("role/builder") })
	}
}

func applied(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the apply never finished")
	}
}

func TestAnApplyWaitsForALaunchPastItsLastCheck(t *testing.T) {
	mgr, driver, apply := plainBuilder(t)
	done := make(chan error, 1)
	early := false
	driver.during = func() {
		go func() { done <- apply() }()
		select {
		case err := <-done:
			early = true
			done <- err
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err := start(mgr, "builder"); err != nil {
		t.Fatalf("the plain role did not start: %v", err)
	}
	if early {
		t.Error("the apply finished while the pane was being made")
	}
	applied(t, done)
}

func TestAnApplyBeforeTheLastCheckAsksForNoPane(t *testing.T) {
	mgr, driver, apply := plainBuilder(t)
	asked := false
	driver.during = func() { asked = true }
	mgr.adapters.Register(&applyDuringPrepare{apply: func() {
		if err := apply(); err != nil {
			t.Error(err)
		}
	}})
	wantRefused(t, start(mgr, "builder"))
	if asked {
		t.Error("a pane was asked for")
	}
	done := make(chan error, 1)
	go func() { done <- apply() }()
	applied(t, done)
}

func TestAnApplyFinishesAfterAFailedSpawn(t *testing.T) {
	mgr, driver, apply := plainBuilder(t)
	driver.err = errors.New("no pane")
	if err := start(mgr, "builder"); err == nil {
		t.Fatal("control: the spawn did not fail")
	}
	done := make(chan error, 1)
	go func() { done <- apply() }()
	applied(t, done)
}
