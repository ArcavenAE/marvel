package blocked

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// A seat deleted while its block is being announced must not be left announced
// as blocked: the last word on it is unblocked.
func TestADeleteDuringTheAnnouncementEndsUnblocked(t *testing.T) {
	store, ring := seatStore(t)
	s, err := store.GetSession("ws/a")
	if err != nil {
		t.Fatal(err)
	}
	store.OnSessionRemoved(func(gone api.Session) { Removed(ring, gone) })
	done := make(chan error, 1)
	beforeAnnounce = func() {
		go func() { done <- store.DeleteSession(s.Key()) }()
		for {
			if _, err := store.GetSession(s.Key()); err != nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		// Time for the removal to announce, if nothing holds it back.
		time.Sleep(200 * time.Millisecond)
	}
	t.Cleanup(func() { beforeAnnounce = func() {} })
	Apply(store, ring, s.Key(), dialog("trust", "p", time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var kinds []events.Kind
	for _, e := range ring.Snapshot(events.Filter{}, 0) {
		if e.Kind == events.KindSessionBlocked || e.Kind == events.KindSessionUnblocked {
			kinds = append(kinds, e.Kind)
		}
	}
	if n := len(kinds); n == 0 || kinds[n-1] != events.KindSessionUnblocked {
		t.Fatalf("events = %v, want the last one to be session.unblocked", kinds)
	}
}
