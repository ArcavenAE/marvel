package team

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// marvel checks a role's definition and does not yet apply it, so a running
// seat of such a role cannot be started again. Every path that would end one,
// or ask it to hand off, refuses the role as it does a held one.

const testDefinition = "role/builder"

func definitionFixture(t *testing.T, ws string, role api.Role, seats int) (*listFixture, []api.Session) {
	t.Helper()
	f, out := heldFixture(t, ws, role, seats)
	f.update(func(tm *api.Team) {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil
		tm.Roles[0].Definition = testDefinition
	})
	return f, out
}

func wantDefinitionRefusal(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s of a role with a definition was accepted", what)
	}
	if !strings.Contains(err.Error(), testShiftRole) || !strings.Contains(err.Error(), "definition") || strings.Contains(err.Error(), "does not know") {
		t.Fatalf("%s = %v, want a refusal naming the role and its definition", what, err)
	}
}

func TestHibernateRefusesARoleWithADefinition(t *testing.T) {
	f, seats := definitionFixture(t, "def-hib", maxAgeRole(t.TempDir()), 1)
	_, err := f.ctrl.Hibernate(f.teamKey, HibernateOptions{Actor: "op", Source: "cli"})
	wantDefinitionRefusal(t, "hibernate", err)
	if len(f.notices) != 0 {
		t.Errorf("notices = %v, want no sign-off asked", f.notices)
	}
	f.wantSeats(seats)
}

func TestATriggerAsksARoleWithADefinitionForNoHandoff(t *testing.T) {
	for _, def := range []bool{false, true} {
		f, _ := definitionFixture(t, "def-trigger-"+strconv.FormatBool(def), maxAgeRole(t.TempDir()), 1)
		if !def {
			f.update(func(tm *api.Team) { tm.Roles[0].Definition = "" })
		}
		f.clock.Advance(testMaxAge + time.Hour)
		tm := f.held()
		f.ctrl.mu.Lock()
		f.ctrl.evaluateShiftTriggers(&tm)
		f.ctrl.mu.Unlock()
		switch {
		case !def && len(f.notices) == 0:
			t.Fatal("control: a role without a definition was not asked, so this test proves nothing")
		case def && len(f.notices) != 0:
			t.Errorf("notices = %v, want a role with a definition asked for nothing", f.notices)
		}
	}
}

func TestAShiftInFlightPassesOverARoleWithADefinition(t *testing.T) {
	f, seats := definitionFixture(t, "def-inflight", maxAgeRole(t.TempDir()), 1)
	f.update(func(tm *api.Team) {
		tm.Generation = 2
		tm.Shift = api.ShiftState{Phase: api.ShiftLaunching, OldGeneration: 1, Roles: []string{testShiftRole}, StartedAt: f.clock.Now()}
	})
	f.ticks(2)
	if got := f.held().Shift.Phase; got != api.ShiftNone {
		t.Errorf("shift phase = %q, want the role passed over and the shift done", got)
	}
	f.wantSeats(seats)
}

func TestAManualShiftAndReplacementOfARoleWithADefinitionAreRefused(t *testing.T) {
	f, seats := definitionFixture(t, "def-manual", maxAgeRole(t.TempDir()), 2)
	wantDefinitionRefusal(t, "a shift", f.ctrl.InitiateShiftOpts(f.teamKey, testShiftRole, ShiftOpts{}))
	wantDefinitionRefusal(t, "a replacement", f.ctrl.ReplaceSession(f.teamKey, seats[0].Key(), ShiftOpts{}))
	tm := f.held()
	f.ctrl.mu.Lock()
	err := f.ctrl.checkReplaceable(&tm, &tm.Roles[0], seats[0], api.ShiftTriggerMaxAge)
	f.ctrl.mu.Unlock()
	wantDefinitionRefusal(t, "an automatic replacement", err)
	if len(f.notices) != 0 {
		t.Errorf("notices = %v, want no handoff asked", f.notices)
	}
	// Scaling such a role down still sheds its excess seats.
	f.update(func(tm *api.Team) { tm.Roles[0].Replicas = 0 })
	f.ticks(2)
	if got := f.held().Retiring; len(got) == 0 {
		if rows := f.store.ListSessionsByTeamRole("def-manual", "squad", testShiftRole); len(rows) == len(seats) {
			t.Errorf("scaled to 0: %d seats still running and none retiring", len(rows))
		}
	}
}

