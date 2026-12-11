package team

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/tmux"
)

// createPostureTeam creates a team (in the shared planTestWS workspace) with an
// explicit convergence posture. The shared createTeamFixture bakes in
// PostureConverge (it represents a team meant to run); the posture tests need to
// set hold explicitly. The workspace matches addAliveSessions so the two
// compose.
func createPostureTeam(t *testing.T, store *api.Store, team string, posture api.ConvergencePosture, roles []api.Role) {
	t.Helper()
	if _, err := store.GetWorkspace(planTestWS); err != nil {
		if werr := store.CreateWorkspace(&api.Workspace{Name: planTestWS, CreatedAt: time.Now().UTC()}); werr != nil {
			t.Fatalf("create workspace: %v", werr)
		}
	}
	if err := store.CreateTeam(&api.Team{
		Name:               team,
		Workspace:          planTestWS,
		Roles:              roles,
		Generation:         1,
		ConvergencePosture: posture,
		CreatedAt:          time.Now().UTC(),
	}); err != nil {
		t.Fatalf("create team: %v", err)
	}
}

// TestPostureWithholds is the gate decision table: posture × live-presence →
// whether a cold spawn is withheld. This is the load-bearing semantic of
// question-convergence-posture — hold withholds ONLY a team with no live
// presence, so a converged team and a held-but-alive team are both maintained.
func TestPostureWithholds(t *testing.T) {
	t.Parallel()
	const ws, team, role = "ws", "crew", "worker"
	tests := []struct {
		name    string
		posture api.ConvergencePosture
		alive   int
		want    bool
	}{
		{"hold + cold => withheld (the cxdf money-spender)", api.PostureHold, 0, true},
		{"hold + one live replica => maintained", api.PostureHold, 1, false},
		{"hold + full strength => maintained", api.PostureHold, 3, false},
		{"converge + cold => spawns (the go-line)", api.PostureConverge, 0, false},
		{"converge + live => maintained", api.PostureConverge, 2, false},
		{"unset posture + cold => withheld (safe default)", "", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := api.NewStore()
			ctrl := NewController(store, nil)
			createPostureTeam(t, store, team, tc.posture, []api.Role{sleepRole(role, 3)})
			addAliveSessions(t, store, team, role, tc.alive)
			tm, err := store.GetTeam(ws + "/" + team)
			if err != nil {
				t.Fatalf("get team: %v", err)
			}
			ctrl.mu.Lock()
			got := ctrl.postureWithholds(&tm)
			ctrl.mu.Unlock()
			if got != tc.want {
				t.Errorf("postureWithholds = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestReconcileRoleWithholdsColdHeldTeam is the direct re-arm guard: a cold team
// holding at the start line must spawn NOTHING. The session manager is nil, so
// any spawn attempt panics rather than passing silently — if a future change
// drops the gate, this test fails loudly. This is the aae-orc-cxdf fix asserted
// at the reconcile boundary.
func TestReconcileRoleWithholdsColdHeldTeam(t *testing.T) {
	t.Parallel()
	store := api.NewStore()
	ctrl := NewController(store, nil)

	const ws, team, role = "ws", "crew", "worker"
	createPostureTeam(t, store, team, api.PostureHold, []api.Role{sleepRole(role, 3)})

	tm, err := store.GetTeam(ws + "/" + team)
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	ctrl.mu.Lock()
	ctrl.reconcileRole(&tm, &tm.Roles[0]) // must not reach the nil session manager
	ctrl.mu.Unlock()

	if n := len(store.ListSessionsByTeamRole(ws, team, role)); n != 0 {
		t.Fatalf("cold held team spawned %d session(s), want 0", n)
	}
}

// TestInitConvergencePostureFromLivePresence proves posture is decided by live
// presence at start and OVERRIDES whatever the store rehydrated — the
// money-safety guarantee for aae-orc-cxdf. A team with live sessions converges;
// a cold team holds; a cold team that PERSISTED converge (a torn-down fleet
// whose bolt kept the posture) is forced back to hold so it cannot cold-spawn.
func TestInitConvergencePostureFromLivePresence(t *testing.T) {
	t.Parallel()
	store := api.NewStore()
	ctrl := NewController(store, nil)

	// alive team: has a running session -> converge
	createPostureTeam(t, store, "alive", api.PostureHold, []api.Role{sleepRole("w", 2)})
	addAliveSessions(t, store, "alive", "w", 2)

	// cold team: no sessions -> hold
	createPostureTeam(t, store, "cold", api.PostureHold, []api.Role{sleepRole("w", 2)})

	// stale team: persisted converge but no live sessions -> forced to hold
	createPostureTeam(t, store, "stale", api.PostureConverge, []api.Role{sleepRole("w", 2)})

	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture: %v", err)
	}

	cases := map[string]api.ConvergencePosture{
		"ws/alive": api.PostureConverge,
		"ws/cold":  api.PostureHold,
		"ws/stale": api.PostureHold, // the money-safety override
	}
	for key, want := range cases {
		tm, err := store.GetTeam(key)
		if err != nil {
			t.Fatalf("get %s: %v", key, err)
		}
		if got := tm.Posture(); got != want {
			t.Errorf("%s posture = %q, want %q", key, got, want)
		}
	}
}

// TestSetConvergencePostureFlipsAndReports proves the control-plane lever
// persists the posture and reports the plan a converge would enact, without
// spawning (SetConvergencePosture does not reconcile). An empty team key targets
// every team.
func TestSetConvergencePostureFlipsAndReports(t *testing.T) {
	t.Parallel()
	store := api.NewStore()
	ctrl := NewController(store, nil)

	createPostureTeam(t, store, "a", api.PostureHold, []api.Role{sleepRole("w", 3)})
	createPostureTeam(t, store, "b", api.PostureHold, []api.Role{sleepRole("w", 1)})

	// Converge one team by key.
	plans, err := ctrl.SetConvergencePosture("ws/a", api.PostureConverge)
	if err != nil {
		t.Fatalf("SetConvergencePosture(ws/a): %v", err)
	}
	if tm, _ := store.GetTeam("ws/a"); tm.Posture() != api.PostureConverge {
		t.Errorf("ws/a posture = %q, want converge", tm.Posture())
	}
	if len(plans) != 1 || plans[0].Action != RoleSpawn || plans[0].Spawn != 3 {
		t.Errorf("plans = %+v, want one RoleSpawn of 3", plans)
	}
	// It did NOT spawn — SetConvergencePosture only sets the lever.
	if n := len(store.ListSessionsByTeamRole("ws", "a", "w")); n != 0 {
		t.Errorf("SetConvergencePosture spawned %d session(s), want 0", n)
	}
	// ws/b untouched.
	if tm, _ := store.GetTeam("ws/b"); tm.Posture() != api.PostureHold {
		t.Errorf("ws/b posture = %q, want hold (untargeted)", tm.Posture())
	}

	// Empty key targets all teams.
	if _, err := ctrl.SetConvergencePosture("", api.PostureConverge); err != nil {
		t.Fatalf("SetConvergencePosture(all): %v", err)
	}
	if tm, _ := store.GetTeam("ws/b"); tm.Posture() != api.PostureConverge {
		t.Errorf("ws/b posture = %q, want converge after all-teams converge", tm.Posture())
	}

	// An unknown posture is rejected.
	if _, err := ctrl.SetConvergencePosture("ws/a", api.ConvergencePosture("bogus")); err == nil {
		t.Error("SetConvergencePosture accepted a bogus posture, want error")
	}
}

// TestReexecAutoResumeAdoptedTeamDoesNotSpawn is the detach+reexec
// non-regression: a team whose panes survived comes back fully adopted (its
// desired replicas are all present), the start path sets it to converge, and the
// reconcile spawns NOTHING because adoption already satisfies desired. This is
// the property the aae-orc-cxdf fix must never break — reexec still auto-resumes.
func TestReexecAutoResumeAdoptedTeamDoesNotSpawn(t *testing.T) {
	t.Parallel()
	store := api.NewStore()
	ctrl := NewController(store, nil) // steady state touches no session manager

	const ws, team, role = "ws", "crew", "worker"
	createPostureTeam(t, store, team, api.PostureHold, []api.Role{sleepRole(role, 3)})
	addAliveSessions(t, store, team, role, 3) // adoption reclaimed all three panes

	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture: %v", err)
	}
	if tm, _ := store.GetTeam(ws + "/" + team); tm.Posture() != api.PostureConverge {
		t.Fatalf("adopted team posture = %q, want converge", tm.Posture())
	}

	tm, _ := store.GetTeam(ws + "/" + team)
	ctrl.mu.Lock()
	ctrl.reconcileRole(&tm, &tm.Roles[0])
	ctrl.mu.Unlock()

	if n := len(store.ListSessionsByTeamRole(ws, team, role)); n != 3 {
		t.Fatalf("adopted team changed session count: got %d, want 3 (steady, no spawn)", n)
	}
}

// TestReconcileRoleHoldMaintainsLiveTeam is the load-bearing exception: a team
// that holds at the start line but still has a live replica is being maintained,
// not cold-started, so hold must NOT suppress topping it back up to strength. A
// team that later loses a replica still restarts it (question-convergence-posture).
func TestReconcileRoleHoldMaintainsLiveTeam(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)

	const ws, team, role = "ws", "crew", "worker"
	createPostureTeam(t, store, team, api.PostureHold, []api.Role{sleepRole(role, 2)})
	addAliveSessions(t, store, team, role, 1) // one replica is alive

	tm, err := store.GetTeam(ws + "/" + team)
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	ctrl.mu.Lock()
	ctrl.reconcileRole(&tm, &tm.Roles[0])
	ctrl.mu.Unlock()

	if n := api.CountAlive(store.ListSessionsByTeamRole(ws, team, role)); n != 2 {
		t.Fatalf("held team with a live replica was not topped up: alive=%d, want 2", n)
	}
}

// TestReconcileConvergeSpawnsColdTeam is the go-line end-to-end: a cold team the
// operator converges spawns toward desired. Together with
// TestReconcileRoleWithholdsColdHeldTeam (hold spawns nothing) this pins both
// sides of the lever.
func TestReconcileConvergeSpawnsColdTeam(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)

	const ws, team, role = "ws", "crew", "worker"
	createPostureTeam(t, store, team, api.PostureHold, []api.Role{sleepRole(role, 3)})

	// Held: nothing spawns.
	ctrl.ReconcileOnce()
	if n := len(store.ListSessionsByTeamRole(ws, team, role)); n != 0 {
		t.Fatalf("held cold team spawned %d session(s), want 0", n)
	}

	// The go-line.
	if _, err := ctrl.SetConvergencePosture(ws+"/"+team, api.PostureConverge); err != nil {
		t.Fatalf("SetConvergencePosture: %v", err)
	}
	ctrl.ReconcileOnce()
	if n := len(store.ListSessionsByTeamRole(ws, team, role)); n != 3 {
		t.Fatalf("converged team spawned %d session(s), want 3", n)
	}
}

// TestRefreshLivenessReapsDeadPaneRecordsBeforePosture is the host-reboot
// money-safety guard: a rehydrated session whose pane did NOT survive still
// reads State=Running, so a naive live-count would call the team alive and give
// it converge. RefreshLiveness reaps it first, so InitConvergencePosture sees
// the cold team it is and holds. Without this ordering a rebooted host would
// cold-spawn the fleet (aae-orc-cxdf) on the next start.
func TestRefreshLivenessReapsDeadPaneRecordsBeforePosture(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)

	const ws, team, role = "ws", "crew", "worker"
	createPostureTeam(t, store, team, api.PostureConverge, []api.Role{sleepRole(role, 1)})
	// A rehydrated Running record whose pane is gone (a host reboot leaves
	// exactly this): non-empty PaneID that no live tmux pane matches.
	if err := store.CreateSession(&api.Session{
		Name:       team + "-" + role + "-g1-0",
		Workspace:  ws,
		Team:       team,
		Role:       role,
		Generation: 1,
		State:      api.SessionRunning,
		PaneID:     "%999999",
	}); err != nil {
		t.Fatalf("seed dead-pane session: %v", err)
	}

	ctrl.RefreshLiveness()
	if got := api.CountAlive(store.ListSessionsByTeam(ws, team)); got != 0 {
		t.Fatalf("dead-pane record still counts as alive after reap: %d", got)
	}
	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture: %v", err)
	}
	if tm, _ := store.GetTeam(ws + "/" + team); tm.Posture() != api.PostureHold {
		t.Fatalf("rebooted team posture = %q, want hold (its pane did not survive)", tm.Posture())
	}
}

