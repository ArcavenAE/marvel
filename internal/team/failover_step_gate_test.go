package team

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// Cases beside failover_step_test.go: the seats a role gains or loses while it
// is asked, the other requests and replacements it may hold, and a restart.

func (f *stepFixture) edit(fn func(*api.Team)) {
	f.t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { fn(live); return nil }); err != nil {
		f.t.Fatal(err)
	}
}

func (f *stepFixture) team() api.Team {
	f.t.Helper()
	got, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *stepFixture) remove(seat int) {
	f.t.Helper()
	if err := f.store.DeleteSession(f.seats[seat]); err != nil {
		f.t.Fatal(err)
	}
}

// written asks both seats and sees both handoffs.
func (f *stepFixture) written() {
	f.t.Helper()
	f.ask()
	f.write(0)
	f.write(1)
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Written, f.seats) {
		f.t.Errorf("control: handoffs = %+v, want both written", st)
	}
}

// refusesShift fails when the role shifts, by itself or on the call.
func (f *stepFixture) refusesShift(why string) {
	f.t.Helper()
	if err := f.ctrl.ShiftAskedRole(f.teamKey, f.role); err == nil {
		f.t.Errorf("%s: the shift was accepted, want a refusal", why)
	}
	if got := f.team(); got.Shift.Phase != api.ShiftNone {
		f.t.Errorf("%s: shift phase = %q, want none", why, got.Shift.Phase)
	}
}

func (f *stepFixture) shifts(requests int) {
	f.t.Helper()
	if err := f.ctrl.ShiftAskedRole(f.teamKey, f.role); err != nil {
		f.t.Errorf("shift with every handoff written: %v", err)
	}
	if got := f.team(); got.Shift.Phase == api.ShiftNone || !slices.Equal(got.Shift.Roles, []string{f.role}) || len(got.Shift.HandoffRequests) != requests {
		f.t.Errorf("shift = %+v, want the role alone shifting with %d requests", got.Shift, requests)
	}
}

func TestARoleNeverAskedDoesNotShift(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-unasked")
	f.refusesShift("no seat was asked")
}

// A seat that joined after the ask would be shifted unasked. It stops the shift
// from the moment it exists, and is the only one asked by a second call.
func TestASeatThatJoinsAfterTheAskStopsTheShiftUntilItIsAsked(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-join")
	f.written()
	f.clock.Advance(time.Minute)
	key := f.ws() + "/squad-" + f.role + "-g1-2"
	seedSession(t, f.store, api.Session{
		Name: "squad-" + f.role + "-g1-2", Workspace: f.ws(), Team: "squad", Role: f.role,
		Generation: 1, State: api.SessionPending, CreatedAt: f.clock.Now(),
	})
	f.refusesShift("a pending seat joined")
	if err := f.store.DeleteSession(key); err != nil {
		t.Fatal(err)
	}
	f.seedReplica(2, 0)
	f.refusesShift("a running seat joined")
	f.clock.Advance(time.Minute)
	f.asked = nil
	f.ask()
	if !slices.Equal(f.asked, []string{key}) {
		t.Errorf("second ask reached %v, want the new seat only: %s", f.asked, key)
	}
	f.refusesShift("the new seat is waited for")
	f.write(2)
	f.tick()
	f.shifts(3)
}

// A seat that was asked and is gone is missing, never written: not when it dies
// while waited for, not when it dies after it wrote, and not when a restart
// puts a new session under its name.
func TestAnAskedSeatThatIsGoneIsMissing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ wrote, restarted bool }{
		"died while waited for":      {false, false},
		"died after it wrote":        {true, false},
		"restarted while waited for": {false, true},
		"restarted after it wrote":   {true, true},
	} {
		f := newStepFixture(t, "test-step-gone")
		f.ask()
		f.write(0)
		if tc.wrote {
			f.write(1)
		}
		f.tick()
		f.clock.Advance(time.Second)
		f.remove(1)
		if tc.restarted {
			f.seedReplica(1, 0)
		}
		for _, when := range []string{"at once", "after a tick"} {
			st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role)
			if !slices.Equal(st.Missing, f.seats[1:]) || !slices.Equal(st.Written, f.seats[:1]) {
				t.Errorf("%s, %s: handoffs = %+v, want the first written and the second missing", name, when, st)
			}
			f.refusesShift(name + ", " + when)
			f.tick()
		}
	}
}