// A health failure under on-failure marks the seat failed and restarts it on
// the next pass. A role with a definition gets neither, so it stays checked.
func TestAFailedHealthCheckDoesNotMarkARoleWithADefinitionFailed(t *testing.T) {
	for _, def := range []bool{false, true} {
		role := maxAgeRole("")
		role.Shift = nil
		role.RestartPolicy = api.RestartOnFailure
		role.HealthCheck = &api.HealthCheck{Type: api.HealthCheckHeartbeat, Timeout: time.Second, FailureThreshold: 1}
		f, seats := definitionFixture(t, "def-health-"+strconv.FormatBool(def), role, 1)
		if !def {
			f.update(func(tm *api.Team) { tm.Roles[0].Definition = "" })
		}
		f.ctrl.mu.Lock()
		f.ctrl.evaluateHealth()
		f.ctrl.mu.Unlock()
		got, err := f.store.GetSession(seats[0].Key())
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case !def && got.State != api.SessionFailed:
			t.Fatalf("control: state = %s, want failed, so this test proves nothing", got.State)
		case def && got.State != api.SessionRunning:
			t.Errorf("state = %s, want the live seat still running and checked", got.State)
		}
	}
}

func TestTheScheduleClockReplacesNoRunOfARoleWithADefinition(t *testing.T) {
	role := scheduledRole(1)
	role.Schedule.Concurrency = api.ScheduleConcurrencyReplace
	f, _ := definitionFixture(t, "def-clock", role, 0)
	set := func(def string) { f.update(func(tm *api.Team) { tm.Roles[0].Definition = def }) }
	step := func() {
		tm := f.held()
		f.ctrl.mu.Lock()
		defer f.ctrl.mu.Unlock()
		f.ctrl.stepScheduleClock(&tm, &tm.Roles[0], f.clock.Now())
	}
	// The run started before the role gained its definition.
	set("")
	step()
	run := api.Session{
		Name: "squad-refresh-g1-0", Workspace: "def-clock", Team: "squad", Role: role.Name,
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now(), Firing: "f1",
	}
	seedSession(t, f.store, run)
	set(testDefinition)
	f.clock.Advance(18*time.Hour + 18*time.Minute)
	step()
	f.ticks(1)
	f.wantSeats([]api.Session{run})
}

func TestAStandingReplacementOfARoleWithADefinitionEndsNoSeat(t *testing.T) {
	f, seats := definitionFixture(t, "def-pair", maxAgeRole(""), 2)
	pair := api.Replacement{
		Predecessor: seats[0].Key(), Successor: seats[1].Key(), Role: testShiftRole,
		Cause: api.ShiftTriggerMaxAge, StartedAt: f.clock.Now().Add(-24 * time.Hour),
	}
	f.update(func(tm *api.Team) { tm.Replacements = map[string]api.Replacement{pair.Predecessor: pair} })
	f.ctrl.mu.Lock()
	tm := f.held()
	f.ctrl.advanceReplacement(&tm, &tm.Roles[0], pair)
	f.ctrl.mu.Unlock()
	f.wantSeats(seats)
}

// A wake cannot wait for seats that will be refused.
func TestAWakeDoesNotWaitForARoleWithADefinition(t *testing.T) {
	f, _ := definitionFixture(t, "def-wake", maxAgeRole(t.TempDir()), 0)
	f.update(func(tm *api.Team) {
		tm.Hibernate = &api.HibernateMark{State: api.HibernateWaking, Since: listEpoch, Mode: api.HibernateModeHandoff}
	})
	f.ticks(2)
	tm := f.held()
	f.ctrl.mu.Lock()
	f.ctrl.advanceHibernate(&tm, f.clock.Now())
	f.ctrl.mu.Unlock()
	if got := f.held().Hibernate; got != nil {
		t.Errorf("hibernate mark = %+v, want it cleared", got)
	}
	for _, e := range f.ring.Snapshot(events.Filter{}, 100) {
		if strings.Contains(e.Message, "unknown keys") {
			t.Errorf("the wake reports %q, want no word of unknown keys", e.Message)
		}
	}
}

