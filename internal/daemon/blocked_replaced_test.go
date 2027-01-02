package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A reading belongs to the seat it was taken from, not to its key.
func TestAReadingIsNotAppliedToTheSeatThatReplacedItsOwn(t *testing.T) {
	r := fullRig(t)
	r.seat("a", "claude", "2.1.283", 11*time.Minute, 0).screen = wdParkedScreen
	capture := r.w.capture
	r.w.capture = func(id string) (string, error) {
		raw, err := capture(id)
		if derr := r.store.DeleteSession("ws/a"); derr != nil {
			t.Fatal(derr)
		}
		if cerr := r.store.CreateSession(&api.Session{
			Name: "a", Workspace: "ws", Team: "t", Role: "r",
			Runtime: api.Runtime{Name: "claude", Command: "claude"}, State: api.SessionRunning,
			PaneID: "%a", CreatedAt: r.now,
		}); cerr != nil {
			t.Fatal(cerr)
		}
		return raw, err
	}
	r.w.Once()
	if b := r.get("a").Blocked; b != nil {
		t.Fatalf("blocked = %+v on the new seat, want no record", b)
	}
	if hs := r.get("a").HarnessState; hs != nil {
		t.Fatalf("harness state = %+v on the new seat, want none", hs)
	}
	r.wantEdges(0, 0)
}
