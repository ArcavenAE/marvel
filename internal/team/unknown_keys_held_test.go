package team

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// A held role starts no session, so marvel ends none of its sessions by
// itself either. These tests cover each path that would.

const kept = "want every seat of the held role kept"

// heldFixture is a team whose one role is held, with seats seats at
// generation 1.
func heldFixture(t *testing.T, ws string, role api.Role, seats int) (*listFixture, []api.Session) {
	t.Helper()
	f := newListFixture(t, ws, role)
	var out []api.Session
	for i := 0; i < seats; i++ {
		s := api.Session{
			Name: "squad-" + role.Name + "-g1-" + string(rune('0'+i)), Workspace: ws, Team: "squad",
			Role: role.Name, Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour),
		}
		seedSession(t, f.store, s)
		out = append(out, s)
	}
	f.update(func(tm *api.Team) {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
	})
	return f, out
}

func (f *listFixture) update(mutate func(*api.Team)) {
	f.t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(tm *api.Team) error {
		mutate(tm)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *listFixture) held() api.Team {
	f.t.Helper()
	tm, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		f.t.Fatal(err)
	}
	return tm
}

// ticks runs the shift pass, or the role pass when no shift stands, n times.
func (f *listFixture) ticks(n int) {
	f.t.Helper()
	for i := 0; i < n; i++ {
		tm := f.held()
		f.ctrl.mu.Lock()
		if tm.Shift.Phase != api.ShiftNone {
			f.ctrl.reconcileShift(&tm)
		} else {
			f.ctrl.reconcileRole(&tm, &tm.Roles[0])
		}
		f.ctrl.mu.Unlock()
	}
}

func (f *listFixture) wantSeats(seats []api.Session) {
	f.t.Helper()
	for _, s := range seats {
		if _, err := f.store.GetSession(s.Key()); err != nil {
			f.t.Errorf("seat %s is gone (%v), %s", s.Key(), err, kept)
		}
	}
	// Nor does the held role gain one.
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	if got := f.store.ListSessionsByTeam(ws, "squad"); len(got) != len(seats) {
		f.t.Errorf("sessions = %d, want the %d seeded and no new one", len(got), len(seats))
	}
	// An excess seat leaves by a retirement, which ends it later.
	if r := f.held().Retiring; len(r) != 0 {
		f.t.Errorf("retiring = %v, %s", r, kept)
	}
}

func TestAShiftInProgressSkipsAHeldRoleAndKeepsItsSeats(t *testing.T) {
	for _, tc := range []struct {
		name    string
		phase   api.ShiftPhase
		started time.Duration
	}{
		{"draining", api.ShiftDraining, time.Second},
		{"launching past the shift timeout", api.ShiftLaunching, 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, seats := heldFixture(t, "held-shift", maxAgeRole(""), 2)
			f.update(func(tm *api.Team) {
				tm.Generation = 2
				tm.Shift = api.ShiftState{Phase: tc.phase, Roles: []string{testShiftRole}, OldGeneration: 1, StartedAt: f.clock.Now().Add(-tc.started)}
			})
			// The shift finishes, and more ticks run after it.
			f.ticks(6)
			if got := f.held().Shift.Phase; got != api.ShiftNone {
				t.Errorf("shift phase = %q, want the shift finished", got)
			}
			f.wantSeats(seats)
			if f.count(events.KindShiftTimedOut) != 0 {
				t.Error("the shift timed out, want the held role skipped")
			}
		})
	}
}

func TestAHeldRoleKeepsItsExcessSeats(t *testing.T) {
	f, seats := heldFixture(t, "held-excess", maxAgeRole(""), 2)
	f.ticks(4)
	f.wantSeats(seats)

	// A prune that was asked for still goes on.
	tm := f.held()
	tm.Pruning = &api.TeamPruning{Source: "test", At: listEpoch}
	if plan := f.ctrl.planRole(&tm, &tm.Roles[0], 1); len(plan.Delete) != 2 {
		t.Errorf("plan while pruning = %+v, want both seats shed", plan)
	}

	// The way out: the hold ends and the role returns to its count.
	f.update(func(tm *api.Team) { tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil })
	f.ticks(2)
	if got := f.held().Retiring; len(got) != 1 {
		t.Errorf("retiring after the hold ended = %v, want the one excess seat", got)
	}
}

func TestAStandingReplacementOfAHeldRoleIsKeptAndEndsNoSeat(t *testing.T) {
	f, seats := heldFixture(t, "held-pair", maxAgeRole(""), 2)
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
	if got := f.held().Replacements; len(got) != 1 {
		t.Errorf("replacements = %v, want the held role's entry kept", got)
	}
}

