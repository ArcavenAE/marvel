package team

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// MS1 (aae-orc-x2qbc): marvel tells director where a seat's mail starts, on the
// launches it knows are not inheritance. A seat that is new to its team, or
// added by a scale-up, starts at the head. A shift successor, a wake, a crash
// repair and a health restart name a predecessor, so director infers their
// start from it and marvel leaves DIRECTOR_START unset.
//
// These tests read the environment the seat's process actually got: the role's
// command writes it to a file named for the session, then sleeps. They start
// real panes on the package's scratch tmux server, as the other reconcile tests
// do.

// startEnvRole is a role whose seats record their launch environment under dir.
func startEnvRole(dir, name string, replicas int) api.Role {
	return api.Role{
		Name:     name,
		Replicas: replicas,
		Runtime: api.Runtime{
			Name: "sh", Command: "sh",
			Args: []string{"-c", `env > "$0/$MARVEL_SESSION.$$.env"; exec sleep 300`, dir},
		},
	}
}

// envFiles are the launch environments written for a session so far. A seat
// that replaces another under the same name writes a second file, named for its
// own process.
func envFiles(dir, session string) map[string]bool {
	out := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(dir, session+".*.env"))
	for _, f := range files {
		out[f] = true
	}
	return out
}

// launchEnv waits for a launch environment of the session that is not in known
// and returns it as a map.
func launchEnv(t *testing.T, dir, session string, known map[string]bool) map[string]string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for path := range envFiles(dir, session) {
			if known[path] {
				continue
			}
			raw, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(raw), "MARVEL_SESSION=") {
				continue
			}
			env := map[string]string{}
			for _, line := range strings.Split(string(raw), "\n") {
				if k, v, ok := strings.Cut(line, "="); ok {
					env[k] = v
				}
			}
			return env
		}
		if time.Now().After(deadline) {
			t.Fatalf("seat %s wrote no new launch environment under %s", session, dir)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func wantStart(t *testing.T, dir, session string, known map[string]bool, want string) {
	t.Helper()
	env := launchEnv(t, dir, session, known)
	if got := env["DIRECTOR_START"]; got != want {
		t.Errorf("seat %s: DIRECTOR_START = %q, want %q", session, got, want)
	}
}

func startNames(sessions []api.Session) map[string]bool {
	out := map[string]bool{}
	for _, s := range sessions {
		out[s.Name] = true
	}
	return out
}

// A seat of a team the daemon has not run before starts at the head.
func TestNewTeamSeatsLaunchAtTheHead(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	dir := realDir(t)
	createTeamFixture(t, store, "test-ms1-new", "squad", []api.Role{startEnvRole(dir, "worker", 2)})

	ctrl.ReconcileOnce()

	seats := store.ListSessionsByTeamRole("test-ms1-new", "squad", "worker")
	if len(seats) != 2 {
		t.Fatalf("seats = %d, want 2", len(seats))
	}
	for _, s := range seats {
		wantStart(t, dir, s.Name, nil, "head")
	}
}

// A replica added by a scale-up starts at the head.
func TestScaleUpSeatLaunchesAtTheHead(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	dir := realDir(t)
	createTeamFixture(t, store, "test-ms1-up", "squad", []api.Role{startEnvRole(dir, "worker", 1)})
	ctrl.ReconcileOnce()
	before := startNames(store.ListSessionsByTeamRole("test-ms1-up", "squad", "worker"))
	if len(before) != 1 {
		t.Fatalf("setup: seats = %d, want 1", len(before))
	}

	if err := store.UpdateTeam("test-ms1-up/squad", func(live *api.Team) error {
		live.Roles[0].Replicas = 2
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctrl.ReconcileOnce()

	var added []api.Session
	for _, s := range store.ListSessionsByTeamRole("test-ms1-up", "squad", "worker") {
		if !before[s.Name] {
			added = append(added, s)
		}
	}
	if len(added) != 1 {
		t.Fatalf("seats added by the scale-up = %d, want 1", len(added))
	}
	wantStart(t, dir, added[0].Name, nil, "head")
}

// A shift successor names its predecessor, so director infers where it starts.
func TestShiftSuccessorLaunchesWithNoStart(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	dir := realDir(t)
	createTeamFixture(t, store, "test-ms1-shift", "squad", []api.Role{startEnvRole(dir, "crew", 1)})
	ctrl.ReconcileOnce()
	first := aliveSessions(store.ListSessionsByTeamRoleGeneration("test-ms1-shift", "squad", "crew", 1))
	if len(first) != 1 {
		t.Fatalf("first generation = %d sessions, want 1", len(first))
	}
	if err := store.UpdateTeam("test-ms1-shift/squad", func(live *api.Team) error {
		live.ShiftRequests = map[string]api.ShiftRequest{"crew": {Session: first[0].Key(), Cause: api.ShiftTriggerMaxAge, RequestedAt: time.Now().UTC()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.InitiateShift("test-ms1-shift/squad", "crew"); err != nil {
		t.Fatal(err)
	}
	ctrl.ReconcileOnce()

	next := aliveSessions(store.ListSessionsByTeamRoleGeneration("test-ms1-shift", "squad", "crew", 2))
	if len(next) != 1 {
		t.Fatalf("second generation = %d sessions, want 1", len(next))
	}
	wantStart(t, dir, next[0].Name, nil, "")
}

// A crash repair names the seat it replaces.
func TestCrashRepairSeatLaunchesWithNoStart(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	clock := newTestClock(time.Date(2026, 4, 18, 0, 0, 0, 0, time.UTC))
	ctrl.now = clock.Now
	dir := realDir(t)
	createTeamFixture(t, store, "test-ms1-crash", "squad", []api.Role{startEnvRole(dir, "worker", 1)})
	ctrl.ReconcileOnce()
	first := store.ListSessionsByTeamRole("test-ms1-crash", "squad", "worker")
	if len(first) != 1 {
		t.Fatalf("setup: seats = %d, want 1", len(first))
	}
	// The pane's shell may write the file after ReconcileOnce returns.
	launchEnv(t, dir, first[0].Name, nil)
	known := envFiles(dir, first[0].Name)
	if len(known) != 1 {
		t.Fatalf("setup: the first seat wrote %d launch environments, want 1", len(known))
	}
	killPaneAndWait(t, first[0].PaneID)
	ctrl.ReconcileOnce()
	clock.Advance(90 * time.Second)
	ctrl.ReconcileOnce()

	got := store.ListSessionsByTeamRole("test-ms1-crash", "squad", "worker")
	if len(got) != 1 || got[0].Predecessor == "" {
		t.Fatalf("after repair: seats = %+v, want one replacement that names its predecessor", got)
	}
	wantStart(t, dir, got[0].Name, known, "")
}

// A health restart keeps the predecessor's key for the replacement.
func TestHealthRestartSeatLaunchesWithNoStart(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	clock := newTestClock(time.Date(2026, 4, 18, 0, 0, 0, 0, time.UTC))
	ctrl.now = clock.Now
	dir := realDir(t)
	createTeamFixture(t, store, "test-ms1-restart", "squad", []api.Role{startEnvRole(dir, "worker", 1)})
	ctrl.ReconcileOnce()
	seats := store.ListSessionsByTeamRole("test-ms1-restart", "squad", "worker")
	if len(seats) != 1 {
		t.Fatalf("setup: seats = %d, want 1", len(seats))
	}
	// The pane's shell may write the file after ReconcileOnce returns.
	launchEnv(t, dir, seats[0].Name, nil)
	known := envFiles(dir, seats[0].Name)
	if len(known) != 1 {
		t.Fatalf("setup: the first seat wrote %d launch environments, want 1", len(known))
	}
	team, err := store.GetTeam("test-ms1-restart/squad")
	if err != nil {
		t.Fatal(err)
	}
	role := team.Roles[0]
	victim := seats[0]
	ctrl.restartSession(&victim, &team, &role)
	clock.Advance(30 * time.Minute)
	ctrl.ReconcileOnce()

	got := store.ListSessionsByTeamRole("test-ms1-restart", "squad", "worker")
	if len(got) != 1 || got[0].Predecessor == "" {
		t.Fatalf("after restart: seats = %+v, want one replacement that names its predecessor", got)
	}
	wantStart(t, dir, got[0].Name, known, "")
}

// A wake starts each seat as the successor of the seat it replaces.
func TestWakeSeatLaunchesWithNoStart(t *testing.T) {
	skipIfNoTmux(t)
	store, ctrl, cleanup := setupWithBolt(t, filepath.Join(t.TempDir(), "marvel.db"))
	t.Cleanup(cleanup)
	clock := newTestClock(listEpoch)
	ctrl.now = clock.Now
	dir := realDir(t)
	const ws = "test-ms1-wake"
	createTeamFixture(t, store, ws, "squad", []api.Role{startEnvRole(dir, "supervisor", 1)})
	hibernated := ws + "/squad-supervisor-before"
	if err := store.UpdateTeam(ws+"/squad", func(live *api.Team) error {
		live.ConvergencePosture = api.PostureHold
		live.Hibernate = &api.HibernateMark{State: api.HibernateHibernated, Since: clock.Now(), Mode: api.HibernateModeHandoff, Seats: []string{hibernated}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordResume(api.ResumeEntry{Session: hibernated, Workspace: ws, Team: "squad", Role: "supervisor", LaunchedAt: listEpoch.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}

	if err := ctrl.Wake(ws+"/squad", WakeOptions{Actor: "op", Source: "cli"}); err != nil {
		t.Fatal(err)
	}
	ctrl.ReconcileOnce()

	got := store.ListSessionsByTeamRole(ws, "squad", "supervisor")
	if len(got) != 1 || got[0].Predecessor != hibernated {
		t.Fatalf("seats after the wake = %+v, want one whose predecessor is %s", got, hibernated)
	}
	wantStart(t, dir, got[0].Name, nil, "")
}

// A role added to a team that is already running has no predecessor either:
// its seats start at the head.
func TestNewRoleInARunningTeamLaunchesAtTheHead(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	dir := realDir(t)
	createTeamFixture(t, store, "test-ms1-role", "squad", []api.Role{startEnvRole(dir, "worker", 1)})
	ctrl.ReconcileOnce()

	if err := store.UpdateTeam("test-ms1-role/squad", func(live *api.Team) error {
		live.Roles = append(live.Roles, startEnvRole(dir, "extra", 1))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctrl.ReconcileOnce()

	got := store.ListSessionsByTeamRole("test-ms1-role", "squad", "extra")
	if len(got) != 1 {
		t.Fatalf("seats of the new role = %d, want 1", len(got))
	}
	wantStart(t, dir, got[0].Name, nil, "head")
}

// A seat the reconciler re-creates after it was deleted names no predecessor,
// so it starts at the head. Director reads the start only when it creates a
// durable, so a seat whose durable survived does not move (director#796,
// TestStartIgnoredForExistingDurable).
func TestRecreatedSeatLaunchesAtTheHead(t *testing.T) {
	skipIfNoTmux(t)
	store, mgr, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	dir := realDir(t)
	createTeamFixture(t, store, "test-ms1-redo", "squad", []api.Role{startEnvRole(dir, "worker", 1)})
	ctrl.ReconcileOnce()
	first := store.ListSessionsByTeamRole("test-ms1-redo", "squad", "worker")
	if len(first) != 1 {
		t.Fatalf("setup: seats = %d, want 1", len(first))
	}
	// The pane's shell may write the file after ReconcileOnce returns.
	launchEnv(t, dir, first[0].Name, nil)
	known := envFiles(dir, first[0].Name)
	if err := mgr.Delete(first[0].Key()); err != nil {
		t.Fatal(err)
	}
	ctrl.ReconcileOnce()

	got := store.ListSessionsByTeamRole("test-ms1-redo", "squad", "worker")
	if len(got) != 1 || got[0].Predecessor != "" {
		t.Fatalf("after the delete: seats = %+v, want one re-created seat with no predecessor", got)
	}
	wantStart(t, dir, got[0].Name, known, "head")
}

// A DIRECTOR_START the operator set in the role's env is the operator's choice,
// and marvel does not replace it.
func TestOperatorDirectorStartIsNotOverwritten(t *testing.T) {
	skipIfNoTmux(t)
	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	dir := realDir(t)
	role := startEnvRole(dir, "worker", 1)
	role.Runtime.Env = map[string]string{"DIRECTOR_START": "all"}
	createTeamFixture(t, store, "test-ms1-own", "squad", []api.Role{role})

	ctrl.ReconcileOnce()

	got := store.ListSessionsByTeamRole("test-ms1-own", "squad", "worker")
	if len(got) != 1 {
		t.Fatalf("seats = %d, want 1", len(got))
	}
	wantStart(t, dir, got[0].Name, nil, "all")
}

// A scheduled run is a firing of its role, not a seat joining its team, so
// marvel says nothing about where its mail starts.
func TestScheduledRunLaunchesWithNoStart(t *testing.T) {
	dir := realDir(t)
	rt := api.Runtime{
		Name: "sh", Command: "sh", Mode: api.RuntimeModeHeadless,
		Args: []string{"-c", `env > "$0/run.env"`, dir},
	}
	r := newClockRig(t, "test-ms1-sched", time.Date(2026, 10, 1, 6, 0, 0, 0, time.UTC),
		clockRole("Etc/UTC", rt, nil))
	r.ctrl.ReconcileOnce()
	r.clock.Advance(17*time.Minute + 30*time.Second)
	r.ctrl.ReconcileOnce()
	if ss := r.sessions(); len(ss) != 1 || ss[0].Firing == "" {
		t.Fatalf("at the due time: sessions %+v, want one run of a firing", summarize(ss))
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		raw, err := os.ReadFile(filepath.Join(dir, "run.env"))
		if err == nil && strings.Contains(string(raw), "MARVEL_SESSION=") {
			if strings.Contains(string(raw), "DIRECTOR_START=") {
				t.Errorf("a scheduled run has DIRECTOR_START in its environment, want it absent")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the scheduled run wrote no environment to %s", dir)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
