package session

import (
	"bytes"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// verdict starts the builder until no check is running.
func verdict(t *testing.T, mgr *Manager) error {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := start(mgr, "builder")
		running := err != nil && (strings.Contains(err.Error(), checking) || strings.Contains(err.Error(), "has not finished"))
		if !running || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// idle waits for the builder's check to end, and starts nothing.
func idle(t *testing.T, mgr *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mgr.libraryMu.Lock()
		c := mgr.libraryChecks["acme/squad/builder"]
		running := c != nil && c.running
		mgr.libraryMu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the check did not end")
}

// A check that passes after its time limit does not start the role.
func TestAPassAfterTheTimeLimitDoesNotStart(t *testing.T) {
	host, _ := newHost(t, "ratified")
	host.block = make(chan struct{})
	mgr := libManager(t, host, libName)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mgr.Clock = func() time.Time { return now }
	wantRefused(t, start(mgr, "builder"), checking)
	now = now.Add(2 * time.Minute)
	close(host.block)
	wantRefused(t, verdict(t, mgr), "1m")
	wantRefused(t, start(mgr, "builder"), "1m")
}

// A check that keeps running out of time is retried for an hour, then held.
func TestAnHourOfTimeoutsHoldsTheRole(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mgr.Clock = func() time.Time { return now }
	for range 12 {
		block := make(chan struct{})
		host.block = block
		wantRefused(t, start(mgr, "builder"))
		now = now.Add(2 * time.Minute)
		close(block)
		idle(t, mgr)
		now = now.Add(5 * time.Minute)
	}
	host.block = nil
	now = now.Add(10 * time.Minute)
	wantRefused(t, settled(t, mgr), "held")
}

// A held role is checked again when an apply changes what the check read.
func TestAChangeToTheRoleReleasesAHold(t *testing.T) {
	host, _ := newHost(t, "ratified")
	listed := host.accepted
	host.accepted = nil
	mgr := libManager(t, host, libName)
	wantRefused(t, settled(t, mgr), "accepted list")
	host.accepted = listed
	if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error {
		team.Roles[0].Runtime.Env = map[string]string{"CHANGED": "yes"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mustStart(t, settled(t, mgr))
}

// A hold and its reason are kept over a restart of marvel.
func TestAHoldIsKeptOverARestart(t *testing.T) {
	const marker = "marker-value-9f3a"
	host, _ := newHost(t, "ratified")
	listed := host.accepted
	host.accepted = nil
	path := filepath.Join(t.TempDir(), "state.db")

	store := api.NewStore()
	if err := store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	first := libManagerOn(t, store, host, libName)
	if err := store.UpdateTeam("acme/squad", func(team *api.Team) error {
		team.Roles[0].Params = map[string]any{"token": marker}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refusal := settled(t, first)
	wantRefused(t, refusal)
	said := []string{refusal.Error()}
	for _, e := range first.Events.(*events.Ring).Snapshot(events.Filter{}, 100) {
		said = append(said, e.Message)
	}
	if strings.Contains(strings.Join(said, "\n"), marker) {
		t.Fatalf("a parameter value reached a refusal: %q", said)
	}
	if err := first.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}

	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bolt.Bucket) error {
			return b.ForEach(func(k, v []byte) error {
				// The team's own record holds its parameters; nothing else may.
				if string(name) != "teams" && bytes.Contains(v, []byte(marker)) {
					t.Errorf("a parameter value is stored in %s/%s", name, k)
				}
				return nil
			})
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	host.accepted = listed
	reopened := api.NewStore()
	if err := reopened.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.CloseBolt() })
	second := NewManager(reopened, fake.New())
	second.ProjectionDir = t.TempDir()
	second.Events = events.NewRing(32)
	second.Libraries = host
	second.adapters.Register(&placementSpy{})
	wantRefused(t, start(second, "builder"), strings.TrimSuffix(strings.SplitN(refusal.Error(), ": ", 2)[1], ": "+ErrPlacementRefused.Error()))

	if err := reopened.UpdateTeam("acme/squad", func(team *api.Team) error {
		team.Roles[0].Params = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mustStart(t, settled(t, second))
}

// A check that was running when marvel stopped is not a hold: it runs again.
func TestARunningCheckIsNotAHoldAfterARestart(t *testing.T) {
	host, _ := newHost(t, "ratified")
	path := filepath.Join(t.TempDir(), "state.db")
	store := api.NewStore()
	if err := store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	stuck := *host
	stuck.block = make(chan struct{})
	first := libManagerOn(t, store, &stuck, libName)
	wantRefused(t, start(first, "builder"), checking)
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
	second.Libraries = host
	second.adapters.Register(&placementSpy{})
	mustStart(t, settled(t, second))
	close(stuck.block)
	idle(t, first)
}

// slowHost takes two minutes of the test's clock for each check.
type slowHost struct {
	*libHost
	mu     sync.Mutex
	now    time.Time
	checks []time.Time
}

func (h *slowHost) add(d time.Duration) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
	return h.now
}

func (h *slowHost) Roots() ([]string, error) {
	h.checks = append(h.checks, h.add(0))
	h.add(2 * time.Minute)
	return h.libHost.Roots()
}

// The pause between retries grows, up to five minutes.
func TestTimeoutRetriesPauseLonger(t *testing.T) {
	base, _ := newHost(t, "ratified")
	mgr := libManager(t, base, libName)
	begin := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	host := &slowHost{libHost: base, now: begin}
	mgr.Libraries = host
	mgr.Clock = func() time.Time { return host.add(0) }
	for host.add(10*time.Second).Sub(begin) < 50*time.Minute {
		wantRefused(t, start(mgr, "builder"))
		idle(t, mgr)
	}
	var last time.Duration
	for i := 1; i < len(host.checks); i++ {
		pause := host.checks[i].Sub(host.checks[i-1]) - 2*time.Minute
		if pause < last || pause > 5*time.Minute+10*time.Second {
			t.Errorf("pause %d is %v after %v, want no shorter and at most 5m", i, pause, last)
		}
		last = pause
	}
	if last < 5*time.Minute {
		t.Errorf("the last pause is %v after %d checks, want 5m", last, len(host.checks))
	}
}

// A run is never held: it is checked again after a minute, and no row is kept.
func TestAHeadlessOrScheduledRoleIsNotHeld(t *testing.T) {
	for name, mark := range map[string]func(*api.Role){
		"headless":  func(r *api.Role) { r.Runtime.Mode = api.RuntimeModeHeadless },
		"scheduled": func(r *api.Role) { r.Schedule = &api.SchedulePolicy{} },
	} {
		t.Run(name, func(t *testing.T) {
			host, _ := newHost(t, "ratified")
			listed := host.accepted
			host.accepted = nil
			mgr := libManager(t, host, libName)
			if err := mgr.store.UpdateTeam("acme/squad", func(team *api.Team) error {
				mark(&team.Roles[0])
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			mgr.Clock = func() time.Time { return now }
			wantRefused(t, settled(t, mgr), "accepted list")
			if holds := mgr.store.LibraryHolds(); len(holds) != 0 {
				t.Fatalf("a run is held: %v", holds)
			}
			host.accepted = listed
			wantRefused(t, settled(t, mgr), "accepted list")
			now = now.Add(61 * time.Second)
			mustStart(t, settled(t, mgr))
		})
	}
}