func TestTheScheduleClockReplacesNoRunOfAHeldRole(t *testing.T) {
	for _, held := range []bool{false, true} {
		role := scheduledRole(1)
		role.Schedule.Concurrency = api.ScheduleConcurrencyReplace
		ws := "held-clock-" + strconv.FormatBool(held)
		f, _ := heldFixture(t, ws, role, 0)
		hold := func(on bool) {
			f.update(func(tm *api.Team) {
				tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil
				if on {
					tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
				}
			})
		}
		step := func() {
			tm := f.held()
			f.ctrl.mu.Lock()
			defer f.ctrl.mu.Unlock()
			f.ctrl.stepScheduleClock(&tm, &tm.Roles[0], f.clock.Now())
		}
		// The run started before the role came to be held.
		hold(false)
		step()
		run := api.Session{
			Name: "squad-refresh-g1-0", Workspace: ws, Team: "squad", Role: role.Name,
			Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now(), Firing: "f1",
		}
		seedSession(t, f.store, run)
		hold(held)
		// Just past the next 06:17 firing.
		f.clock.Advance(18*time.Hour + 18*time.Minute)
		step()
		if held {
			f.ticks(1)
			f.wantSeats([]api.Session{run})
		} else if _, err := f.store.GetSession(run.Key()); err == nil {
			t.Fatal("control: an unheld role's run was not replaced, so this test proves nothing")
		}
	}
}

func TestHibernateRefusesAHeldRoleByName(t *testing.T) {
	f, _ := heldFixture(t, "held-hib", maxAgeRole(t.TempDir()), 1)
	_, err := f.ctrl.Hibernate(f.teamKey, HibernateOptions{Actor: "op", Source: "cli"})
	if err == nil || !strings.Contains(err.Error(), testShiftRole) || !strings.Contains(err.Error(), "Library") {
		t.Errorf("Hibernate = %v, want a refusal naming the held role and Library", err)
	}
}

func TestAStoredHibernateSkipsAHeldRole(t *testing.T) {
	f, seats := heldFixture(t, "held-stored", maxAgeRole(t.TempDir()), 1)
	f.update(func(tm *api.Team) {
		tm.Hibernate = &api.HibernateMark{State: api.HibernateHibernated, Since: listEpoch, Mode: api.HibernateModeHandoff}
	})
	tm := f.held()
	f.ctrl.mu.Lock()
	f.ctrl.advanceHibernate(&tm, f.clock.Now())
	f.ctrl.mu.Unlock()
	if len(f.notices) != 0 {
		t.Errorf("notices = %v, want a held role asked for no sign-off", f.notices)
	}
	f.wantSeats(seats)
}

func TestAManualShiftOfAHeldRoleAsksForNoHandoff(t *testing.T) {
	f, _ := heldFixture(t, "held-manual", maxAgeRole(t.TempDir()), 1)
	err := f.ctrl.InitiateShiftOpts(f.teamKey, testShiftRole, ShiftOpts{})
	if err == nil || !strings.Contains(err.Error(), "Library") || len(f.notices) != 0 {
		t.Errorf("shift = %v, notices = %v, want a refusal naming Library and no ask", err, f.notices)
	}
	if got := f.held().Shift.Phase; got != api.ShiftNone {
		t.Errorf("shift phase = %q, want none", got)
	}
}

func TestAHeldRoleIsReportedOnce(t *testing.T) {
	f, _ := heldFixture(t, "held-event", maxAgeRole(""), 0)
	for i := 0; i < 3; i++ {
		f.ctrl.ReconcileOnce()
	}
	if got := f.count(events.KindRoleHeld); got != 1 {
		t.Errorf("%s events = %d over 3 ticks, want 1", events.KindRoleHeld, got)
	}
}

// The guard tests pass without the product change and must stay green: what
// was already asked for still happens to a held role.

func TestGuardAHeldRoleFinishesAPendingRetirement(t *testing.T) {
	f, seats := heldFixture(t, "held-retire", maxAgeRole(""), 1)
	f.update(func(tm *api.Team) {
		tm.Retiring = map[string]api.RetireRequest{seats[0].Key(): {Session: seats[0].Key(), Role: testShiftRole, RequestedAt: f.clock.Now()}}
	})
	for i := 0; i < 3; i++ {
		f.clock.Advance(api.DefaultShiftHandoffWindow)
		tm := f.held()
		f.ctrl.mu.Lock()
		f.ctrl.advanceRetirements(&tm, f.clock.Now())
		f.ctrl.mu.Unlock()
		f.ctrl.handoffProbes.wait()
	}
	if _, err := f.store.GetSession(seats[0].Key()); err == nil {
		t.Error("the retiring seat is still there, want the pending retirement to finish")
	}
}

