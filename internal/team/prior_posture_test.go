package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// RB2 of docs/design/resume-on-boot.md section 2.1 and section 3: the start
// derivation records the posture it overwrote, keeps it across a second cold
// start, and the next non-start writer clears it.

// seedConvergedByOperator creates a team persisted at converge by the operator
// at t0, the state a running team leaves in bolt before a reboot.
func seedConvergedByOperator(t *testing.T, store *api.Store, key string, t0 time.Time) {
	t.Helper()
	createPostureTeam(t, store, "a", api.PostureConverge, []api.Role{sleepRole("w", 1)})
	stampPosture(t, store, key, api.PostureSourceOperator, t0)
}

// wantPrior checks that team ws/a carries the given posture, set by the
// operator at the given time, as its prior.
func wantPrior(t *testing.T, store *api.Store, posture api.ConvergencePosture, at time.Time) {
	const src = api.PostureSourceOperator
	t.Helper()
	const key = "ws/a"
	tm, err := store.GetTeam(key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	if tm.PriorPosture == nil {
		// Not fatal: a later check in the same test (the second start, the
		// control team) must still run and report while this one is red.
		t.Errorf("%s PriorPosture = nil, want %s from %s at %v", key, posture, src, at)
		return
	}
	got := *tm.PriorPosture
	if got.Posture != posture || got.Source != src || !got.SetAt.Equal(at) {
		t.Errorf("%s PriorPosture = %+v, want {%s %s %v}", key, got, posture, src, at)
	}
}

func wantNoPrior(t *testing.T, store *api.Store, key string) {
	t.Helper()
	tm, err := store.GetTeam(key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	if tm.PriorPosture != nil {
		t.Errorf("%s PriorPosture = %+v, want nil", key, *tm.PriorPosture)
	}
}

// A team the operator converged, started cold twice, keeps the converge fact:
// the first start writes hold from start and records what it overwrote, and the
// second start must not overwrite that record with the first start's hold.
func TestColdStartCarriesThePriorPostureAcrossTwoStarts(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	store := api.NewStore()
	ctrl := NewController(store, nil)
	ctrl.now = newTestClock(t0.Add(24 * time.Hour)).Now
	seedConvergedByOperator(t, store, "ws/a", t0)
	// A team the operator held has nothing overwritten, so it carries nothing.
	createPostureTeam(t, store, "b", api.PostureHold, []api.Role{sleepRole("w", 1)})
	stampPosture(t, store, "ws/b", api.PostureSourceOperator, t0)

	for start := 1; start <= 2; start++ {
		if err := ctrl.InitConvergencePosture(); err != nil {
			t.Fatalf("InitConvergencePosture #%d: %v", start, err)
		}
		tm, _ := store.GetTeam("ws/a")
		if tm.Posture() != api.PostureHold || tm.PostureSource != api.PostureSourceStart {
			t.Fatalf("start #%d: posture %q from %q, want hold from start", start, tm.Posture(), tm.PostureSource)
		}
		t.Logf("after start #%d", start)
		wantNoPrior(t, store, "ws/b")
		wantPrior(t, store, api.PostureConverge, t0)
	}
}

// converge --hold by the operator ends the carried fact: the operator has now
// said what the team should do.
func TestOperatorHoldClearsThePriorPosture(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	store := api.NewStore()
	ctrl := NewController(store, nil)
	ctrl.now = newTestClock(t0.Add(24 * time.Hour)).Now
	seedConvergedByOperator(t, store, "ws/a", t0)
	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture: %v", err)
	}
	wantPrior(t, store, api.PostureConverge, t0)

	if _, err := ctrl.SetConvergencePosture("ws/a", api.PostureHold); err != nil {
		t.Fatalf("SetConvergencePosture(hold): %v", err)
	}
	wantNoPrior(t, store, "ws/a")
}

// converge by the operator clears it too: the team is running again by command.
func TestOperatorConvergeClearsThePriorPosture(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	store := api.NewStore()
	ctrl := NewController(store, nil)
	ctrl.now = newTestClock(t0.Add(24 * time.Hour)).Now
	seedConvergedByOperator(t, store, "ws/a", t0)
	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture: %v", err)
	}
	wantPrior(t, store, api.PostureConverge, t0)
	if _, err := ctrl.SetConvergencePosture("ws/a", api.PostureConverge); err != nil {
		t.Fatalf("SetConvergencePosture(converge): %v", err)
	}
	wantNoPrior(t, store, "ws/a")
}

// A wake is a non-start writer: it clears the carried posture.
func TestWakeClearsThePriorPosture(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	f := newWakeFixture(t, "wk")
	if err := f.store.UpdateTeam("wk/squad", func(live *api.Team) error {
		live.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, Source: api.PostureSourceOperator, SetAt: t0}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.wake()
	wantNoPrior(t, f.store, "wk/squad")
}

// An operator hold, started with a surviving pane, becomes converge from start
// and records the hold as its prior. A later cold start then derives hold from
// a start-written converge, and must keep the operator's hold rather than
// replace it with the start-written converge. This is the path that reaches the
// keep-across-a-second-start branch: the two-start test above derives hold both
// times and skips the team the second time.
func TestSecondStartKeepsTheOperatorHoldItOverwroteFirst(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	store := api.NewStore()
	ctrl := NewController(store, nil)
	ctrl.now = newTestClock(t0.Add(24 * time.Hour)).Now
	createPostureTeam(t, store, "a", api.PostureHold, []api.Role{sleepRole("w", 1)})
	stampPosture(t, store, "ws/a", api.PostureSourceOperator, t0)
	live := &api.Session{
		Name: "a-w-g1-0", Workspace: "ws", Team: "a", Role: "w",
		Generation: 1, State: api.SessionRunning, PaneID: "%1",
	}
	if err := store.CreateSession(live); err != nil {
		t.Fatalf("seed a surviving seat: %v", err)
	}

	// Start 1: a pane survived, so the team derives converge and the operator's
	// hold is what it overwrote.
	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture #1: %v", err)
	}
	if tm, _ := store.GetTeam("ws/a"); tm.Posture() != api.PostureConverge || tm.PostureSource != api.PostureSourceStart {
		t.Fatalf("start #1: posture %q from %q, want converge from start", tm.Posture(), tm.PostureSource)
	}
	wantPrior(t, store, api.PostureHold, t0)

	// The seat is gone (a reboot) and the team starts cold.
	if err := store.DeleteSession(live.Key()); err != nil {
		t.Fatalf("remove the seat: %v", err)
	}
	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture #2: %v", err)
	}
	if tm, _ := store.GetTeam("ws/a"); tm.Posture() != api.PostureHold || tm.PostureSource != api.PostureSourceStart {
		t.Fatalf("start #2: posture %q from %q, want hold from start", tm.Posture(), tm.PostureSource)
	}
	wantPrior(t, store, api.PostureHold, t0)
}