// TestPostureSourceStampedByEveryWriter is RB1 of docs/design/resume-on-boot.md:
// each writer of a team's posture records who set it and when, so a team the
// operator held and a team the last cold start held stop reading the same. The
// apply writer lives in the daemon package (TestHandleApplyStampsOperatorPosture).
func TestPostureSourceStampedByEveryWriter(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	check := func(t *testing.T, store *api.Store, key string, want api.PostureSource) {
		t.Helper()
		tm, err := store.GetTeam(key)
		if err != nil {
			t.Fatalf("get team %s: %v", key, err)
		}
		if tm.PostureSource != want {
			t.Errorf("%s PostureSource = %q, want %q", key, tm.PostureSource, want)
		}
		if !tm.PostureSetAt.Equal(at) {
			t.Errorf("%s PostureSetAt = %v, want %v", key, tm.PostureSetAt, at)
		}
	}

	t.Run("converge and hold are the operator", func(t *testing.T) {
		t.Parallel()
		store := api.NewStore()
		ctrl := NewController(store, nil)
		ctrl.now = newTestClock(at).Now
		createPostureTeam(t, store, "a", api.PostureConverge, []api.Role{sleepRole("w", 1)})
		if _, err := ctrl.SetConvergencePosture("ws/a", api.PostureHold); err != nil {
			t.Fatalf("SetConvergencePosture(hold): %v", err)
		}
		check(t, store, "ws/a", api.PostureSourceOperator)
	})

	t.Run("the start derivation is start", func(t *testing.T) {
		t.Parallel()
		store := api.NewStore()
		ctrl := NewController(store, nil)
		ctrl.now = newTestClock(at).Now
		// A team persisted at converge with no live seat: the start derivation
		// overrides it to hold.
		createPostureTeam(t, store, "a", api.PostureConverge, []api.Role{sleepRole("w", 1)})
		if err := ctrl.InitConvergencePosture(); err != nil {
			t.Fatalf("InitConvergencePosture: %v", err)
		}
		if tm, _ := store.GetTeam("ws/a"); tm.Posture() != api.PostureHold {
			t.Fatalf("posture = %q, want hold", tm.Posture())
		}
		check(t, store, "ws/a", api.PostureSourceStart)
	})

	t.Run("wake is the operator", func(t *testing.T) {
		t.Parallel()
		f := newWakeFixture(t, "wk")
		f.clock.t = at
		f.wake()
		check(t, f.store, "wk/squad", api.PostureSourceOperator)
	})
}

