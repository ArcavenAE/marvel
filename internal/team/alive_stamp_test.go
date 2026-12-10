package team

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/tmux"
)

// aliveStampFixture is a controller over a bolt-backed store and a real
// session manager, so a reconcile tick runs its whole pass.
func aliveStampFixture(t *testing.T) (*api.Store, *Controller) {
	t.Helper()
	store := api.NewStore()
	if err := store.OpenBolt(filepath.Join(t.TempDir(), "marvel.bolt")); err != nil {
		t.Fatalf("OpenBolt: %v", err)
	}
	t.Cleanup(func() { _ = store.CloseBolt() })
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	return store, NewController(store, session.NewManager(store, driver))
}

func wantStamp(t *testing.T, store *api.Store, want time.Time, why string) {
	t.Helper()
	got, ok, err := store.AliveStamp()
	if err != nil {
		t.Fatalf("%s: AliveStamp: %v", why, err)
	}
	if !ok {
		t.Errorf("%s: no alive stamp, want %v", why, want)
		return
	}
	if !got.Equal(want) {
		t.Errorf("%s: alive stamp = %v, want %v", why, got, want)
	}
}

// RB3 of docs/design/resume-on-boot.md section 3: a reconcile tick writes the
// daemon's alive stamp.
func TestReconcileTickWritesTheAliveStamp(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	store, ctrl := aliveStampFixture(t)
	ctrl.now = newTestClock(at).Now

	ctrl.ReconcileOnce()
	wantStamp(t, store, at, "after one tick")
}

// Two ticks inside a minute write the stamp once: the second leaves the first's
// time, and a tick past the minute writes again.
func TestTwoTicksInAMinuteWriteTheAliveStampOnce(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	store, ctrl := aliveStampFixture(t)
	clock := newTestClock(t0)
	ctrl.now = clock.Now

	ctrl.ReconcileOnce()
	clock.Advance(30 * time.Second)
	ctrl.ReconcileOnce()
	wantStamp(t, store, t0, "second tick 30s after the first")

	clock.Advance(31 * time.Second)
	ctrl.ReconcileOnce()
	wantStamp(t, store, t0.Add(61*time.Second), "tick 61s after the first")
}

// A stamp left by a previous run is overwritten by the first tick after a
// restart. The throttle starts empty in memory, so it cannot read the old
// stamp as "written a moment ago".
func TestFirstTickAfterARestartOverwritesAnOldAliveStamp(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	store, ctrl := aliveStampFixture(t)
	old := now.Add(-7 * 24 * time.Hour)
	if err := store.PersistAliveStamp(old); err != nil {
		t.Fatalf("seed the old stamp: %v", err)
	}
	ctrl.now = newTestClock(now).Now

	ctrl.ReconcileOnce()
	wantStamp(t, store, now, "first tick after a restart over a 7-day-old stamp")
}
