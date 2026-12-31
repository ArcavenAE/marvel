package team

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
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
}
