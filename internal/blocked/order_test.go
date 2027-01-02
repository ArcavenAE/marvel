package blocked

import (
	"slices"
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
	applied := make(chan struct{})
	go func() {
		Apply(store, ring, s.Key(), dialog("trust", "p", time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)))
		close(applied)
	}()
	limit := time.After(10 * time.Second)
	select {
	case <-applied:
	case <-limit:
		t.Fatal("Apply did not return: the removal and the announcement block each other")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-limit:
		t.Fatal("the delete did not return")
	}
	// A seat that is gone is announced by nothing.
	beforeAnnounce = func() {}
	Apply(store, ring, s.Key(), dialog("trust", "p", time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)))
	var kinds []events.Kind
	for _, e := range ring.Snapshot(events.Filter{}, 0) {
		if e.Kind == events.KindSessionBlocked || e.Kind == events.KindSessionUnblocked {
			kinds = append(kinds, e.Kind)
		}
	}
	if !slices.Equal(kinds, []events.Kind{events.KindSessionBlocked, events.KindSessionUnblocked}) {
		t.Fatalf("events = %v, want session.blocked and then session.unblocked", kinds)
	}
}
