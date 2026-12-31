package team

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// heldMaxAgeSeat is a seat past its max age whose role came to be held.
func heldMaxAgeSeat(t *testing.T, ws string) (*listFixture, api.Session) {
	t.Helper()
	f := newListFixture(t, ws, maxAgeRole(t.TempDir()))
	sess := f.seed(2*testMaxAge, time.Hour, 1000, 200000)
	if err := f.store.UpdateTeam(f.teamKey, func(tm *api.Team) error {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f, sess
}

func TestATriggerAsksNoHandoffOfAHeldRole(t *testing.T) {
	f, _ := heldMaxAgeSeat(t, "held-ask")
	got := f.evaluate()
	if len(f.notices) != 0 || len(got.ShiftRequests) != 0 {
		t.Errorf("notices = %v, requests = %v, want a held role asked for nothing", f.notices, got.ShiftRequests)
	}
}

func TestNoAutomaticReplacementStartsForAHeldRole(t *testing.T) {
	f, sess := heldMaxAgeSeat(t, "held-replace")
	tm, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		t.Fatal(err)
	}
	f.ctrl.mu.Lock()
	defer f.ctrl.mu.Unlock()
	err = f.ctrl.startReplacement(&tm, &tm.Roles[0], sess, api.ShiftTriggerMaxAge, "old", &api.ShiftRequest{RequestedAt: f.clock.Now().Add(-time.Minute)})
	if err == nil || !strings.Contains(err.Error(), "Library") {
		t.Errorf("start = %v, want a refusal naming Library", err)
	}
}