// stampPosture seeds a team's posture source and time as an earlier writer left
// them.
func stampPosture(t *testing.T, store *api.Store, key string, src api.PostureSource, at time.Time) {
	t.Helper()
	if err := store.UpdateTeam(key, func(live *api.Team) error {
		live.PostureSource = src
		live.PostureSetAt = at
		return nil
	}); err != nil {
		t.Fatalf("stamp %s: %v", key, err)
	}
}

// W1: the start derivation leaves an operator's hold alone. A team the operator
// held, started cold with no live pane, keeps hold, source operator and the
// operator's time. InitConvergencePosture skips a team whose posture already
// matches, so a stamp placed before that skip would erase the one fact RB1
// exists to keep.
func TestStartLeavesAnOperatorHoldAlone(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	store := api.NewStore()
	ctrl := NewController(store, nil)
	ctrl.now = newTestClock(t0.Add(48 * time.Hour)).Now
	createPostureTeam(t, store, "a", api.PostureHold, []api.Role{sleepRole("w", 1)})
	stampPosture(t, store, "ws/a", api.PostureSourceOperator, t0)

	if err := ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture: %v", err)
	}
	tm, _ := store.GetTeam("ws/a")
	if tm.Posture() != api.PostureHold {
		t.Errorf("posture = %q, want hold", tm.Posture())
	}
	if tm.PostureSource != api.PostureSourceOperator {
		t.Errorf("PostureSource = %q, want operator kept", tm.PostureSource)
	}
	if !tm.PostureSetAt.Equal(t0) {
		t.Errorf("PostureSetAt = %v, want the operator's %v kept", tm.PostureSetAt, t0)
	}
}

