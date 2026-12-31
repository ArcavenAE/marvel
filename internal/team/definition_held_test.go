package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
)

// A role with a definition can be started again, so no path holds it for that.

const testDefinition = "role/builder"

func TestARoleWithADefinitionIsNotHeld(t *testing.T) {
	f, _ := heldFixture(t, "def-free", maxAgeRole(t.TempDir()), 2)
	f.update(func(tm *api.Team) {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil
		tm.Roles[0].Definition = testDefinition
	})
	tm := f.held()
	if cannotStartAgain(&tm.Roles[0]) {
		t.Fatal("a role with a definition is still held")
	}
	if err := f.ctrl.InitiateShiftOpts(f.teamKey, testShiftRole, ShiftOpts{}); err != nil {
		t.Errorf("shift = %v, want it accepted", err)
	}
}

// The manager refuses a launch whose role was removed while it was checked, and
// it knows the launch wanted a definition only if the session says so.
func TestASessionTheReconcilerAsksForCarriesItsRolesDefinition(t *testing.T) {
	role := maxAgeRole("")
	role.Shift = nil
	role.Definition = testDefinition
	f := newListFixture(t, "def-carry", role)
	var asked []string
	f.ctrl.seats.spawn = func(s *api.Session) error {
		asked = append(asked, s.Definition)
		return nil
	}
	f.ctrl.ReconcileOnce()
	if len(asked) != 1 || asked[0] != testDefinition {
		t.Errorf("definitions asked for = %q, want one %q", asked, testDefinition)
	}
}

// refusedSuccessor makes every new seat of the fixture be refused.
func refusedSuccessor(f *listFixture) {
	refuse := func(*api.Session) error { return session.ErrPlacementRefused }
	f.ctrl.seats.spawn, f.ctrl.seats.create, f.ctrl.seats.successor = refuse, refuse, refuse
}

func definitionSeats(t *testing.T, ws string, role api.Role, n int) (*listFixture, []api.Session) {
	t.Helper()
	f, seats := heldFixture(t, ws, role, n)
	f.update(func(tm *api.Team) {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil
		tm.Roles[0].Definition = testDefinition
	})
	return f, seats
}

// Shifts and replacements start the new seat first, so a refused one costs no
// live seat.
func TestARefusedSuccessorKeepsTheOldSeatInAShiftAndAReplacement(t *testing.T) {
	for name, begin := range map[string]func(*listFixture, []api.Session) error{
		"shift": func(f *listFixture, _ []api.Session) error {
			return f.ctrl.InitiateShiftOpts(f.teamKey, testShiftRole, ShiftOpts{})
		},
		"replacement": func(f *listFixture, seats []api.Session) error {
			return f.ctrl.ReplaceSession(f.teamKey, seats[0].Key(), ShiftOpts{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, seats := definitionSeats(t, "def-keep-"+name, maxAgeRole(""), 2)
			refusedSuccessor(f)
			if err := begin(f, seats); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 30; i++ {
				f.ticks(1)
				f.clock.Advance(time.Minute)
			}
			for _, s := range seats {
				if _, err := f.store.GetSession(s.Key()); err != nil {
					t.Errorf("the old seat %s is gone: %v", s.Key(), err)
				}
			}
		})
	}
}

// A replacing schedule ends the old run first, so it waits for a successor.
func TestAScheduledRunOfADefinitionRoleStartsAndWaitsToBeReplaced(t *testing.T) {
	role := scheduledRole(1)
	role.Schedule.Concurrency = api.ScheduleConcurrencyReplace
	role.Definition = testDefinition
	f := newListFixture(t, "def-clock", role)
	var asked []string
	f.ctrl.seats.spawn = func(s *api.Session) error {
		asked = append(asked, s.Definition)
		return nil
	}
	step := func() {
		tm := f.held()
		f.ctrl.mu.Lock()
		defer f.ctrl.mu.Unlock()
		f.ctrl.stepScheduleClock(&tm, &tm.Roles[0], f.clock.Now())
	}
	due := func() {
		f.clock.Advance(18*time.Hour + 18*time.Minute)
		step()
		f.ticks(1)
	}
	step()
	due()
	if len(asked) == 0 || asked[0] != testDefinition {
		t.Fatalf("a due run of a definition role was not started: %q", asked)
	}
	run := api.Session{
		Name: "squad-old-run", Workspace: "def-clock", Team: "squad", Role: role.Name,
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now(), Firing: "old",
	}
	seedSession(t, f.store, run)
	f.ctrl.seats.successor = func(*api.Session) error { return session.ErrPlacementRefused }
	f.clock.Advance(24 * time.Hour)
	step()
	if _, err := f.store.GetSession(run.Key()); err != nil {
		t.Errorf("the run was ended with no successor possible: %v", err)
	}
	f.ctrl.seats.successor = func(*api.Session) error { return nil }
	step()
	if _, err := f.store.GetSession(run.Key()); err == nil {
		t.Error("with a successor possible the replacing schedule ended nothing")
	}
}

// The successor question belongs to a due firing that would replace the run,
// and to nothing else the clock does.
func TestTheScheduleClockStillRunsWhileASuccessorIsRefused(t *testing.T) {
	role := scheduledRole(1)
	role.Schedule.Concurrency = api.ScheduleConcurrencyReplace
	role.Definition = testDefinition
	f := newListFixture(t, "def-tick", role)
	asked := 0
	f.ctrl.seats.successor = func(*api.Session) error { asked++; return session.ErrPlacementRefused }
	step := func() api.ScheduleStatus {
		tm := f.held()
		f.ctrl.mu.Lock()
		defer f.ctrl.mu.Unlock()
		f.ctrl.stepScheduleClock(&tm, &tm.Roles[0], f.clock.Now())
		st, _ := f.store.GetScheduleStatus("def-tick/squad/" + role.Name)
		return st
	}
	step()
	run := api.Session{
		Name: "squad-old-run", Workspace: "def-tick", Team: "squad", Role: role.Name,
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now(), Firing: "old",
	}
	seedSession(t, f.store, run)
	step()
	if asked != 0 {
		t.Errorf("asked %d times with no firing due", asked)
	}
	f.update(func(tm *api.Team) { tm.Roles[0].Schedule.Suspend = true })
	if st := step(); !st.Suspended {
		t.Error("a suspend went unnoticed while a run was live")
	}
	f.update(func(tm *api.Team) { tm.Roles[0].Schedule.Suspend = false })
	due := step().NextDueAt
	f.clock.Advance(due.Sub(f.clock.Now()) + time.Second)
	if st := step(); !st.NextDueAt.Equal(due) || asked == 0 {
		t.Errorf("a due firing with no successor: next due %s (was %s), asked %d, want it held", st.NextDueAt, due, asked)
	}
	f.clock.Advance(2 * time.Hour)
	if st := step(); st.NextDueAt.Equal(due) {
		t.Error("the firing past its starting deadline was not taken")
	}
	missed := false
	for _, e := range f.ring.Snapshot(events.Filter{}, 100) {
		missed = missed || e.Kind == events.KindScheduleMissed
	}
	if !missed {
		t.Error("a firing that waited past its deadline was not reported as missed")
	}
	f.wantSeats([]api.Session{run})
}
