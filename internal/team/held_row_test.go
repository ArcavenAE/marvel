package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/requiretool"
	"github.com/arcavenae/marvel/internal/tmux"
)

// A row held for its pane is freed on a live daemon: a person kills the pane
// and deletes the session, and the next tick starts the seat once.
func TestAHeldRowIsFreedWithoutARestart(t *testing.T) {
	requiretool.Path(t, "tmux")
	const ws = "test-held-row"
	store, sessMgr, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ring := events.NewRing(64)
	sessMgr.Events, ctrl.Events = ring, ring
	createTeamFixture(t, store, ws, "squad", []api.Role{{
		Name: "worker", Replicas: 1,
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}})
	row := api.Session{
		Name: "squad-worker-g1-0", Workspace: ws, Team: "squad", Role: "worker",
		Generation: 1, State: api.SessionPending,
	}
	seedSession(t, store, row)
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.NewSession("marvel-" + ws); err != nil {
		t.Fatal(err)
	}
	pane, err := driver.NewPane("marvel-"+ws, "sleep 300", row.Name, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sessMgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}
	warned := false
	for _, ev := range ring.Snapshot(events.Filter{}, 0) {
		warned = warned || ev.Session == row.Key() && ev.Severity == events.SeverityWarning
	}
	if !warned {
		t.Errorf("no warning event names the held row %s", row.Key())
	}

	ctrl.ReconcileOnce()
	if got := store.ListSessionsByTeamRole(ws, "squad", "worker"); len(got) != 1 || got[0].PaneID != "" {
		t.Fatalf("while held: %d rows %+v, want the one pending row", len(got), got)
	}
	if err := driver.KillPane(pane); err != nil {
		t.Fatal(err)
	}
	if err := sessMgr.DeleteAndReap(row.Key()); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	ctrl.ReconcileOnce()
	ctrl.ReconcileOnce()
	got := store.ListSessionsByTeamRole(ws, "squad", "worker")
	if len(got) != 1 || got[0].PaneID == "" {
		t.Fatalf("after delete: %d rows %+v, want one seat with a pane", len(got), got)
	}
	panes, err := driver.ListPanes("marvel-" + ws)
	if err != nil {
		t.Fatal(err)
	}
	made := 0
	for _, p := range panes {
		if p.Created {
			made++
		}
	}
	if made != 1 {
		t.Errorf("%d marvel panes, want 1: the role must start exactly once", made)
	}
}

// A row removed at start still shows its team was there. The boot decision
// reads that presence, and a team that was cold for another reason stays held.
func TestARowRemovedAtStartStillCountsForTheBootDecision(t *testing.T) {
	requiretool.Path(t, "tmux")
	store, sessMgr, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	ctrl.now = newTestClock(bootReapNow).Now
	openStampedStore(t, store, bootReapNow.Add(-time.Hour))
	pending := func(team string, created time.Time) {
		seedSession(t, store, api.Session{
			Name: team + "-worker-g1-0", Workspace: planTestWS, Team: team, Role: "worker",
			Generation: 1, State: api.SessionPending, CreatedAt: created,
		})
	}
	roles := []api.Role{sleepRole("worker", 1)}
	createPostureTeam(t, store, "crew", api.PostureConverge, roles)
	createPostureTeam(t, store, "disabled", api.PostureHold, roles)
	createPostureTeam(t, store, "stale", api.PostureConverge, roles)
	createPostureTeam(t, store, "empty", api.PostureConverge, roles)
	recent := bootReapNow.Add(-2 * time.Hour)
	pending("crew", recent)
	pending("disabled", recent)
	pending("stale", bootReapNow.Add(-30*24*time.Hour))

	if _, _, err := sessMgr.AdoptOrLeave(); err != nil {
		t.Fatal(err)
	}
	if left := store.ListSessions(); len(left) != 0 {
		t.Fatalf("%d rows left, want all removed, for this case to mean anything", len(left))
	}
	if err := ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	for team, want := range map[string]bool{"crew": true, "disabled": false, "stale": false, "empty": false} {
		got, err := store.GetTeam(planTestWS + "/" + team)
		if err != nil {
			t.Fatal(err)
		}
		if resumed := got.PostureSource == api.PostureSourceBoot; resumed != want {
			t.Errorf("team %s resumed on boot: %v, want %v", team, resumed, want)
		}
	}
}
