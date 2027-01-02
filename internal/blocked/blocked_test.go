package blocked

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

func seatStore(t *testing.T) (*api.Store, *events.Ring) {
	t.Helper()
	store := api.NewStore()
	if err := store.CreateSession(&api.Session{Name: "a", Workspace: "ws", Team: "t", Role: "r", State: api.SessionRunning}); err != nil {
		t.Fatal(err)
	}
	return store, events.NewRing(64)
}

func count(ring *events.Ring, k events.Kind) int {
	return len(ring.Snapshot(events.Filter{Kind: k}, 0))
}

func record(t *testing.T, store *api.Store) api.Blocked {
	t.Helper()
	s, err := store.GetSession("ws/a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Blocked == nil {
		return api.Blocked{}
	}
	return *s.Blocked
}

func dialog(reason, pattern string, at time.Time) Reading {
	return Reading{Source: api.BlockedFromScreen, Op: Set, Cause: api.BlockedCause{
		Kind: api.BlockedDialog, Source: api.BlockedFromScreen, Reason: reason, Pattern: pattern, Since: at,
	}}
}

func refusal(at time.Time) Reading {
	return Reading{Source: api.BlockedFromSessionRecord, Op: Set, Cause: api.BlockedCause{
		Kind: api.BlockedRefusal, Source: api.BlockedFromSessionRecord, Reason: "none", Since: at,
	}}
}

func TestTwoCausesClearedInEitherOrderUnblockOnce(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, order := range [][]api.BlockedSource{
		{api.BlockedFromScreen, api.BlockedFromSessionRecord},
		{api.BlockedFromSessionRecord, api.BlockedFromScreen},
	} {
		store, ring := seatStore(t)
		Apply(store, ring, "ws/a", refusal(at), dialog("trust", "p", at))
		rec := record(t, store)
		shown, ok := rec.Shown()
		if len(rec.Causes) != 2 || !ok || shown.Kind != api.BlockedDialog {
			t.Fatalf("causes = %+v, shown = %+v, want two causes with the dialog shown", rec.Causes, shown)
		}
		if n := count(ring, events.KindSessionBlocked); n != 1 {
			t.Fatalf("session.blocked = %d, want 1 for a pass that found two causes", n)
		}
		Apply(store, ring, "ws/a", Reading{Source: order[0], Op: Clear})
		if n := count(ring, events.KindSessionUnblocked); n != 0 || len(record(t, store).Causes) != 1 {
			t.Fatalf("after clearing %s: unblocked = %d, causes = %+v, want still blocked", order[0], n, record(t, store).Causes)
		}
		Apply(store, ring, "ws/a", Reading{Source: order[1], Op: Clear})
		if n := count(ring, events.KindSessionUnblocked); n != 1 || len(record(t, store).Causes) != 0 {
			t.Fatalf("after both: unblocked = %d, causes = %+v, want one unblocked", n, record(t, store).Causes)
		}
	}
}

func TestSinceStandsForTheSameObservationAndMovesWithAnotherPattern(t *testing.T) {
	first := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	later := first.Add(time.Hour)
	store, ring := seatStore(t)
	Apply(store, ring, "ws/a", dialog("trust", "p", first))
	Apply(store, ring, "ws/a", dialog("trust", "p", later))
	if c := record(t, store).Causes; len(c) != 1 || !c[0].Since.Equal(first) {
		t.Fatalf("causes = %+v, want one with the first since", c)
	}
	Apply(store, ring, "ws/a", dialog("trust", "q", later))
	if c := record(t, store).Causes; len(c) != 1 || !c[0].Since.Equal(later) {
		t.Fatalf("causes = %+v, want another pattern to take a new since", c)
	}
	Apply(store, ring, "ws/a", dialog("permission", "q", later.Add(time.Hour)))
	if c := record(t, store).Causes; len(c) != 1 || c[0].Reason != "permission" || !c[0].Since.Equal(later.Add(time.Hour)) {
		t.Fatalf("causes = %+v, want another reason to take a new since", c)
	}
	if n := count(ring, events.KindSessionBlocked); n != 1 || count(ring, events.KindSessionUnblocked) != 0 {
		t.Fatalf("session.blocked = %d, want 1 and no event for a replaced cause", n)
	}
}