// W3: an operator hold restamps a team the last cold start held. Both read hold;
// only the source tells them apart, so the operator's act must replace start.
func TestOperatorHoldRestampsAStartHeldTeam(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	at := t0.Add(24 * time.Hour)
	store := api.NewStore()
	ctrl := NewController(store, nil)
	ctrl.now = newTestClock(at).Now
	createPostureTeam(t, store, "a", api.PostureHold, []api.Role{sleepRole("w", 1)})
	stampPosture(t, store, "ws/a", api.PostureSourceStart, t0)

	if _, err := ctrl.SetConvergencePosture("ws/a", api.PostureHold); err != nil {
		t.Fatalf("SetConvergencePosture(hold): %v", err)
	}
	tm, _ := store.GetTeam("ws/a")
	if tm.PostureSource != api.PostureSourceOperator {
		t.Errorf("PostureSource = %q, want operator", tm.PostureSource)
	}
	if !tm.PostureSetAt.Equal(at) {
		t.Errorf("PostureSetAt = %v, want %v", tm.PostureSetAt, at)
	}
}

// A1: converge stamps the operator for the one team it names and for every team
// when no key is given, and leaves an untargeted team's stamp alone.
func TestOperatorConvergeStampsTheNamedTeamAndAllTeams(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	clock := newTestClock(t0.Add(time.Hour))
	store := api.NewStore()
	ctrl := NewController(store, nil)
	ctrl.now = clock.Now
	createPostureTeam(t, store, "a", api.PostureHold, []api.Role{sleepRole("w", 1)})
	createPostureTeam(t, store, "b", api.PostureHold, []api.Role{sleepRole("w", 1)})
	stampPosture(t, store, "ws/a", api.PostureSourceStart, t0)
	stampPosture(t, store, "ws/b", api.PostureSourceStart, t0)

	if _, err := ctrl.SetConvergencePosture("ws/a", api.PostureConverge); err != nil {
		t.Fatalf("converge ws/a: %v", err)
	}
	a, _ := store.GetTeam("ws/a")
	if a.PostureSource != api.PostureSourceOperator || !a.PostureSetAt.Equal(clock.Now()) {
		t.Errorf("ws/a = %q at %v, want operator at %v", a.PostureSource, a.PostureSetAt, clock.Now())
	}
	b, _ := store.GetTeam("ws/b")
	if b.PostureSource != api.PostureSourceStart || !b.PostureSetAt.Equal(t0) {
		t.Errorf("untargeted ws/b = %q at %v, want start at %v untouched", b.PostureSource, b.PostureSetAt, t0)
	}

	clock.Advance(time.Hour)
	if _, err := ctrl.SetConvergencePosture("", api.PostureConverge); err != nil {
		t.Fatalf("converge all: %v", err)
	}
	for _, key := range []string{"ws/a", "ws/b"} {
		tm, _ := store.GetTeam(key)
		if tm.PostureSource != api.PostureSourceOperator || !tm.PostureSetAt.Equal(clock.Now()) {
			t.Errorf("%s after converge-all = %q at %v, want operator at %v", key, tm.PostureSource, tm.PostureSetAt, clock.Now())
		}
	}
}

// bootResumeConfig is the cluster setting the RB6 tests start under: on, with
// the default 7-day window.
var bootResumeConfig = BootConfig{ClusterOn: true, Window: 7 * 24 * time.Hour}

// seedLostSeat adds the row a host reboot leaves: running, with a pane id no
// tmux pane matches, created a day before the stamp.
func seedLostSeat(t *testing.T, store *api.Store, ws, team string, created time.Time) {
	const role = "worker"
	t.Helper()
	if err := store.CreateSession(&api.Session{
		Name:       team + "-" + role + "-g1-0",
		Workspace:  ws,
		Team:       team,
		Role:       role,
		Generation: 1,
		State:      api.SessionRunning,
		PaneID:     "%999999",
		CreatedAt:  created,
	}); err != nil {
		t.Fatalf("seed lost seat: %v", err)
	}
}

// openStampedStore opens bolt on the store and writes an alive stamp, as the
// daemon's last tick before the reboot would have.
func openStampedStore(t *testing.T, store *api.Store, stamp time.Time) {
	t.Helper()
	if err := store.OpenBolt(filepath.Join(t.TempDir(), "state.bolt")); err != nil {
		t.Fatalf("open bolt: %v", err)
	}
	if err := store.PersistAliveStamp(stamp); err != nil {
		t.Fatalf("persist alive stamp: %v", err)
	}
}

