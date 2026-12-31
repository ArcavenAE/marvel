package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

func (f *restartFixture) pairs() map[string]api.Replacement {
	f.t.Helper()
	tm, err := f.store.GetTeam(restartTeam)
	if err != nil {
		f.t.Fatal(err)
	}
	return tm.Replacements
}

func (f *restartFixture) has(key string) bool {
	_, err := f.store.GetSession(key)
	return err == nil
}

func (f *restartFixture) restartEvents() int {
	return len(f.ring.Snapshot(events.Filter{Kind: events.KindSessionRestarted}, 100))
}

func TestTheOldSeatStaysUntilTheNewOneIsReady(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	old := seats[0].Key()
	f.sicken(old)
	f.passes(8)
	if !f.has(old) || len(f.seats()) != 2 {
		t.Fatalf("seats = %v, want %s kept beside an unready new seat", keysOf(f.seats()), old)
	}
	if p := f.pairs()[old]; p.Cause != "health-restart" {
		t.Errorf("replacement = %+v, want one of cause health-restart", p)
	}
	if f.restarts() != 0 || f.restartEvents() != 0 {
		t.Errorf("restarts = %d, events = %d before the new seat is ready, want none", f.restarts(), f.restartEvents())
	}
}

func TestAPaneThatExitsAtOnceLeavesTheOldSeat(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	old := seats[0].Key()
	f.driver.dies.Store(true)
	f.sicken(old)
	f.passes(10)
	if !f.has(old) {
		t.Fatalf("seats = %v, the old seat %s is gone", keysOf(f.seats()), old)
	}
	if n := f.restartEvents(); n != 0 {
		t.Errorf("session.restarted events = %d, want none", n)
	}
	if n := f.restarts(); n != 1 {
		t.Errorf("restarts = %d, want the one crash of the new seat, not one a tick", n)
	}
}

func TestANewSeatThatNeverBecomesReadyIsGivenUp(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	old := seats[0].Key()
	f.sicken(old)
	f.passes(8)
	first := f.pairs()[old]
	if first.Successor == "" {
		t.Fatalf("control: no replacement standing for %s", old)
	}
	late := time.Now().UTC().Add(f.ctrl.shiftTimeout() + time.Minute)
	f.ctrl.now = func() time.Time { return late }
	f.ctrl.ReconcileOnce()
	if !f.has(old) || f.has(first.Successor) {
		t.Fatalf("seats = %v, want %s kept and %s deleted at the deadline", keysOf(f.seats()), old, first.Successor)
	}
	if f.restarts() != 0 {
		t.Errorf("restarts = %d for a pair given up, want 0", f.restarts())
	}
	if !f.passUntil(func() bool { return f.pairs()[old].Successor != "" }) {
		t.Errorf("the old seat %s was not asked for again", old)
	}
}

func TestAFailedKillOfTheOldSeatIsRetried(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	old := seats[0]
	f.driver.stuck.Store(old.PaneID)
	f.sicken(old.Key())
	f.passUntil(func() bool { f.beat(old.Key()); return false })
	if !f.has(old.Key()) {
		t.Fatalf("control: the old seat %s went though its kill fails", old.Key())
	}
	f.driver.stuck.Store("")
	next := f.restarted(old)
	if next.Key() == old.Key() || f.restarts() != 1 {
		t.Errorf("seats = %v, restarts = %d, want one counted restart", keysOf(f.seats()), f.restarts())
	}
}

func TestTwoUnhealthySeatsAreReplacedOneAfterTheOther(t *testing.T) {
	f, seats := startedDefinition(t, 2)
	a, b := seats[0].Key(), seats[1].Key()
	f.sicken(a)
	f.sicken(b)
	f.passes(8)
	if n := len(f.pairs()); n != 1 || len(f.seats()) != 3 {
		t.Fatalf("pairs = %d, seats = %v, want one replacement standing", n, keysOf(f.seats()))
	}
	later := time.Now().UTC()
	f.ctrl.now = func() time.Time { later = later.Add(10 * time.Second); return later }
	if !f.passUntil(func() bool {
		f.beat(a, b)
		return !f.has(a) && !f.has(b) && len(f.seats()) == 2
	}) {
		t.Fatalf("seats = %v, want both %s and %s replaced", keysOf(f.seats()), a, b)
	}
	if n := f.restarts(); n != 2 {
		t.Errorf("restarts = %d, want 2", n)
	}
}

func TestARoleAtItsRestartLimitStartsNoReplacement(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error { tm.Roles[0].MaxRestarts = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	f.sicken(seats[0].Key())
	next := f.restarted(seats[0])
	later := time.Now().UTC().Add(time.Hour)
	f.ctrl.now = func() time.Time { return later }
	f.sicken(next.Key())
	f.passes(8)
	if len(f.pairs()) != 0 || len(f.seats()) != 1 || !f.has(next.Key()) {
		t.Errorf("seats = %v, pairs = %v, want the seat %s kept and nothing started", keysOf(f.seats()), f.pairs(), next.Key())
	}
}

func TestAHealthRestartDoesNotAskAdmission(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error { tm.Budget.MaxSessions = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	f.sicken(seats[0].Key())
	f.restarted(seats[0])
}
