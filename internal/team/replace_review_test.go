package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// A role-shift marker read while a replacement of another role stands waits:
// the shift would be refused, so nothing is said until it can start.
func TestARoleShiftMarkerBesideAStandingReplacementWaitsQuietly(t *testing.T) {
	f := newReplFixture(t, "test-repl-quietwait", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	other := manualHandoffRole(f.dir)
	other.Name = "other"
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, other)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seat := api.Session{
		Name: "squad-other-g1-0", Workspace: f.ws(), Team: "squad", Role: "other",
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour),
	}
	seedSession(t, f.store, seat)
	f.entry(a, 2, api.ShiftTriggerMaxAge, true, f.clock.Now())
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.ShiftRequests = map[string]api.ShiftRequest{seat.Key(): {Session: seat.Key(), Role: "other", Cause: api.HandoffCauseManual, RequestedAt: f.clock.Now()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writeHandoff(t, f.dir, seat.Name, "notes\nEND HANDOFF\n")
	tick := func() api.Team {
		f.evaluate()
		f.ctrl.handoffProbes.wait()
		f.clock.Advance(api.DefaultShiftHandoffWindow)
		return f.team()
	}

	var got api.Team
	for range 6 {
		got = tick()
	}
	if n := f.count(events.KindShiftAutoTriggered); n != 0 {
		t.Errorf("%d auto-triggered events beside a standing replacement, want none", n)
	}
	if n := f.count(events.KindShiftHandoffMissing); n != 0 {
		t.Errorf("%d handoff-missing events for a seat whose marker is there, want none", n)
	}
	if got.Shift.Phase != api.ShiftNone || got.ShiftRequests[seat.Key()].Escalated || len(got.ShiftRequests) != 1 {
		t.Fatalf("beside a standing replacement: phase %q, requests %+v", got.Shift.Phase, got.ShiftRequests)
	}

	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { live.Replacements = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		got = tick()
	}
	if n := f.count(events.KindShiftAutoTriggered); n != 1 {
		t.Errorf("%d auto-triggered events once the replacement cleared, want one", n)
	}
	if got.Shift.Phase == api.ShiftNone {
		t.Fatalf("no shift after the replacement cleared; requests %+v", got.ShiftRequests)
	}
}

// Every marker start counts against the per-tick cap, a manual --session
// replacement included (docs/design/per-seat-replace.md D7).
func TestAManualSessionReplacementCountsAgainstThePerTickCap(t *testing.T) {
	f := newReplFixture(t, "test-repl-capmanual", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.ShiftRequests = map[string]api.ShiftRequest{a.Key(): {Session: a.Key(), Role: testShiftRole, Cause: api.HandoffCauseManual, Replace: true, RequestedAt: f.clock.Now()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writeHandoff(t, f.dir, a.Name, "notes\nEND HANDOFF\n")
	evaluate := func(started int) api.Team {
		f.ctrl.autoShiftsThisTick = started
		team := f.team()
		f.ctrl.evaluateShiftTriggers(&team)
		f.ctrl.handoffProbes.wait()
		f.clock.Advance(time.Second)
		return f.team()
	}

	evaluate(maxAutoShiftsPerTick)
	if got := evaluate(maxAutoShiftsPerTick); len(got.Replacements) != 0 {
		t.Fatalf("a replacement started past the cap: %+v", got.Replacements)
	}
	if got := evaluate(0); len(got.Replacements) != 1 {
		t.Fatalf("Replacements = %+v, want one with the cap free", got.Replacements)
	}
	if f.ctrl.autoShiftsThisTick != 1 {
		t.Errorf("autoShiftsThisTick = %d after a manual replacement started, want 1", f.ctrl.autoShiftsThisTick)
	}
}