// TestStartColdResumesAConvergedTeamThatLostItsSeats is RB6 of
// docs/design/resume-on-boot.md: a team persisted at converge whose seats a
// reboot took, with a fresh alive stamp and the setting on, comes back at
// converge from boot, with one team.resumed-on-boot event, and spawns nothing
// until the normal reconcile path runs. Teams the decision holds stay held.
func TestStartColdResumesAConvergedTeamThatLostItsSeats(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := newTestClock(now)
	ctrl.now = clock.Now
	openStampedStore(t, store, now.Add(-time.Hour))

	const ws = planTestWS
	off := false
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1)})
	createPostureTeam(t, store, "optout", api.PostureConverge, []api.Role{sleepRole("worker", 1)})
	if err := store.UpdateTeam(ws+"/optout", func(live *api.Team) error { live.ResumeOnBoot = &off; return nil }); err != nil {
		t.Fatalf("opt out: %v", err)
	}
	createPostureTeam(t, store, "held", api.PostureHold, []api.Role{sleepRole("worker", 1)})
	if err := store.UpdateTeam(ws+"/held", func(live *api.Team) error {
		live.PostureSource = api.PostureSourceOperator
		return nil
	}); err != nil {
		t.Fatalf("operator hold: %v", err)
	}
	for _, team := range []string{"crew", "optout", "held"} {
		seedLostSeat(t, store, ws, team, now.Add(-24*time.Hour))
	}

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}

	crew, err := store.GetTeam(ws + "/crew")
	if err != nil {
		t.Fatalf("get crew: %v", err)
	}
	if crew.Posture() != api.PostureConverge || crew.PostureSource != api.PostureSourceBoot {
		t.Errorf("crew posture = %q from %q, want converge from boot", crew.Posture(), crew.PostureSource)
	}
	for _, team := range []string{"optout", "held"} {
		tm, _ := store.GetTeam(ws + "/" + team)
		if tm.Posture() != api.PostureHold {
			t.Errorf("%s posture = %q, want hold", team, tm.Posture())
		}
	}
	if got := len(ring.Snapshot(events.Filter{Kind: events.Kind("team.resumed-on-boot")}, 0)); got != 1 {
		t.Errorf("team.resumed-on-boot events = %d, want 1 (crew only)", got)
	}
	if n := api.CountAlive(store.ListSessionsByTeam(ws, "crew")); n != 0 {
		t.Fatalf("StartCold spawned %d seat(s), want 0: spawning is the reconcile loop's", n)
	}

	// The boot reap still charges the lost seat one restart and its backoff
	// today; RB7 removes that charge. Move past the backoff so these cases
	// read the RB6 wiring alone.
	clock.Advance(time.Hour)
	ctrl.ReconcileOnce()
	if n := api.CountAlive(store.ListSessionsByTeam(ws, "crew")); n != 1 {
		t.Errorf("after one reconcile crew has %d seat(s), want 1", n)
	}
	for _, team := range []string{"optout", "held"} {
		if n := api.CountAlive(store.ListSessionsByTeam(ws, team)); n != 0 {
			t.Errorf("%s spawned %d seat(s), want 0", team, n)
		}
	}
}

// TestStartColdResumeStillMeetsTheBudget: a resumed team spawns through the
// normal reconcile path, so a budget that refuses the spawn leaves it at
// converge with the spawn held to the ceiling and the refusal reported, as a
// cold converge is today.
func TestStartColdResumeStillMeetsTheBudget(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := newTestClock(now)
	ctrl.now = clock.Now
	openStampedStore(t, store, now.Add(-time.Hour))

	// The team declares more sessions than its ceiling allows. The reconciler
	// reports the refusal and clips the spawn to the ceiling (admission.Repair,
	// declared above the limit), as it does for a cold converge.
	ctrl.Snapshots = stubSnapshots{snap: admission.Snapshot{
		LiveSessions: 0, DeclaredSessions: 3, TokensMetered: true, TokensSeen: 1,
	}}
	createBudgetTeamFixture(t, store, "test-boot-budget", "crew", api.Budget{MaxSessions: 1}, []api.Role{sleepRole("worker", 1)})
	const key = "test-boot-budget/crew"
	setReplicas(t, store, key, "worker", 3)
	seedLostSeat(t, store, "test-boot-budget", "crew", now.Add(-24*time.Hour))

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if tm, _ := store.GetTeam(key); tm.Posture() != api.PostureConverge || tm.PostureSource != api.PostureSourceBoot {
		t.Errorf("posture = %q from %q, want converge from boot", tm.Posture(), tm.PostureSource)
	}

	// The boot reap still charges the lost seat one restart and its backoff
	// today; RB7 removes that charge. Move past the backoff so these cases
	// read the RB6 wiring alone.
	clock.Advance(time.Hour)
	ctrl.ReconcileOnce()
	// Admission clips a refused spawn to the ceiling (1 here) and reports the
	// refusal; a cold converge at main does the same (alive 1, refused 1).
	if n := api.CountAlive(store.ListSessionsByTeam("test-boot-budget", "crew")); n != 1 {
		t.Errorf("a refused budget left %d seat(s), want exactly the ceiling of 1 (a cold converge at main measures 1)", n)
	}
	if got := len(ring.Snapshot(events.Filter{Kind: events.KindAdmissionRefused}, 0)); got != 1 {
		t.Errorf("admission.refused events = %d, want 1", got)
	}
	if tm, _ := store.GetTeam(key); tm.Posture() != api.PostureConverge {
		t.Errorf("posture after the refusal = %q, want converge", tm.Posture())
	}
}

// TestBootRunsComeOnlyFromScheduledRoles is the open item of the RB5 review:
// the snapshot builder filters runs to the team's scheduled roles. A schedule
// status the store keeps for a role that dropped its schedule must not count as
// the team's presence at condition 6.
func TestBootRunsComeOnlyFromScheduledRoles(t *testing.T) {
	t.Parallel()
	store := api.NewStore()
	ctrl := NewController(store, nil)

	nightly := sleepRole("nightly", 1)
	nightly.Schedule = &api.SchedulePolicy{}
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{nightly, sleepRole("worker", 1)})

	start := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Minute)
	stale := start.Add(-30 * 24 * time.Hour)
	for role, at := range map[string]time.Time{"nightly": start, "worker": stale, "gone": stale} {
		role, at := role, at
		key := planTestWS + "/crew/" + role
		if _, err := store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
			st.Key = key
			st.History = []api.RunRecord{{Session: role + "-g1-0", StartedAt: at, EndedAt: at.Add(10 * time.Minute)}}
			return true
		}); err != nil {
			t.Fatalf("seed schedule status %s: %v", role, err)
		}
	}

	tm, err := store.GetTeam(planTestWS + "/crew")
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	got := ctrl.bootRunsOf(tm)
	if len(got) != 1 || got[0].Role != "nightly" || !got[0].StartedAt.Equal(start) || !got[0].EndedAt.Equal(end) {
		t.Errorf("runs = %+v, want the one nightly run %v to %v", got, start, end)
	}
}

