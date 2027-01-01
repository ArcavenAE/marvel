package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A dropped step leaves the role as it was: nothing shifts, and the triggers
// may ask its seats again.
func TestADropEndsTheStepAndTheTriggersAskAgain(t *testing.T) {
	t.Parallel()
	for name, cond := range map[string]api.ShiftCondition{
		"max-age":  {On: api.ShiftTriggerMaxAge, MaxAge: testMaxAge},
		"pressure": {On: api.ShiftTriggerContextPressure, HeadroomTokens: 1000},
	} {
		f := newStepFixture(t, "test-step-drop")
		f.edit(func(tm *api.Team) { tm.Roles[0].Shift.Any = []api.ShiftCondition{cond} })
		f.ask()
		f.write(0)
		f.tick()
		if err := f.ctrl.DropRoleHandoffs(f.teamKey, f.role); err != nil {
			t.Fatalf("%s: drop: %v", name, err)
		}
		if got := f.team(); len(got.ShiftRequests) != 0 {
			t.Errorf("%s: requests after the drop = %+v, want none", name, got.ShiftRequests)
		}
		f.refusesShift(name + ": dropped")
		f.write(1)
		if got := f.tick(); got.Shift.Phase != api.ShiftNone {
			t.Errorf("%s: a late marker started a shift (%q)", name, got.Shift.Phase)
		}
		f.asked = nil
		f.clock.Advance(testMaxAge + api.DefaultShiftMaxDefer + time.Minute)
		// Max-age asks past its hard threshold whatever the seat is doing;
		// pressure reads a fresh, full context.
		if cond.On == api.ShiftTriggerContextPressure {
			f.store.UpdateSessionContext(f.seats[0], api.SessionContext{ContextAt: f.clock.Now(), ContextTokens: 999_500, ContextLimit: 1_000_000})
		}
		if got := f.tick(); len(got.ShiftRequests) == 0 || len(f.asked) == 0 {
			t.Errorf("%s: requests %+v, asked %v; want the trigger asking again", name, got.ShiftRequests, f.asked)
		}
		for _, r := range f.team().ShiftRequests {
			if r.Cause != cond.On {
				t.Errorf("%s: cause = %q, want the trigger's own", name, r.Cause)
			}
		}
	}
}

// While a role is asked, its triggers ask no other seat of it: a trigger's
// marker would replace that seat, and a standing replacement blocks the role's
// shift.
func TestNoTriggerActsOnTheRoleWhileItIsAsked(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-quiet")
	f.ask()
	f.seedReplica(2, testMaxAge+time.Hour)
	f.asked = nil
	got := f.tick()
	if len(f.asked) != 0 || len(got.ShiftRequests) != 2 {
		t.Errorf("asked %v, requests %+v; want no trigger asking during the step", f.asked, got.ShiftRequests)
	}
}

// A restarted seat is reached by a second ask, and its new handoff counts.
func TestASecondAskReachesARestartedSeat(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-again")
	f.written()
	f.clock.Advance(time.Second)
	f.remove(1)
	f.seedReplica(1, 0)
	f.refusesShift("restarted")
	f.clock.Advance(time.Second)
	f.asked = nil
	f.ask()
	if len(f.asked) != 1 || f.asked[0] != f.seats[1] {
		t.Errorf("second ask reached %v, want the restarted seat only", f.asked)
	}
	f.write(1)
	f.tick()
	f.shifts(2)
}