// A scheduled role with a definition starts no run, so it never reaches the
// library check. One event says why.
func TestAScheduledRoleWithADefinitionIsReportedOnce(t *testing.T) {
	f, _ := definitionFixture(t, "def-sched-event", scheduledRole(1), 0)
	for i := 0; i < 3; i++ {
		f.ctrl.ReconcileOnce()
	}
	var said []string
	for _, e := range f.ring.Snapshot(events.Filter{}, 100) {
		if e.Kind == events.KindRoleHeld {
			said = append(said, e.Message)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], "definition") {
		t.Errorf("%s events = %q over 3 ticks, want one that names the definition", events.KindRoleHeld, said)
	}
}

// A standing pair is counted as one seat, so scaling to zero has to end both
// and drop the record.
func TestScalingARoleWithADefinitionToZeroEndsAStandingPair(t *testing.T) {
	f, seats := definitionFixture(t, "def-pair-zero", maxAgeRole(""), 2)
	pair := api.Replacement{
		Predecessor: seats[0].Key(), Successor: seats[1].Key(), Role: testShiftRole,
		Cause: api.ShiftTriggerMaxAge, StartedAt: f.clock.Now().Add(-time.Minute),
	}
	f.update(func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{pair.Predecessor: pair}
		tm.Roles[0].Replicas = 0
	})
	// Scaling down asks each seat for a handoff, so the ticks run past the window.
	for i := 0; i < 6; i++ {
		f.ctrl.ReconcileOnce()
		f.clock.Advance(time.Minute)
	}
	if rows := f.store.ListSessionsByTeamRole("def-pair-zero", "squad", testShiftRole); len(rows) != 0 {
		t.Errorf("scaled to 0: %d seats left, want none", len(rows))
	}
	if got := f.held().Replacements; len(got) != 0 {
		t.Errorf("replacements = %v, want the record gone", got)
	}
}

// The smaller paths that treat a role with a definition as a held one.
func TestOtherHeldPathsCoverARoleWithADefinition(t *testing.T) {
	f, seats := definitionFixture(t, "def-others", maxAgeRole(""), 2)
	f.update(func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{seats[0].Key(): {
			Predecessor: seats[0].Key(), Successor: seats[1].Key(), Role: testShiftRole,
			Cause: api.ShiftTriggerMaxAge, StartedAt: f.clock.Now(),
		}}
		tm.Hibernate = &api.HibernateMark{State: api.HibernateWaking, Since: listEpoch, Mode: api.HibernateModeHandoff}
	})
	tm := f.held()
	t.Run("a standing pair blocks no other role", func(t *testing.T) {
		if why, blocked := ReplacementRefusal(&tm); blocked {
			t.Errorf("replacement refusal = %q, want none", why)
		}
	})
	t.Run("a prune takes the pair", func(t *testing.T) {
		pruning := f.held()
		pruning.Pruning = &api.TeamPruning{}
		if got, _ := collapseReplacements(&pruning, testShiftRole, seats); len(got) != 2 {
			t.Errorf("rows = %d, want both seats of the pair", len(got))
		}
	})
	t.Run("a hibernate ends none of its seats", func(t *testing.T) {
		workers, supervisors := f.ctrl.coveredRoles(&tm)
		if len(workers)+len(supervisors) != 0 {
			t.Errorf("covered roles = %d, want none", len(workers)+len(supervisors))
		}
	})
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

// Two pairs hold two slots. Scaled to one, one pair has to go, both seats and
// its record.
func TestScalingARoleWithADefinitionDownShedsTheExtraPair(t *testing.T) {
	f, seats := definitionFixture(t, "def-pair-one", maxAgeRole(""), 4)
	pair := func(a, b int) api.Replacement {
		return api.Replacement{
			Predecessor: seats[a].Key(), Successor: seats[b].Key(), Role: testShiftRole,
			Cause: api.ShiftTriggerContextPressure, StartedAt: f.clock.Now().Add(-time.Minute),
		}
	}
	f.update(func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{seats[0].Key(): pair(0, 1), seats[2].Key(): pair(2, 3)}
		tm.Roles[0].Replicas = 1
	})
	for i := 0; i < 6; i++ {
		f.ctrl.ReconcileOnce()
		f.clock.Advance(time.Minute)
	}
	if rows := f.store.ListSessionsByTeamRole("def-pair-one", "squad", testShiftRole); len(rows) != 2 {
		t.Errorf("scaled to 1: %d seats left, want the two of one pair", len(rows))
	}
	if got := f.held().Replacements; len(got) != 1 {
		t.Errorf("replacements = %v, want one record", got)
	}
}
