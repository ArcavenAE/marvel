package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// RB7 of docs/design/resume-on-boot.md (sections 1.4, 2.2 step 3 and 2.4): the
// boot reap charges nothing and freezes nothing for a team the decision
// resumes, because a seat lost to a reboot is not a crash of that seat. A team
// the decision holds keeps today's accounting, and from the first reconcile tick
// on, a crash in a resumed team is charged exactly as today.

// bootReapNow is the clock the RB7 cases run at. They never advance it: a
// resumed team's first spawn must not wait out a backoff.
var bootReapNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// seedLostRoleSeat adds the row a host reboot leaves for one role: running,
// with a pane id no tmux pane matches.
func seedLostRoleSeat(t *testing.T, store *api.Store, role string) {
	t.Helper()
	const team = "crew"
	if err := store.CreateSession(&api.Session{
		Name: team + "-" + role + "-g1-0", Workspace: planTestWS, Team: team, Role: role, Generation: 1,
		State: api.SessionRunning, PaneID: "%999999", CreatedAt: bootReapNow.Add(-24 * time.Hour),
	}); err != nil {
		t.Fatalf("seed lost seat %s: %v", role, err)
	}
}

// bootReapRoles is a role that never restarts and one that does.
func bootReapRoles() []api.Role {
	keeper := sleepRole("keeper", 1)
	keeper.RestartPolicy = api.RestartNever
	return []api.Role{keeper, sleepRole("worker", 1)}
}

// roleHealthOf reads one role's crash-loop state.
func roleHealthOf(c *Controller, role string) RoleHealth {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rh, ok := c.roleHealth[planTestWS+"/crew/"+role]; ok && rh != nil {
		return *rh
	}
	return RoleHealth{}
}

// chargeEvents counts the reap accounting events and failed rows of a team.
func chargeEvents(ring *events.Ring, store *api.Store, team string) (charges, failed int) {
	for _, k := range []events.Kind{events.KindCrashLoopBackoff, events.KindRoleSaturated, events.KindSessionFailed} {
		for _, ev := range ring.Snapshot(events.Filter{Kind: k}, 0) {
			if ev.Team == team {
				charges++
			}
		}
	}
	for _, s := range store.ListSessionsByTeam(planTestWS, team) {
		if s.State == api.SessionFailed {
			failed++
		}
	}
	return charges, failed
}

// TestBootReapChargesNothingForAResumedTeam: a resumed team with a
// restart_policy = never role and an ordinary role comes back with neither
// charged nor frozen, no failed row and no reap accounting event, and both
// spawn on the first reconcile with no backoff to wait out.
func TestBootReapChargesNothingForAResumedTeam(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring
	ctrl.now = newTestClock(bootReapNow).Now
	openStampedStore(t, store, bootReapNow.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, bootReapRoles())
	seedLostRoleSeat(t, store, "keeper")
	seedLostRoleSeat(t, store, "worker")

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if tm, _ := store.GetTeam(planTestWS + "/crew"); tm.PostureSource != api.PostureSourceBoot {
		t.Fatalf("posture source = %q, want boot: the team must resume for this case to mean anything", tm.PostureSource)
	}
	for _, role := range []string{"keeper", "worker"} {
		rh := roleHealthOf(ctrl, role)
		if rh.RestartCount != 0 || !rh.BackoffUntil.IsZero() {
			t.Errorf("role %s health = %+v after the boot reap, want no charge and no backoff", role, rh)
		}
	}
	if charges, failed := chargeEvents(ring, store, "crew"); charges != 0 || failed != 0 {
		t.Errorf("reap accounting events = %d, failed rows = %d, want none of either", charges, failed)
	}

	ctrl.ReconcileOnce()
	if n := api.CountAlive(store.ListSessionsByTeam(planTestWS, "crew")); n != 2 {
		t.Errorf("after one reconcile with no clock advance the team has %d seat(s), want 2", n)
	}
}

// TestBootReapStillChargesATeamTheDecisionHolds is the control: with the
// cluster setting off the team is not resumed, and the boot reap charges and
// freezes exactly as it does today.
func TestBootReapStillChargesATeamTheDecisionHolds(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring
	ctrl.now = newTestClock(bootReapNow).Now
	openStampedStore(t, store, bootReapNow.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, bootReapRoles())
	seedLostRoleSeat(t, store, "keeper")
	seedLostRoleSeat(t, store, "worker")

	if err := ctrl.StartCold(BootConfig{ClusterOn: false, Window: bootResumeConfig.Window}); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if rh := roleHealthOf(ctrl, "keeper"); !rh.BackoffUntil.Equal(saturationFreezeUntil) {
		t.Errorf("keeper health = %+v, want frozen (restart_policy=never)", rh)
	}
	if rh := roleHealthOf(ctrl, "worker"); rh.RestartCount != 1 || !rh.BackoffUntil.After(bootReapNow) {
		t.Errorf("worker health = %+v, want one charge and a backoff", rh)
	}
	if charges, failed := chargeEvents(ring, store, "crew"); charges == 0 || failed != 1 {
		t.Errorf("reap accounting events = %d, failed rows = %d, want some events and the keeper's failed row", charges, failed)
	}
}

// TestBootReapChargesACrashAfterTheResume: the skip is scoped to the boot reap.
// Once the resumed team has spawned, a seat whose pane dies is reaped by
// ReconcileOnce and charged exactly as today.
func TestBootReapChargesACrashAfterTheResume(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ctrl.now = newTestClock(bootReapNow).Now
	openStampedStore(t, store, bootReapNow.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, bootReapRoles())
	seedLostRoleSeat(t, store, "keeper")
	seedLostRoleSeat(t, store, "worker")

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	ctrl.ReconcileOnce()
	byRole := map[string]api.Session{}
	for _, s := range store.ListSessionsByTeam(planTestWS, "crew") {
		if s.State.CountsAsAlive() && s.PaneID != "" && s.PaneID != "%999999" {
			byRole[s.Role] = s
		}
	}
	if len(byRole) != 2 {
		t.Fatalf("the resumed team has %d live seat(s) with a real pane, want 2", len(byRole))
	}
	killPaneAndWait(t, byRole["worker"].PaneID)
	killPaneAndWait(t, byRole["keeper"].PaneID)

	ctrl.ReconcileOnce()
	if rh := roleHealthOf(ctrl, "worker"); rh.RestartCount != 1 || !rh.BackoffUntil.After(bootReapNow) {
		t.Errorf("worker health = %+v after a crash in the resumed team, want one charge and a backoff", rh)
	}
	if rh := roleHealthOf(ctrl, "keeper"); !rh.BackoffUntil.Equal(saturationFreezeUntil) {
		t.Errorf("keeper health = %+v after a crash in the resumed team, want frozen", rh)
	}
}