// A crashed row is as gone as a deleted one.
func TestAnAskedSeatThatCrashedIsMissing(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-crashed")
	f.ask()
	f.write(0)
	if err := f.store.UpdateSession(f.seats[1], func(s *api.Session) error { s.State = api.SessionFailed; return nil }); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Missing, f.seats[1:]) {
		t.Errorf("handoffs = %+v, want the second missing", st)
	}
	f.refusesShift("one seat crashed")
}

// A request a trigger made before the ask must not act on its own marker. The
// step either refuses to start or takes the seat over.
func TestAPendingTriggerRequestDoesNotActDuringTheStep(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{api.ShiftTriggerMaxAge, api.ShiftTriggerContextPressure} {
		f := newStepFixture(t, "test-step-pending")
		f.edit(func(tm *api.Team) {
			tm.Roles[0].Shift.Any = append(tm.Roles[0].Shift.Any, api.ShiftCondition{On: api.ShiftTriggerContextPressure, HeadroomTokens: 1000})
			tm.ShiftRequests = map[string]api.ShiftRequest{f.seats[0]: {Session: f.seats[0], Role: f.role, Cause: cause, RequestedAt: f.clock.Now()}}
		})
		f.clock.Advance(time.Second)
		if err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role); err != nil {
			if len(f.asked) != 0 {
				t.Errorf("%s: refused with %v, after asking %v", cause, err, f.asked)
			}
			continue
		}
		f.write(0)
		f.write(1)
		f.tick()
		got := f.tick()
		if got.Shift.Phase != api.ShiftNone || len(got.Replacements) != 0 {
			t.Errorf("%s: shift %q, replacements %v, want neither until the shift is called for", cause, got.Shift.Phase, got.Replacements)
		}
		f.shifts(2)
	}
}

// Seats past their max age are asked once, by the step, and a handoff that was
// written stays written however long the caller takes.
func TestAWrittenHandoffStaysWrittenPastTheWindowAndMaxAge(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-keeps")
	f.written()
	f.clock.Advance(testMaxAge + api.DefaultShiftHandoffWindow)
	f.tick()
	got := f.tick()
	if got.Shift.Phase != api.ShiftNone || len(got.Replacements) != 0 || len(f.asked) != 2 {
		t.Errorf("shift %q, replacements %v, asked %v, want nothing new", got.Shift.Phase, got.Replacements, f.asked)
	}
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Written, f.seats) || len(st.Missing) != 0 {
		t.Errorf("handoffs = %+v, want both still written", st)
	}
	f.shifts(2)
}

// A marker that arrives after the window does not turn missing into written.
func TestALateMarkerStaysMissing(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-late")
	f.ask()
	f.write(0)
	f.tick()
	f.clock.Advance(api.DefaultShiftHandoffWindow)
	f.tick()
	f.tick()
	f.write(1)
	f.tick()
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Missing, f.seats[1:]) {
		t.Errorf("handoffs = %+v, want the second still missing", st)
	}
	f.refusesShift("a late marker")
}

func TestAMarkerFromBeforeTheAskIsNotAHandoff(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-stale")
	f.write(0)
	f.write(1)
	old := f.clock.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(f.dir, "squad-"+f.role+"-g1-1.md"), old, old); err != nil {
		t.Fatal(err)
	}
	f.ask()
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Waiting, f.seats[1:]) {
		t.Errorf("handoffs = %+v, want the second waiting: its file is older than the ask", st)
	}
	f.refusesShift("a marker older than the ask")
}

// A replacement that stands blocks the shift, and the written handoffs are kept
// for when it is done.
func TestAStandingReplacementStopsTheShiftAndKeepsTheHandoffs(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-pair")
	f.written()
	f.edit(func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{f.ws() + "/squad-other-g1-0": {
			Predecessor: f.ws() + "/squad-other-g1-0", Successor: f.ws() + "/squad-other-g1-1", Cause: "operator", Role: f.role, StartedAt: f.clock.Now(),
		}}
	})
	f.refusesShift("a replacement stands")
	if got := f.team(); len(got.ShiftRequests) != 2 {
		t.Errorf("requests after the refusal = %+v, want both kept", got.ShiftRequests)
	}
	f.edit(func(tm *api.Team) { tm.Replacements = nil })
	f.shifts(2)
}