// bootHeldCase is one wiring case where StartCold must leave a cold team held:
// the money-safety conditions of section 2.3, reached through the daemon's
// entry point and not through the pure function.
type bootHeldCase struct {
	name string
	// stamp is the alive stamp: zero means none is written.
	stamp time.Time
	// seatCreated is when the lost seat's row was created.
	seatCreated time.Time
	// seatState is the lost seat's state; a running row with a pane counts the
	// stamp itself as presence (condition 6), the other states do not (a crash-loop row would read as alive and the team as not cold).
	seatState api.SessionState
	seatPane  string
	cfg       BootConfig
	suspended bool
	// hibernated marks the team hibernated before the start (condition 3).
	hibernated bool
}

// TestStartColdHoldsWhereAConditionFails: each case is a cold team persisted at
// converge that StartCold must still hold, and must not announce as resumed.
func TestStartColdHoldsWhereAConditionFails(t *testing.T) {
	skipIfNoTmux(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Hour)
	cases := []bootHeldCase{
		{name: "stale alive stamp (cond 5)", stamp: now.Add(-30 * 24 * time.Hour), seatCreated: now.Add(-31 * 24 * time.Hour), seatState: api.SessionRunning, seatPane: "%999999", cfg: bootResumeConfig},
		{name: "no alive stamp (cond 5)", seatCreated: now.Add(-time.Hour), seatState: api.SessionRunning, seatPane: "%999999", cfg: bootResumeConfig},
		{name: "cluster setting off (cond 1)", stamp: fresh, seatCreated: now.Add(-24 * time.Hour), seatState: api.SessionRunning, seatPane: "%999999", cfg: BootConfig{ClusterOn: false, Window: bootResumeConfig.Window}},
		{name: "suspended cluster (cond 2)", stamp: fresh, seatCreated: now.Add(-24 * time.Hour), seatState: api.SessionRunning, seatPane: "%999999", cfg: bootResumeConfig, suspended: true},
		{name: "a 1-day window and a 2-day-old stamp (cond 5)", stamp: now.Add(-48 * time.Hour), seatCreated: now.Add(-49 * time.Hour), seatState: api.SessionRunning, seatPane: "%999999", cfg: BootConfig{ClusterOn: true, Window: 24 * time.Hour}},
		{name: "hibernated team (cond 3)", stamp: fresh, seatCreated: now.Add(-24 * time.Hour), seatState: api.SessionRunning, seatPane: "%999999", cfg: bootResumeConfig, hibernated: true},
		{name: "latest presence older than the window before the stamp (cond 6)", stamp: fresh, seatCreated: fresh.Add(-10 * 24 * time.Hour), seatState: api.SessionFailed, cfg: bootResumeConfig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, _, ctrl, cleanup := setup(t)
			t.Cleanup(cleanup)
			ring := events.NewRing(0)
			ctrl.Events = ring
			ctrl.now = newTestClock(now).Now
			if tc.suspended {
				ctrl.Suspended = func() bool { return true }
			}
			if tc.stamp.IsZero() {
				// No bolt, so no stamp.
			} else {
				openStampedStore(t, store, tc.stamp)
			}
			createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1)})
			if tc.hibernated {
				if err := store.UpdateTeam(planTestWS+"/crew", func(live *api.Team) error {
					live.Hibernate = &api.HibernateMark{}
					return nil
				}); err != nil {
					t.Fatalf("hibernate: %v", err)
				}
			}
			if err := store.CreateSession(&api.Session{
				Name: "crew-worker-g1-0", Workspace: planTestWS, Team: "crew", Role: "worker", Generation: 1,
				State: tc.seatState, PaneID: tc.seatPane, CreatedAt: tc.seatCreated,
			}); err != nil {
				t.Fatalf("seed seat: %v", err)
			}

			if err := ctrl.StartCold(tc.cfg); err != nil {
				t.Fatalf("StartCold: %v", err)
			}
			tm, _ := store.GetTeam(planTestWS + "/crew")
			if tm.Posture() != api.PostureHold || tm.PostureSource == api.PostureSourceBoot {
				t.Errorf("posture = %q from %q, want hold and not from boot", tm.Posture(), tm.PostureSource)
			}
			if got := len(ring.Snapshot(events.Filter{Kind: events.Kind("team.resumed-on-boot")}, 0)); got != 0 {
				t.Errorf("team.resumed-on-boot events = %d, want 0", got)
			}
			ctrl.ReconcileOnce()
			if n := api.CountAlive(store.ListSessionsByTeam(planTestWS, "crew")); n != 0 {
				t.Errorf("a held team spawned %d seat(s)", n)
			}
		})
	}
}

