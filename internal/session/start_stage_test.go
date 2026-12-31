package session

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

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
}
