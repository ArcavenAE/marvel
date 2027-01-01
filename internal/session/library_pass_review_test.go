package session

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
)

// lateHost runs then on one read of the accepted list, and answers that read
// with what then returns. The third read is the last look before the pane.
type lateHost struct {
	*libHost
	reads chan struct{}
	at    int
	then  func() ([]config.AcceptedLibrary, error)
}

func (h *lateHost) Accepted() ([]config.AcceptedLibrary, error) {
	h.reads <- struct{}{}
	if len(h.reads) == h.at {
		return h.then()
	}
	return h.accepted, nil
}

func lateManager(t *testing.T, then func(*Manager, *libHost) ([]config.AcceptedLibrary, error)) *Manager {
	t.Helper()
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	h := &lateHost{libHost: host, reads: make(chan struct{}, 100), at: 3}
	h.then = func() ([]config.AcceptedLibrary, error) { return then(mgr, host) }
	mgr.Libraries = h
	return mgr
}

// A reset while a start is past its check: the start leaves no hold and no
// count behind.
func TestAResetAfterThePassLeavesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		answer func(*libHost) ([]config.AcceptedLibrary, error)
		starts bool
	}{
		"lasting refusal":                {func(*libHost) ([]config.AcceptedLibrary, error) { return nil, nil }, false},
		"lasting refusal after an apply": {func(*libHost) ([]config.AcceptedLibrary, error) { return nil, nil }, false},
		"retryable":                      {func(*libHost) ([]config.AcceptedLibrary, error) { return nil, errors.New("read failed") }, false},
		"success":                        {func(h *libHost) ([]config.AcceptedLibrary, error) { return h.accepted, nil }, true},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := lateManager(t, func(m *Manager, h *libHost) ([]config.AcceptedLibrary, error) {
				if name == "lasting refusal after an apply" {
					edit(t, m, func(r *api.Role) { r.Runtime.Env = map[string]string{"CHANGED": "yes"} })
				} else {
					release(t, m)
				}
				return tc.answer(h)
			})
			err := settled(t, mgr)
			if tc.starts {
				mustStart(t, err)
			} else {
				wantRefused(t, err)
			}
			noHold(t, mgr)
			mgr.libraryMu.Lock()
			defer mgr.libraryMu.Unlock()
			if c := mgr.libraryChecks["acme/squad/builder"]; c != nil && !c.firstFail.IsZero() {
				t.Errorf("the fresh record carries a count")
			}
		})
	}
}

// What fails about the role's libraries holds the role, whoever asked: before
// the check answers, and at the last look.
func TestAOneOffHoldsTheRoleForItsLibraries(t *testing.T) {
	oneOff := func(mgr *Manager) error {
		run := func() error {
			return mgr.Create(&api.Session{
				Workspace: "acme", Team: "squad", Role: "builder", Name: "squad-builder-g1-9",
				Runtime: api.Runtime{Name: "claude", Command: "claude", Args: []string{"--verbose"}},
			})
		}
		err := run()
		for err != nil && containsChecking(err) {
			err = run()
		}
		return err
	}
	t.Run("unlisted", func(t *testing.T) {
		host, _ := newHost(t, "ratified")
		host.accepted = nil
		mgr := libManager(t, host, libName)
		one := oneOff(mgr)
		wantRefused(t, one, "accepted list", "held until")
		wantRefused(t, start(mgr, "builder"), strings.SplitN(one.Error(), ": ", 2)[1])
	})
	t.Run("at the last look", func(t *testing.T) {
		mgr := lateManager(t, func(*Manager, *libHost) ([]config.AcceptedLibrary, error) { return nil, nil })
		wantRefused(t, oneOff(mgr), "accepted list")
		if holds := mgr.store.LibraryHolds(); len(holds) != 1 {
			t.Errorf("holds = %v, want one", holds)
		}
	})
}

type markerPanicHost struct{ *libHost }

func (markerPanicHost) Accepted() ([]config.AcceptedLibrary, error) { panic("marker-panic-7c1e") }

// A panic's own text, which can carry anything, goes nowhere.
func TestAPanicsTextIsKeptNowhere(t *testing.T) {
	logged := captureLog(t)
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	mgr.Libraries = markerPanicHost{host}
	err := settled(t, mgr)
	wantRefused(t, err, "library check failed")
	said := []string{err.Error(), logged.String()}
	for _, e := range mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 100) {
		said = append(said, e.Message)
	}
	for _, h := range mgr.store.LibraryHolds() {
		said = append(said, h.Reason)
	}
	if strings.Contains(strings.Join(said, "\n"), "marker-panic-7c1e") {
		t.Fatalf("the panic's text was kept: %q", said)
	}
}

// everyOther fails the read made when a passed check is used.
type everyOther struct {
	*libHost
	reads chan struct{}
}

func (h everyOther) Accepted() ([]config.AcceptedLibrary, error) {
	h.reads <- struct{}{}
	if len(h.reads)%2 == 0 {
		return nil, errors.New("read failed")
	}
	return h.accepted, nil
}

// The pauses between retries of a failure after the check are the same as the
// check's own: 30s, 1m, 2m, 4m, then 5m.
func TestPausesAfterAPassedCheckGrow(t *testing.T) {
	for name, build := range map[string]func(*testing.T) *Manager{
		"at the launch": func(t *testing.T) *Manager {
			host, _ := newHost(t, "ratified")
			host.spawnLog = t.TempDir()
			mgr := libManager(t, host, libName)
			mgr.driver = again{mgr.driver}
			return mgr
		},
		"when the pass is used": func(t *testing.T) *Manager {
			host, _ := newHost(t, "ratified")
			mgr := libManager(t, host, libName)
			mgr.Libraries = everyOther{libHost: host, reads: make(chan struct{}, 100)}
			return mgr
		},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := build(t)
			pass := clock(mgr)
			var got []time.Duration
			for range 6 {
				wantRefused(t, settled(t, mgr))
				mgr.libraryMu.Lock()
				pause := mgr.libraryChecks["acme/squad/builder"].pause
				mgr.libraryMu.Unlock()
				got = append(got, pause)
				pass(pause)
			}
			want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
			if !slices.Equal(got, want) {
				t.Errorf("pauses = %v, want %v", got, want)
			}
		})
	}
}