// TestStartColdLeavesATeamWithASurvivingPaneAlone is section 2.2 step 2: a team
// with a seat whose pane survived adoption is maintained, not cold, so it is not
// boot-eligible. It converges from the start derivation, as today, and no
// resumed-on-boot event is emitted. The surviving pane is a real one.
func TestStartColdLeavesATeamWithASurvivingPaneAlone(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))

	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1), sleepRole("other", 1)})
	if _, err := ctrl.SetConvergencePosture(planTestWS+"/crew", api.PostureConverge); err != nil {
		t.Fatalf("converge: %v", err)
	}
	ctrl.ReconcileOnce() // spawns real seats, so real panes exist
	if n := api.CountAlive(store.ListSessionsByTeam(planTestWS, "crew")); n != 2 {
		t.Fatalf("setup spawned %d seat(s), want 2", n)
	}
	// One row loses its pane: the reboot took it, but its sibling's pane lives.
	if err := store.UpdateSession(planTestWS+"/crew-other-g1-0", func(live *api.Session) error {
		live.PaneID = "%999999"
		return nil
	}); err != nil {
		t.Fatalf("lose one pane: %v", err)
	}

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	tm, _ := store.GetTeam(planTestWS + "/crew")
	if tm.PostureSource == api.PostureSourceBoot {
		t.Errorf("a team with a surviving pane was resumed from boot")
	}
	if tm.Posture() != api.PostureConverge {
		t.Errorf("posture = %q, want converge from the live pane", tm.Posture())
	}
	if got := len(ring.Snapshot(events.Filter{Kind: events.Kind("team.resumed-on-boot")}, 0)); got != 0 {
		t.Errorf("team.resumed-on-boot events = %d, want 0", got)
	}
}

// TestStartColdReadsTheCarriedPriorOfAStartHold is the wiring side of the RB5
// "a start hold carrying a prior operator converge" row: a team a first cold
// start held (source start, prior converge) and a second start finds cold again
// resumes, because the persisted source is what the snapshot reads.
func TestStartColdReadsTheCarriedPriorOfAStartHold(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))

	createPostureTeam(t, store, "crew", api.PostureHold, []api.Role{sleepRole("worker", 1)})
	if err := store.UpdateTeam(planTestWS+"/crew", func(live *api.Team) error {
		live.PostureSource = api.PostureSourceStart
		live.PostureSetAt = now.Add(-2 * time.Hour)
		live.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, Source: api.PostureSourceOperator, SetAt: now.Add(-48 * time.Hour)}
		return nil
	}); err != nil {
		t.Fatalf("persist the start hold: %v", err)
	}
	seedLostSeat(t, store, planTestWS, "crew", now.Add(-24*time.Hour))

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	tm, _ := store.GetTeam(planTestWS + "/crew")
	if tm.Posture() != api.PostureConverge || tm.PostureSource != api.PostureSourceBoot {
		t.Errorf("posture = %q from %q, want converge from boot", tm.Posture(), tm.PostureSource)
	}
	if got := len(ring.Snapshot(events.Filter{Kind: events.Kind("team.resumed-on-boot")}, 0)); got != 1 {
		t.Errorf("team.resumed-on-boot events = %d, want 1", got)
	}
}

// Rows P1 to P3 come from the mutant run on #1723 (second marvel-builder seat,
// team arcaven-kinu): each kills one wrong wiring, named on its test.

// P1 (kills "decide after the reap"): a running row with a pane counts the alive stamp as presence, so a team
// whose only seat was created long before the stamp still resumes. After the
// reap that row is crashed and the stamp no longer counts.
func TestStartColdCountsTheStampAsPresenceOfAPanedRow(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1)})
	seedLostSeat(t, store, planTestWS, "crew", now.Add(-10*24*time.Hour))
	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatal(err)
	}
	tm, _ := store.GetTeam(planTestWS + "/crew")
	if tm.PostureSource != api.PostureSourceBoot || tm.Posture() != api.PostureConverge {
		t.Errorf("posture = %q from %q, want converge from boot", tm.Posture(), tm.PostureSource)
	}
}

// P2 (kills "runs dropped"): a scheduled role's recent run is presence for condition 6.
func TestStartColdCountsAScheduledRunAsPresence(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	stamp := now.Add(-time.Hour)
	openStampedStore(t, store, stamp)
	nightly := sleepRole("nightly", 1)
	nightly.Schedule = &api.SchedulePolicy{}
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{nightly})
	if err := store.CreateSession(&api.Session{Name: "crew-nightly-g1-0", Workspace: planTestWS, Team: "crew", Role: "nightly", Generation: 1, State: api.SessionFailed, CreatedAt: stamp.Add(-10 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	key := planTestWS + "/crew/nightly"
	if _, err := store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		st.Key = key
		st.History = []api.RunRecord{{Session: "x", StartedAt: stamp.Add(-25 * time.Hour), EndedAt: stamp.Add(-24 * time.Hour)}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatal(err)
	}
	tm, _ := store.GetTeam(planTestWS + "/crew")
	if tm.PostureSource != api.PostureSourceBoot {
		t.Errorf("posture = %q from %q, want converge from boot", tm.Posture(), tm.PostureSource)
	}
}

// P3 (kills "prior not cleared"): the boot writer clears the carried prior.
func TestStartColdClearsThePrior(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureHold, []api.Role{sleepRole("worker", 1)})
	if err := store.UpdateTeam(planTestWS+"/crew", func(live *api.Team) error {
		live.PostureSource = api.PostureSourceStart
		live.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, Source: api.PostureSourceOperator, SetAt: now.Add(-48 * time.Hour)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seedLostSeat(t, store, planTestWS, "crew", now.Add(-24*time.Hour))
	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatal(err)
	}
	tm, _ := store.GetTeam(planTestWS + "/crew")
	if tm.PriorPosture != nil {
		t.Errorf("prior = %+v, want nil after a boot resume", tm.PriorPosture)
	}
}

// failingPanes is a real tmux driver whose pane listing fails, as a tmux outage
// does.
type failingPanes struct{ session.TmuxDriver }

func (failingPanes) PaneStatuses() (map[string]tmux.PaneStatus, error) {
	return nil, errors.New("tmux: no server running")
}

// TestStartColdResumesNothingWhenTmuxCannotBeAsked: a tmux outage cannot tell a
// lost pane from a living one, so no team resumes (the money-safe answer).
func TestStartColdResumesNothingWhenTmuxCannotBeAsked(t *testing.T) {
	skipIfNoTmux(t)
	store := api.NewStore()
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	ctrl := NewController(store, session.NewManager(store, failingPanes{driver}))
	ring := events.NewRing(0)
	ctrl.Events = ring
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1)})
	seedLostSeat(t, store, planTestWS, "crew", now.Add(-24*time.Hour))

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	tm, _ := store.GetTeam(planTestWS + "/crew")
	// A row with a pane is what makes tmux get asked, and with the listing
	// failing the reap leaves that row running, so the start
	// derivation reads the team as alive, as it does today. Nothing is from boot.
	if tm.PostureSource == api.PostureSourceBoot {
		t.Errorf("posture = %q from %q, want nothing resumed from boot", tm.Posture(), tm.PostureSource)
	}
	if got := len(ring.Snapshot(events.Filter{Kind: events.KindTeamResumedOnBoot}, 0)); got != 0 {
		t.Errorf("team.resumed-on-boot events = %d, want 0", got)
	}
}

