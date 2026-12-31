package team

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// markedFailed is a definition seat in a standing replacement of the given
// cause, whose new seat is refused, after the old seat turned unhealthy and was
// marked failed with its pane still running.
func markedFailed(t *testing.T, cause string, set func(*api.Role)) (*restartFixture, api.Session) {
	t.Helper()
	f, seats := startedDefinition(t, 1)
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error { set(&tm.Roles[0]); return nil }); err != nil {
		t.Fatal(err)
	}
	old := seats[0]
	f.ctrl.seats.create = func(*api.Session) error { return errors.New("library refused") }
	tm, err := f.store.GetTeam(restartTeam)
	if err != nil {
		t.Fatal(err)
	}
	f.ctrl.mu.Lock()
	if tm.Roles[0].MaxRestarts > 0 {
		f.ctrl.noteCrashAndBackoff(tm.Workspace, tm.Name, tm.Roles[0].Name, tm.Roles[0].MaxRestarts)
	}
	err = f.ctrl.startReplacement(&tm, &tm.Roles[0], old, cause, replaceReasonOperator, nil)
	f.ctrl.mu.Unlock()
	if err != nil || len(f.pairs()) != 1 {
		t.Fatalf("control: err = %v, pairs = %v", err, f.pairs())
	}
	at := time.Now().UTC().Add(2 * time.Minute)
	f.ctrl.now = func() time.Time { return at }
	f.sicken(old.Key())
	f.passes(6)
	return f, old
}

func (f *restartFixture) paneKept(old api.Session) {
	f.t.Helper()
	st, err := f.driver.PaneStatus(old.PaneID)
	if !f.has(old.Key()) || err != nil || !st.Exists {
		f.t.Fatalf("the old seat %s was ended: seats = %v, pane = %+v, %v", old.Key(), keysOf(f.seats()), st, err)
	}
}

func atLimit(r *api.Role) { r.MaxRestarts = 1 }

func TestASeatMarkedFailedIsNotEndedByItsReplacement(t *testing.T) {
	for name, c := range map[string]struct {
		cause string
		set   func(*api.Role)
	}{
		"operator at the limit":         {replaceCauseOperator, atLimit},
		"max-age at the limit":          {"max-age", atLimit},
		"context-pressure at the limit": {api.ShiftTriggerContextPressure, atLimit},
		"restart never":                 {replaceCauseOperator, func(r *api.Role) { r.RestartPolicy = api.RestartNever }},
	} {
		t.Run(name, func(t *testing.T) {
			f, old := markedFailed(t, c.cause, c.set)
			f.paneKept(old)
		})
	}
}

func TestAReadyNewSeatStillEndsAFailedOne(t *testing.T) {
	f, old := markedFailed(t, replaceCauseOperator, atLimit)
	f.paneKept(old)
	f.ctrl.seats.create = nil
	if !f.passUntil(func() bool { f.beat(old.Key()); return !f.has(old.Key()) && len(f.pairs()) == 0 }) {
		t.Fatalf("seats = %v, pairs = %v, want %s ended for the ready new seat", keysOf(f.seats()), f.pairs(), old.Key())
	}
}

func TestAtTheDeadlineAFailedSeatKeepsItsPane(t *testing.T) {
	f, old := markedFailed(t, replaceCauseOperator, atLimit)
	f.paneKept(old)
	late := f.ctrl.now().Add(f.ctrl.shiftTimeout() + time.Minute)
	f.ctrl.now = func() time.Time { return late }
	f.passes(4)
	f.paneKept(old)
	if len(f.pairs()) != 0 {
		t.Errorf("pairs = %v, want the replacement given up", f.pairs())
	}
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindShiftReplaceAborted}, 100)
	if len(evs) != 1 || strings.Contains(evs[0].Message, "is gone") {
		t.Errorf("abort events = %+v, want one that does not call the kept seat gone", evs)
	}
}

// The library check of a standing replacement's new seat is not dropped by the
// steady pass, whatever the old seat's health.
func TestAReplacementOfAHealthyDefinitionSeatStartsItsSuccessor(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	old := seats[0]
	tm, err := f.store.GetTeam(restartTeam)
	if err != nil {
		t.Fatal(err)
	}
	f.ctrl.mu.Lock()
	err = f.ctrl.startReplacement(&tm, &tm.Roles[0], old, replaceCauseOperator, replaceReasonOperator, nil)
	f.ctrl.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	f.restarted(old)
}

func TestASuccessorThatCannotBeKilledAtTheLimitKeepsItsPair(t *testing.T) {
	f, seats := startedDefinition(t, 1)
	old := seats[0]
	f.sicken(old.Key())
	f.passes(8)
	next, err := f.store.GetSession(f.pairs()[old.Key()].Successor)
	if err != nil {
		t.Fatalf("control: no new seat: %v", err)
	}
	if err := f.store.UpdateTeam(restartTeam, func(tm *api.Team) error { tm.Roles[0].MaxRestarts = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	f.ctrl.mu.Lock()
	f.ctrl.noteCrashAndBackoff(restartWS, "squad", "builder", 1)
	f.ctrl.mu.Unlock()
	at := time.Now().UTC().Add(2 * time.Minute)
	f.ctrl.now = func() time.Time { return at }
	if err := f.store.UpdateSession(next.Key(), func(s *api.Session) error { s.State = api.SessionFailed; return nil }); err != nil {
		t.Fatal(err)
	}
	f.driver.stuck.Store(next.PaneID)
	f.passes(4)
	f.paneKept(old)
	if got := f.pairs()[old.Key()].Successor; got != next.Key() {
		t.Fatalf("successor of the pair = %q, want %s kept while its kill fails", got, next.Key())
	}
	f.driver.stuck.Store("")
	f.passes(4)
	f.paneKept(old)
	st, err := f.driver.PaneStatus(next.PaneID)
	if err != nil || st.Exists || f.has(next.Key()) || len(f.pairs()) != 0 {
		t.Errorf("new pane = %+v, seats = %v, pairs = %v, want the old seat alone", st, keysOf(f.seats()), f.pairs())
	}
}
