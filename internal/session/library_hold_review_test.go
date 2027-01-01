package session

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// gateHost is a host whose checks can be made to hang, and whose accepted list
// can fail to be read.
type gateHost struct {
	*libHost
	mu     sync.Mutex
	gate   chan struct{}
	calls  int
	accErr error
}

func newGateHost(t *testing.T) *gateHost {
	t.Helper()
	h, _ := newHost(t, "ratified")
	return &gateHost{libHost: h}
}

func (h *gateHost) Roots() ([]string, error) {
	h.mu.Lock()
	h.calls++
	gate := h.gate
	h.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return h.roots, nil
}

func (h *gateHost) Accepted() ([]config.AcceptedLibrary, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepted, h.accErr
}

func (h *gateHost) set(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f()
}

// hang makes later checks wait, and returns what lets them go.
func (h *gateHost) hang(t *testing.T) func() {
	t.Helper()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	h.set(func() { h.gate = gate })
	return release
}

func (h *gateHost) checks(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.mu.Lock()
		got := h.calls
		h.mu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("checks started = %d, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func clock(mgr *Manager) func(time.Duration) {
	var mu sync.Mutex
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mgr.Clock = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	return func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
}

func noHold(t *testing.T, mgr *Manager) {
	t.Helper()
	if holds := mgr.store.LibraryHolds(); len(holds) != 0 {
		t.Fatalf("the role is held: %v", holds)
	}
}

func edit(t *testing.T, mgr *Manager, f func(*api.Role)) {
	t.Helper()
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error {
		f(&team.Roles[0])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func release(t *testing.T, mgr *Manager) {
	t.Helper()
	if _, err := mgr.ReleaseLibraryHold("acme", "squad", "builder"); err != nil {
		t.Fatal(err)
	}
}

// A check that never returns is held after an hour, and no second one runs.
func TestACheckThatNeverEndsIsHeld(t *testing.T) {
	h := newGateHost(t)
	mgr := libManager(t, h.libHost, libName)
	mgr.Libraries = h
	pass := clock(mgr)
	let := h.hang(t)
	wantRefused(t, start(mgr, "builder"), checking)
	pass(2 * time.Minute)
	wantRefused(t, start(mgr, "builder"), "has not finished")
	pass(61 * time.Minute)
	wantRefused(t, start(mgr, "builder"), "held until")
	h.checks(t, 1)
	let()
	time.Sleep(50 * time.Millisecond)
	wantRefused(t, start(mgr, "builder"), "did not finish", "held until")
}

// A reset during a check drops what that check says, and starts another.
func TestAResetDuringACheckDropsItsResult(t *testing.T) {
	h := newGateHost(t)
	listed := h.accepted
	h.accepted = nil
	mgr := libManager(t, h.libHost, libName)
	mgr.Libraries = h
	old := h.hang(t)
	wantRefused(t, start(mgr, "builder"), checking)
	h.checks(t, 1)
	release(t, mgr)
	h.set(func() { h.accepted = listed })
	next := h.hang(t)
	wantRefused(t, start(mgr, "builder"), checking)
	h.checks(t, 2)
	old()
	time.Sleep(50 * time.Millisecond)
	noHold(t, mgr)
	next()
	mustStart(t, settled(t, mgr))
}

// An apply during a check does the same.
func TestAnApplyDuringACheckStartsAnother(t *testing.T) {
	h := newGateHost(t)
	mgr := libManager(t, h.libHost, libName)
	mgr.Libraries = h
	old := h.hang(t)
	wantRefused(t, start(mgr, "builder"), checking)
	h.checks(t, 1)
	edit(t, mgr, func(r *api.Role) { r.Runtime.Env = map[string]string{"CHANGED": "yes"} })
	next := h.hang(t)
	wantRefused(t, start(mgr, "builder"), checking)
	h.checks(t, 2)
	old()
	next()
	mustStart(t, settled(t, mgr))
}

// At most three out-of-date checks may still be running for one role.
func TestAFourthStuckCheckIsNotStarted(t *testing.T) {
	h := newGateHost(t)
	mgr := libManager(t, h.libHost, libName)
	mgr.Libraries = h
	h.hang(t)
	for n := 1; n <= 3; n++ {
		wantRefused(t, start(mgr, "builder"), checking)
		h.checks(t, n)
		release(t, mgr)
	}
	wantRefused(t, start(mgr, "builder"), "still running; restart marvel if they do not end")
	h.checks(t, 3)
}

// A held role that an apply turns into a run is no longer held.
func TestAHeldRoleTurnedIntoARunIsReleased(t *testing.T) {
	for name, mark := range map[string]func(*api.Role){
		"headless":  func(r *api.Role) { r.Runtime.Mode = api.RuntimeModeHeadless },
		"scheduled": func(r *api.Role) { r.Schedule = &api.SchedulePolicy{} },
	} {
		t.Run(name, func(t *testing.T) {
			host, _ := newHost(t, "ratified")
			listed := host.accepted
			host.accepted = nil
			mgr := libManager(t, host, libName)
			wantRefused(t, settled(t, mgr), "held until")
			host.accepted = listed
			edit(t, mgr, mark)
			mustStart(t, settled(t, mgr))
			noHold(t, mgr)
		})
	}
}

// A one-off run with another runtime does not hold the role it names.
func TestARunWithAnotherRuntimeDoesNotHoldTheRole(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	run := func() error {
		return mgr.Create(&api.Session{
			Workspace: "acme", Team: "squad", Role: "builder", Name: "squad-builder-g1-9",
			Runtime: api.Runtime{Name: "codex", Command: "codex"},
		})
	}
	err := run()
	for deadline := time.Now().Add(5 * time.Second); err != nil && time.Now().Before(deadline); err = run() {
		if !errors.Is(err, ErrPlacementRefused) || !containsChecking(err) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	wantRefused(t, err, "claude adapter only")
	noHold(t, mgr)
	mustStart(t, settled(t, mgr))
}

// A read that fails may work later: it is retried for an hour, then held.
func TestAFailedReadIsRetriedBeforeItHolds(t *testing.T) {
	h := newGateHost(t)
	h.accErr = &testPathError
	mgr := libManager(t, h.libHost, libName)
	mgr.Libraries = h
	pass := clock(mgr)
	wantRefused(t, settled(t, mgr), "accepted list")
	noHold(t, mgr)
	for range 11 {
		pass(6 * time.Minute)
		wantRefused(t, settled(t, mgr), "accepted list")
	}
	wantRefused(t, start(mgr, "builder"), "held until")
}

// A failure long after an old one starts a new hour.
func TestAnOldRetryCountDoesNotHold(t *testing.T) {
	h := newGateHost(t)
	mgr := libManager(t, h.libHost, libName)
	mgr.Libraries = h
	pass := clock(mgr)
	for range 2 {
		let := h.hang(t)
		wantRefused(t, start(mgr, "builder"), checking)
		pass(2 * time.Minute)
		let()
		idle(t, mgr)
		pass(2 * time.Hour)
	}
	noHold(t, mgr)
}

// A restart loses a count that was still running.
func TestARestartStartsTheRetryCountAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	store := api.NewStore()
	if err := store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	h := newGateHost(t)
	mgr := libManagerOn(t, store, h.libHost, libName)
	mgr.Libraries = h
	pass := clock(mgr)
	let := h.hang(t)
	wantRefused(t, start(mgr, "builder"), checking)
	pass(2 * time.Minute)
	let()
	idle(t, mgr)
	if err := store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	reopened := api.NewStore()
	if err := reopened.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.CloseBolt() })
	second := NewManager(reopened, fake.New())
	second.ProjectionDir = t.TempDir()
	second.Libraries = h
	pass = clock(second)
	pass(2 * time.Hour)
	let = h.hang(t)
	wantRefused(t, start(second, "builder"), checking)
	pass(2 * time.Minute)
	let()
	idle(t, second)
	noHold(t, second)
}

// An apply that moves the workspace releases a hold about placement.
func TestAPlacementChangeReleasesAHold(t *testing.T) {
	host, _ := newHost(t, "ratified")
	listed := host.accepted
	host.accepted = nil
	mgr := libManager(t, host, libName)
	wantRefused(t, settled(t, mgr), "held until")
	host.accepted = listed
	if err := mgr.store.UpdateWorkspace("acme", func(w *api.Workspace) error {
		w.Placement = api.PlacementLocalhost
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mustStart(t, settled(t, mgr))
}

// What the definition cannot be applied to is held, by marvel's own rule or by
// the adapter's.
func TestARefusalToApplyTheDefinitionHolds(t *testing.T) {
	for name, mark := range map[string]struct {
		edit func(*api.Role)
		want string
	}{
		"planned": {func(r *api.Role) {
			r.Runtime.Env = map[string]string{"DIRECTOR_GLOBAL_DOMAIN": "x"}
		}, "does not hold the global tier"},
		"adapter": {func(r *api.Role) {
			r.Runtime.Args = []string{"--"}
		}, "ends the flags"},
	} {
		t.Run(name, func(t *testing.T) {
			host, _ := newHost(t, "ratified")
			mgr := libManager(t, host, libName)
			edit(t, mgr, mark.edit)
			team, err := mgr.store.GetTeam("acme/squad")
			if err != nil {
				t.Fatal(err)
			}
			run := func() error {
				return mgr.Create(&api.Session{
					Workspace: "acme", Team: "squad", Role: "builder", Name: "squad-builder-g1-0",
					Runtime: team.Roles[0].Runtime,
				})
			}
			err = run()
			for deadline := time.Now().Add(5 * time.Second); err != nil && containsChecking(err) && time.Now().Before(deadline); err = run() {
				time.Sleep(10 * time.Millisecond)
			}
			wantRefused(t, err, mark.want)
			wantRefused(t, run(), mark.want, "held until")
		})
	}
}

// A spawn line that cannot be written may work later.
func TestAnUnwritableSpawnLogIsRetriedBeforeItHolds(t *testing.T) {
	host, _ := newHost(t, "ratified")
	host.spawnLog = t.TempDir()
	mgr := libManager(t, host, libName)
	mgr.driver = again{mgr.driver}
	pass := clock(mgr)
	wantRefused(t, settled(t, mgr), "spawn log")
	noHold(t, mgr)
	for range 11 {
		pass(6 * time.Minute)
		wantRefused(t, settled(t, mgr), "spawn log")
	}
	wantRefused(t, start(mgr, "builder"), "held until")
}

// again asks for a tmux session that is there already without complaint, as
// the real driver does.
type again struct{ TmuxDriver }

func (d again) NewSession(name string) error {
	_ = d.TmuxDriver.NewSession(name)
	return nil
}

var testPathError = fs.PathError{Op: "read", Path: "config.yaml", Err: errors.New("input/output error")}

func containsChecking(err error) bool { return strings.Contains(err.Error(), checking) }