func TestGuardAHeldScheduledRunEndsAtItsDeadline(t *testing.T) {
	role := scheduledRole(1)
	d, _ := heldFixture(t, "held-deadline", role, 0)
	d.update(func(tm *api.Team) { tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil })
	run := api.Session{
		Name: "squad-refresh-g1-0", Workspace: "held-deadline", Team: "squad", Role: role.Name,
		Generation: 1, State: api.SessionRunning, CreatedAt: d.clock.Now(), Firing: "f1",
	}
	seedSession(t, d.store, run)
	d.update(func(tm *api.Team) { tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"} })
	d.clock.Advance(2 * role.Schedule.ActiveDeadline)
	tm := d.held()
	d.ctrl.mu.Lock()
	d.ctrl.killPastDeadline(&tm, &tm.Roles[0], d.clock.Now())
	d.ctrl.mu.Unlock()
	if got, err := d.store.GetSession(run.Key()); err == nil && got.State.CountsAsAlive() {
		t.Error("the run is past its deadline and still alive, want it ended")
	}
}

func TestGuardAStoredPruneStillEndsTheSeatsOfAHeldRole(t *testing.T) {
	f, seats := heldFixture(t, "held-prune", maxAgeRole(""), 1)
	f.update(func(tm *api.Team) { tm.Pruning = &api.TeamPruning{Source: "test", At: listEpoch} })
	for i := 0; i < 3; i++ {
		f.clock.Advance(api.DefaultShiftHandoffWindow)
		tm := f.held()
		f.ctrl.mu.Lock()
		f.ctrl.reconcileRole(&tm, &tm.Roles[0])
		f.ctrl.advanceRetirements(&tm, f.clock.Now())
		f.ctrl.mu.Unlock()
		f.ctrl.handoffProbes.wait()
	}
	if _, err := f.store.GetSession(seats[0].Key()); err == nil {
		t.Error("the seat is still there, want the prune to end it")
	}
}

// standingPair is a held role with a replacement standing over its two seats.
func standingPair(t *testing.T, ws string) (*listFixture, []api.Session) {
	t.Helper()
	f, seats := heldFixture(t, ws, maxAgeRole(""), 2)
	f.update(func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{seats[0].Key(): {
			Predecessor: seats[0].Key(), Successor: seats[1].Key(), Role: testShiftRole,
			Cause: api.ShiftTriggerMaxAge, StartedAt: f.clock.Now(),
		}}
	})
	return f, seats
}

func (f *listFixture) movePairs() {
	f.t.Helper()
	tm := f.held()
	f.ctrl.mu.Lock()
	defer f.ctrl.mu.Unlock()
	f.ctrl.advanceReplacements(&tm)
}

func TestAPruneEndsAStandingPairOfAHeldRole(t *testing.T) {
	f, seats := standingPair(t, "held-pair-prune")
	f.update(func(tm *api.Team) { tm.Pruning = &api.TeamPruning{Source: "test", At: listEpoch} })
	for i := 0; i < 3; i++ {
		f.clock.Advance(api.DefaultShiftHandoffWindow)
		f.movePairs()
		tm := f.held()
		f.ctrl.mu.Lock()
		f.ctrl.reconcileRole(&tm, &tm.Roles[0])
		f.ctrl.advanceRetirements(&tm, f.clock.Now())
		f.ctrl.mu.Unlock()
		f.ctrl.handoffProbes.wait()
	}
	for _, s := range seats {
		if _, err := f.store.GetSession(s.Key()); err == nil {
			t.Errorf("seat %s is still there, want the prune to end it", s.Key())
		}
	}
	f.movePairs()
	if got := f.held().Replacements; len(got) != 0 {
		t.Errorf("replacements after the prune = %v, want none", got)
	}
}

func TestAHealthyRoleStillShiftsBesideAHeldPair(t *testing.T) {
	f, _ := standingPair(t, "held-pair-other")
	other := maxAgeRole("")
	other.Name = "healthy"
	f.update(func(tm *api.Team) { tm.Roles = append(tm.Roles, other) })
	f.movePairs()
	tm := f.held()
	if why, ok := ReplacementRefusal(&tm); ok {
		t.Errorf("scale and shift are refused: %s", why)
	}
	if err := f.ctrl.InitiateShift(f.teamKey, "healthy"); err != nil {
		t.Errorf("shift of the healthy role = %v, want it to start", err)
	}
}

func TestAWakeDoesNotWaitOnAHeldRole(t *testing.T) {
	f, _ := heldFixture(t, "held-wake", maxAgeRole(""), 0)
	other := maxAgeRole("")
	other.Name = "healthy"
	f.update(func(tm *api.Team) {
		tm.Roles = append(tm.Roles, other)
		tm.Hibernate = &api.HibernateMark{State: api.HibernateWaking, Since: listEpoch, Mode: api.HibernateModeHandoff}
	})
	advance := func() {
		tm := f.held()
		f.ctrl.mu.Lock()
		defer f.ctrl.mu.Unlock()
		f.ctrl.advanceWake(&tm)
	}
	advance()
	if f.held().Hibernate == nil {
		t.Fatal("the wake finished with a healthy role not up, want it still waking")
	}
	seedSession(t, f.store, api.Session{
		Name: "squad-healthy-g1-0", Workspace: "held-wake", Team: "squad", Role: "healthy",
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now(),
	})
	advance()
	if m := f.held().Hibernate; m != nil {
		t.Errorf("hibernate mark = %+v, want the wake finished", m)
		return
	}
	if msg := f.only(events.KindTeamWoken).Message; !strings.Contains(msg, testShiftRole) {
		t.Errorf("woken message = %q, want the held role named", msg)
	}
}

// holdThenEnd ticks a held role with a standing pair, then ends the hold. The
// successor starts in state.
func holdThenEnd(t *testing.T, ws string, state api.SessionState) (*listFixture, api.Session, api.Session) {
	t.Helper()
	f, seats := heldFixture(t, ws, maxAgeRole(""), 1)
	succ := api.Session{
		Name: "squad-" + testShiftRole + "-g1-1", Workspace: ws, Team: "squad",
		Role: testShiftRole, Generation: 1, State: state, CreatedAt: f.clock.Now(),
	}
	f.update(func(tm *api.Team) { tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil })
	seedSession(t, f.store, succ)
	f.update(func(tm *api.Team) {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
		tm.Replacements = map[string]api.Replacement{seats[0].Key(): {
			Predecessor: seats[0].Key(), Successor: succ.Key(), Role: testShiftRole,
			Cause: api.ShiftTriggerMaxAge, StartedAt: f.clock.Now(),
		}}
	})
	f.movePairs()
	f.ticks(1)
	if got := f.held().Replacements; len(got) != 1 {
		t.Errorf("replacements while held = %v, want the entry kept", got)
	}
	f.update(func(tm *api.Team) { tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil })
	f.movePairs()
	f.ticks(1)
	return f, seats[0], succ
}

func TestAHoldEndingOnAnUnreadySuccessorKeepsTheOldSeat(t *testing.T) {
	f, old, succ := holdThenEnd(t, "held-unready", api.SessionPending)
	if _, ok := f.held().Retiring[old.Key()]; ok {
		t.Error("the old seat is retiring, want it kept while its successor is not ready")
	}
	f.clock.Advance(24 * time.Hour)
	f.movePairs()
	if _, err := f.store.GetSession(succ.Key()); err == nil {
		t.Error("the unready successor is still there past the shift timeout")
	}
	if _, err := f.store.GetSession(old.Key()); err != nil {
		t.Errorf("the old seat is gone: %v", err)
	}
}

func TestAHoldEndingOnAReadySuccessorEndsTheOldSeat(t *testing.T) {
	f, old, succ := holdThenEnd(t, "held-ready", api.SessionRunning)
	f.movePairs()
	if _, err := f.store.GetSession(old.Key()); err == nil {
		t.Error("the old seat is still there, want the replacement to finish")
	}
	if _, err := f.store.GetSession(succ.Key()); err != nil {
		t.Errorf("the new seat is gone: %v", err)
	}
}

// The shift timeout does not run against a held role's pair.
func TestAHeldRolesUnreadySuccessorOutlivesTheShiftTimeout(t *testing.T) {
	f, seats := heldFixture(t, "held-overdue", maxAgeRole(""), 1)
	succ := api.Session{
		Name: "squad-" + testShiftRole + "-g1-1", Workspace: "held-overdue", Team: "squad",
		Role: testShiftRole, Generation: 1, State: api.SessionPending, CreatedAt: f.clock.Now(),
	}
	f.update(func(tm *api.Team) { tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil })
	seedSession(t, f.store, succ)
	f.update(func(tm *api.Team) {
		tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "unknown key", []string{"Library"}
		tm.Replacements = map[string]api.Replacement{seats[0].Key(): {
			Predecessor: seats[0].Key(), Successor: succ.Key(), Role: testShiftRole,
			Cause: api.ShiftTriggerMaxAge, StartedAt: f.clock.Now(),
		}}
	})
	f.clock.Advance(24 * time.Hour)
	f.movePairs()
	f.ticks(1)
	f.wantSeats([]api.Session{seats[0], succ})
	if got := f.held().Replacements; len(got) != 1 {
		t.Errorf("replacements = %v, want the entry kept", got)
	}
}
