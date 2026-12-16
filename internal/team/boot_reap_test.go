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
func seedLostRoleSeat(t *testing.T, store *api.Store, team, role string) {
	t.Helper()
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
func roleHealthOf(c *Controller, team, role string) RoleHealth {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rh, ok := c.roleHealth[planTestWS+"/"+team+"/"+role]; ok && rh != nil {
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
	seedLostRoleSeat(t, store, "crew", "keeper")
	seedLostRoleSeat(t, store, "crew", "worker")

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if tm, _ := store.GetTeam(planTestWS + "/crew"); tm.PostureSource != api.PostureSourceBoot {
		t.Fatalf("posture source = %q, want boot: the team must resume for this case to mean anything", tm.PostureSource)
	}
	for _, role := range []string{"keeper", "worker"} {
		rh := roleHealthOf(ctrl, "crew", role)
		if rh.RestartCount != 0 || !rh.BackoffUntil.IsZero() {
			t.Errorf("role %s health = %+v after the boot reap, want no charge and no backoff", role, rh)
		}
	}
	if charges, failed := chargeEvents(ring, store, "crew"); charges != 0 || failed != 0 {
		t.Errorf("reap accounting events = %d, failed rows = %d, want none of either", charges, failed)
	}

	// The reap still takes the dead rows as it does today: each is marked
	// crashed with its pane cleared and stays as the marker the first spawn
	// clears. Only the charge is skipped, so none is failed (a failed row is a
	// freeze) and none still holds the lost pane.
	lost := store.ListSessionsByTeam(planTestWS, "crew")
	if len(lost) != 2 {
		t.Errorf("the resumed team has %d row(s) after the boot reap, want its 2 lost seats as crashed markers", len(lost))
	}
	for _, sess := range lost {
		if sess.State != api.SessionCrashed || sess.PaneID != "" {
			t.Errorf("row %s is %q with pane %q after the boot reap, want crashed with no pane", sess.Name, sess.State, sess.PaneID)
		}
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
	seedLostRoleSeat(t, store, "crew", "keeper")
	seedLostRoleSeat(t, store, "crew", "worker")

	if err := ctrl.StartCold(BootConfig{ClusterOn: false, Window: bootResumeConfig.Window}); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if rh := roleHealthOf(ctrl, "crew", "keeper"); !rh.BackoffUntil.Equal(saturationFreezeUntil) {
		t.Errorf("keeper health = %+v, want frozen (restart_policy=never)", rh)
	}
	if rh := roleHealthOf(ctrl, "crew", "worker"); rh.RestartCount != 1 || !rh.BackoffUntil.After(bootReapNow) {
		t.Errorf("worker health = %+v, want one charge and a backoff", rh)
	}
	if got := len(ring.Snapshot(events.Filter{Kind: events.KindSessionFailed}, 0)); got != 1 {
		t.Errorf("session.failed events = %d, want the keeper's one", got)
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
	seedLostRoleSeat(t, store, "crew", "keeper")
	seedLostRoleSeat(t, store, "crew", "worker")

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
	if rh := roleHealthOf(ctrl, "crew", "worker"); rh.RestartCount != 1 || !rh.BackoffUntil.After(bootReapNow) {
		t.Errorf("worker health = %+v after a crash in the resumed team, want one charge and a backoff", rh)
	}
	if rh := roleHealthOf(ctrl, "crew", "keeper"); !rh.BackoffUntil.Equal(saturationFreezeUntil) {
		t.Errorf("keeper health = %+v after a crash in the resumed team, want frozen", rh)
	}
}

// TestBootReapSkipIsScopedPerTeam: one StartCold with two teams that carry the
// same lost rows, one resumed and one the decision holds (opted out in its
// manifest). The held team is charged and frozen as today while the resumed one
// is not, which a skip kept as one flag for the whole call would get wrong.
func TestBootReapSkipIsScopedPerTeam(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring
	ctrl.now = newTestClock(bootReapNow).Now
	openStampedStore(t, store, bootReapNow.Add(-time.Hour))
	off := false
	createPostureTeam(t, store, "crew", api.PostureConverge, bootReapRoles())
	createPostureTeam(t, store, "held", api.PostureConverge, bootReapRoles())
	if err := store.UpdateTeam(planTestWS+"/held", func(live *api.Team) error { live.ResumeOnBoot = &off; return nil }); err != nil {
		t.Fatalf("opt out: %v", err)
	}
	for _, team := range []string{"crew", "held"} {
		seedLostRoleSeat(t, store, team, "keeper")
		seedLostRoleSeat(t, store, team, "worker")
	}

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if tm, _ := store.GetTeam(planTestWS + "/crew"); tm.PostureSource != api.PostureSourceBoot {
		t.Fatalf("crew posture source = %q, want boot", tm.PostureSource)
	}
	for _, role := range []string{"keeper", "worker"} {
		if rh := roleHealthOf(ctrl, "crew", role); rh.RestartCount != 0 || !rh.BackoffUntil.IsZero() {
			t.Errorf("resumed crew role %s health = %+v, want no charge", role, rh)
		}
	}
	if rh := roleHealthOf(ctrl, "held", "keeper"); !rh.BackoffUntil.Equal(saturationFreezeUntil) {
		t.Errorf("held keeper health = %+v, want frozen", rh)
	}
	if rh := roleHealthOf(ctrl, "held", "worker"); rh.RestartCount != 1 || !rh.BackoffUntil.After(bootReapNow) {
		t.Errorf("held worker health = %+v, want one charge and a backoff", rh)
	}
	if charges, failed := chargeEvents(ring, store, "held"); charges == 0 || failed != 1 {
		t.Errorf("held team: reap accounting events = %d, failed rows = %d, want events and the keeper's failed row", charges, failed)
	}
	if charges, failed := chargeEvents(ring, store, "crew"); charges != 0 || failed != 0 {
		t.Errorf("resumed team: reap accounting events = %d, failed rows = %d, want none", charges, failed)
	}
}

// TestBootReapChargesATeamWithASurvivingPane: a team with one living pane is not
// cold, so it is not boot-eligible and the seat it lost is charged as today.
// A control that passes at red: it guards a green that skips the charge for a
// team the decision does not resume.
func TestBootReapChargesATeamWithASurvivingPane(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ctrl.now = newTestClock(bootReapNow).Now
	openStampedStore(t, store, bootReapNow.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1), sleepRole("other", 1)})
	ctrl.ReconcileOnce() // spawns real seats, so a real pane exists
	if n := api.CountAlive(store.ListSessionsByTeam(planTestWS, "crew")); n != 2 {
		t.Fatalf("setup spawned %d seat(s), want 2", n)
	}
	if err := store.UpdateSession(planTestWS+"/crew-other-g1-0", func(live *api.Session) error {
		live.PaneID = "%999999"
		return nil
	}); err != nil {
		t.Fatalf("lose one pane: %v", err)
	}

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if rh := roleHealthOf(ctrl, "crew", "other"); rh.RestartCount != 1 || !rh.BackoffUntil.After(bootReapNow) {
		t.Errorf("other health = %+v, want the lost seat charged as today", rh)
	}
	if rh := roleHealthOf(ctrl, "crew", "worker"); rh.RestartCount != 0 {
		t.Errorf("worker health = %+v, want its living seat uncharged", rh)
	}
}

// TestBootReapDoesNotChargeAWithheldRoleOfAResumedTeam: a role that opted out of
// resuming, in a team that resumes, is withheld, not crashed. Its lost seat is
// not charged under the per-team skip, so when an operator later converges the
// team the role starts with no backoff or freeze to wait out.
func TestBootReapDoesNotChargeAWithheldRoleOfAResumedTeam(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ctrl.now = newTestClock(bootReapNow).Now
	openStampedStore(t, store, bootReapNow.Add(-time.Hour))
	off := false
	nightly := sleepRole("nightly", 1)
	nightly.RestartPolicy = api.RestartNever
	nightly.ResumeOnBoot = &off
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1), nightly})
	seedLostRoleSeat(t, store, "crew", "worker")
	seedLostRoleSeat(t, store, "crew", "nightly")

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if tm, _ := store.GetTeam(planTestWS + "/crew"); tm.PostureSource != api.PostureSourceBoot {
		t.Fatalf("posture source = %q, want boot: the team must resume for this case to mean anything", tm.PostureSource)
	}
	for _, role := range []string{"worker", "nightly"} {
		if rh := roleHealthOf(ctrl, "crew", role); rh.RestartCount != 0 || !rh.BackoffUntil.IsZero() {
			t.Errorf("role %s health = %+v, want no charge and no freeze", role, rh)
		}
	}
	for _, s := range store.ListSessionsByTeam(planTestWS, "crew") {
		if s.State == api.SessionFailed {
			t.Errorf("row %s is failed, want the withheld role's seat uncharged", s.Name)
		}
	}
}