// Asked while a pair stands on the role, the step refuses, or asks both seats of
// the pair and does not shift.
func TestAskingWhileAReplacementStandsNeverShiftsThePair(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-pair-ask")
	f.edit(func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{f.seats[0]: {
			Predecessor: f.seats[0], Successor: f.seats[1], Cause: "operator", Role: f.role, StartedAt: f.clock.Now(),
		}}
	})
	if err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role); err != nil {
		if len(f.asked) != 0 {
			t.Errorf("refused with %v, after asking %v", err, f.asked)
		}
	} else if slices.Sort(f.asked); !slices.Equal(f.asked, f.seats) {
		t.Errorf("accepted, and asked %v, want both seats of the pair", f.asked)
	}
	f.write(0)
	f.write(1)
	f.tick()
	f.refusesShift("the role's pair stands")
}

// Only the named role is asked, reported and shifted.
func TestTheStepLeavesOtherRolesAlone(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-roles")
	other := f.ws() + "/squad-helper-g1-0"
	f.edit(func(tm *api.Team) {
		r := maxAgeRole(f.dir)
		r.Name = "helper"
		tm.Roles = append(tm.Roles, r)
	})
	seedSession(t, f.store, api.Session{
		Name: "squad-helper-g1-0", Workspace: f.ws(), Team: "squad", Role: "helper",
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Minute),
	})
	f.written()
	if slices.Contains(f.asked, other) {
		t.Errorf("asked = %v, want no seat of the other role", f.asked)
	}
	if err := f.ctrl.AskRoleHandoffs(f.teamKey, "helper"); err != nil {
		t.Fatalf("ask the other role: %v", err)
	}
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Written, f.seats) || len(st.Waiting) != 0 {
		t.Errorf("handoffs = %+v, want this role's two seats only", st)
	}
	f.shifts(2)
	if got := f.team(); len(got.ShiftRequests) != 1 || got.ShiftRequests[other].Session != other {
		t.Errorf("requests left = %+v, want the other role's own", got.ShiftRequests)
	}
}

// A daemon that restarts during the step starts nothing by itself. It keeps the
// requests as failover requests, or drops them all and does not shift.
func TestARestartDuringTheStepStartsNothing(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-restart")
	f.ask()
	fresh := NewController(f.store, f.ctrl.sessMgr)
	fresh.now, fresh.Events, fresh.Notify = f.ctrl.now, f.ctrl.Events, f.ctrl.Notify
	fresh.Publisher, fresh.seats = f.ctrl.Publisher, f.ctrl.seats
	f.ctrl = fresh
	f.write(0)
	f.write(1)
	f.tick()
	got := f.tick()
	if got.Shift.Phase != api.ShiftNone || len(got.Replacements) != 0 || len(f.asked) != 2 {
		t.Errorf("shift %q, replacements %v, asked %v, want nothing started", got.Shift.Phase, got.Replacements, f.asked)
	}
	for _, r := range got.ShiftRequests {
		if r.Cause != "failover" {
			t.Errorf("request cause after a restart = %q, want failover", r.Cause)
		}
	}
	switch len(got.ShiftRequests) {
	case 0:
		f.refusesShift("the restart dropped the requests")
	case 2:
		f.shifts(2)
	default:
		t.Errorf("requests after a restart = %+v, want both or none", got.ShiftRequests)
	}
}

func TestARoleWithNothingToAskIsRefused(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*stepFixture){
		"no live seat":     func(f *stepFixture) { f.remove(0); f.remove(1) },
		"role not in team": func(f *stepFixture) { f.role = "gone" },
		"draining":         func(f *stepFixture) { f.edit(func(tm *api.Team) { tm.Shift.Phase = api.ShiftDraining }) },
		"pruning":          func(f *stepFixture) { f.edit(func(tm *api.Team) { tm.Pruning = &api.TeamPruning{} }) },
	} {
		f := newStepFixture(t, "test-step-nothing")
		edit(f)
		if err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role); err == nil || len(f.asked) != 0 {
			t.Errorf("%s: err = %v, asked %v; want a refusal and no seat asked", name, err, f.asked)
		}
	}
}