// TestStartColdMessageNamesTheWithheldRoles: a role that opted out of a resumed
// team is named in the event, so an operator can see what did not come back.
func TestStartColdMessageNamesTheWithheldRoles(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))

	off := false
	nightly := sleepRole("nightly", 1)
	nightly.ResumeOnBoot = &off
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1), nightly})
	seedLostSeat(t, store, planTestWS, "crew", now.Add(-24*time.Hour))

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	got := ring.Snapshot(events.Filter{Kind: events.KindTeamResumedOnBoot}, 0)
	if len(got) != 1 || !strings.Contains(got[0].Message, "nightly") || strings.Contains(got[0].Message, "worker") {
		t.Errorf("events = %+v, want one resumed-on-boot naming nightly as withheld and not worker", got)
	}
}

// The decision itself, called directly: resumeTeam also refuses a team with a live
// seat, which shields StartCold's result from a decision that wrongly resumes,
// and RB7 removes that shield. These two read the map decideBoot returns.
func TestDecideBootResumesNothingWithTmuxDown(t *testing.T) {
	skipIfNoTmux(t)
	store := api.NewStore()
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatal(err)
	}
	ctrl := NewController(store, session.NewManager(store, failingPanes{driver}))
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1)})
	seedLostSeat(t, store, planTestWS, "crew", now.Add(-24*time.Hour))
	if got := ctrl.decideBoot(bootResumeConfig); len(got) != 0 {
		t.Errorf("decideBoot with tmux down resumed %d team(s), want 0", len(got))
	}
}

func TestDecideBootSkipsATeamWithASurvivingPane(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))
	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1), sleepRole("other", 1)})
	if _, err := ctrl.SetConvergencePosture(planTestWS+"/crew", api.PostureConverge); err != nil {
		t.Fatal(err)
	}
	ctrl.ReconcileOnce()
	if err := store.UpdateSession(planTestWS+"/crew-other-g1-0", func(live *api.Session) error { live.PaneID = "%999999"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := ctrl.decideBoot(bootResumeConfig); len(got) != 0 {
		t.Errorf("decideBoot with a surviving pane resumed %d team(s), want 0", len(got))
	}
}

// TestResumeTeamWritesNothingForATeamWithALiveSeat: the decision is taken before
// the reap, from rows, and a row with no pane (crash-loop backoff, pending)
// counts as alive without proving a pane. A team whose only live row is such a
// row is decided Resume, but the start derivation already reads it as running,
// so resumeTeam must leave it alone: no boot posture and no event. This is the
// guard's own test; without the guard the team is rewritten as resumed.
func TestResumeTeamWritesNothingForATeamWithALiveSeat(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(0)
	ctrl.Events = ring
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctrl.now = newTestClock(now).Now
	openStampedStore(t, store, now.Add(-time.Hour))

	createPostureTeam(t, store, "crew", api.PostureConverge, []api.Role{sleepRole("worker", 1)})
	if err := store.CreateSession(&api.Session{
		Name: "crew-worker-g1-0", Workspace: planTestWS, Team: "crew", Role: "worker", Generation: 1,
		State: api.SessionCrashLoopBackOff, CreatedAt: now.Add(-24 * time.Hour),
	}); err != nil {
		t.Fatalf("seed backoff row: %v", err)
	}
	// The decision alone says resume: no pane survived and the team was recent.
	if got := ctrl.decideBoot(bootResumeConfig); len(got) != 1 {
		t.Fatalf("decideBoot resumed %d team(s), want 1: the case needs a team the decision resumes", len(got))
	}

	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	tm, _ := store.GetTeam(planTestWS + "/crew")
	if tm.PostureSource == api.PostureSourceBoot {
		t.Errorf("posture source = %q: a team with a live seat was rewritten as resumed from boot", tm.PostureSource)
	}
	if got := len(ring.Snapshot(events.Filter{Kind: events.KindTeamResumedOnBoot}, 0)); got != 0 {
		t.Errorf("team.resumed-on-boot events = %d, want 0 for a team that was never cold", got)
	}
}
