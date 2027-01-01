package team

import (
	"testing"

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
