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

func wantPrior(t *testing.T, store *api.Store, key string, posture api.ConvergencePosture, src api.PostureSource, at time.Time) {
	t.Helper()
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
		wantPrior(t, store, "ws/a", api.PostureConverge, api.PostureSourceOperator, t0)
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
	wantPrior(t, store, "ws/a", api.PostureConverge, api.PostureSourceOperator, t0)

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
	wantPrior(t, store, "ws/a", api.PostureConverge, api.PostureSourceOperator, t0)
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
