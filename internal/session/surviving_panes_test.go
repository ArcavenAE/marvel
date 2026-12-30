package session

import (
	"errors"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux"
)

// panesDriver answers the two pane reads SurvivingPanes makes and panics on any
// other driver call, so a write through the read-only query cannot go unseen.
type panesDriver struct {
	TmuxDriver
	listing map[string]tmux.PaneStatus
	err     error
}

func (d panesDriver) PaneStatuses() (map[string]tmux.PaneStatus, error) { return d.listing, d.err }
func (d panesDriver) PaneStatus(string) (tmux.PaneStatus, error)        { return tmux.PaneStatus{}, nil }

func seedPaneRow(t *testing.T, store *api.Store, name, pane string) {
	t.Helper()
	if err := store.CreateSession(&api.Session{
		Name: name, Workspace: "ws", Team: "crew", Role: "worker", Generation: 1,
		State: api.SessionRunning, PaneID: pane,
	}); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
}

// SurvivingPanes names only the rows whose pane exists and is not dead: a dead
// pane, a pane tmux no longer lists and a row with no pane are not survivors,
// and nothing is written.
func TestSurvivingPanesNamesOnlyLivePanes(t *testing.T) {
	t.Parallel()
	store := api.NewStore()
	seedPaneRow(t, store, "live", "%1")
	seedPaneRow(t, store, "dead", "%2")
	seedPaneRow(t, store, "missing", "%3")
	seedPaneRow(t, store, "nopane", "")
	m := NewManager(store, panesDriver{listing: map[string]tmux.PaneStatus{
		"%1": {Exists: true},
		"%2": {Exists: true, Dead: true},
	}})

	got, err := m.SurvivingPanes()
	if err != nil {
		t.Fatalf("SurvivingPanes: %v", err)
	}
	if len(got) != 1 || !got["ws/live"] {
		t.Errorf("survivors = %v, want only ws/live", got)
	}
	for _, s := range store.ListSessions() {
		if s.State != api.SessionRunning {
			t.Errorf("session %s state = %q after a read-only query, want running", s.Name, s.State)
		}
	}
}

// A tmux error is an error and no survivors, never a fleet of vanished panes.
func TestSurvivingPanesReportsATmuxError(t *testing.T) {
	t.Parallel()
	store := api.NewStore()
	seedPaneRow(t, store, "live", "%1")
	m := NewManager(store, panesDriver{err: errors.New("no server running")})

	got, err := m.SurvivingPanes()
	if err == nil {
		t.Fatal("SurvivingPanes returned no error for a tmux failure")
	}
	if len(got) != 0 {
		t.Errorf("survivors = %v with a tmux error, want none", got)
	}
}
