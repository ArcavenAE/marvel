package session

import (
	"errors"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// attachUnknown is a tmux that cannot say who is attached.
type attachUnknown struct{ *fake.Driver }

func (attachUnknown) SessionAttached(string) (bool, error) {
	return false, errors.New("list-clients: timed out")
}

// newUnrecorded makes a tmux session with one marvel pane that no store
// records.
func newUnrecorded(t *testing.T, d *fake.Driver, name string) string {
	t.Helper()
	if err := d.NewSession(name); err != nil {
		t.Fatalf("new session %s: %v", name, err)
	}
	id, err := d.NewPaneAt(name, "sleep 300", "t", "", nil, false)
	if err != nil {
		t.Fatalf("new pane in %s: %v", name, err)
	}
	return id
}

func hasPane(d *fake.Driver, session, id string) bool {
	panes, err := d.ListPanes(session)
	if err != nil {
		return false
	}
	for _, p := range panes {
		if p.ID == id {
			return true
		}
	}
	return false
}

// Unattended reclaim leaves a session a person is attached to, and says so.
// The attended reap still destroys it.
func TestReclaimLeavesAnAttachedSessionOfAnUnrecordedWorkspace(t *testing.T) {
	d := fake.New()
	newUnrecorded(t, d, "marvel-watched")
	newUnrecorded(t, d, "marvel-idle")
	d.Attach("marvel-watched")
	ring := events.NewRing(10)
	mgr := NewManager(api.NewStore(), d)
	mgr.Events = ring

	_, killed, err := mgr.AdoptOrReclaim()
	if err != nil {
		t.Fatalf("AdoptOrReclaim: %v", err)
	}
	names, err := d.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "marvel-watched" {
		t.Errorf("sessions after reclaim = %v, want only the attached marvel-watched", names)
	}
	if killed != 1 {
		t.Errorf("killed = %d, want 1: the unattached session alone", killed)
	}
	left := ring.Snapshot(events.Filter{Kind: events.KindReconcileLeft}, 0)
	if len(left) != 1 || left[0].Workspace != "watched" || !strings.Contains(left[0].Message, "attached") {
		t.Errorf("reconcile.left events = %+v, want one for workspace watched saying a client is attached", left)
	}

	if _, _, err := mgr.AdoptOrKill(); err != nil {
		t.Fatalf("AdoptOrKill: %v", err)
	}
	if names, _ = d.ListSessions(); len(names) != 0 {
		t.Errorf("sessions after the attended reap = %v, want none", names)
	}
}

func TestReclaimLeavesUnrecordedPanesOfAnAttachedSession(t *testing.T) {
	d := fake.New()
	id := newUnrecorded(t, d, "marvel-acme")
	d.Attach("marvel-acme")
	store := api.NewStore()
	if err := store.CreateWorkspace(&api.Workspace{Name: "acme"}); err != nil {
		t.Fatal(err)
	}

	_, killed, err := NewManager(store, d).AdoptOrReclaim()
	if err != nil {
		t.Fatalf("AdoptOrReclaim: %v", err)
	}
	if !hasPane(d, "marvel-acme", id) || killed != 0 {
		t.Errorf("reclaim killed %d and left pane present = %v, want the attached session's pane left",
			killed, hasPane(d, "marvel-acme", id))
	}
}

// Not knowing who is attached is not permission to destroy.
func TestReclaimLeavesASessionWhenAttachmentIsUnknown(t *testing.T) {
	d := fake.New()
	newUnrecorded(t, d, "marvel-unknown")

	_, killed, err := NewManager(api.NewStore(), attachUnknown{d}).AdoptOrReclaim()
	if err != nil {
		t.Fatalf("AdoptOrReclaim: %v", err)
	}
	if names, _ := d.ListSessions(); len(names) != 1 || killed != 0 {
		t.Errorf("reclaim killed %d, sessions = %v, want marvel-unknown left", killed, names)
	}
}

// The same for a pane of a recorded workspace: the pane-by-pane path asks too.
func TestReclaimLeavesAPaneWhenAttachmentIsUnknown(t *testing.T) {
	d := fake.New()
	id := newUnrecorded(t, d, "marvel-beta")
	store := api.NewStore()
	if err := store.CreateWorkspace(&api.Workspace{Name: "beta"}); err != nil {
		t.Fatal(err)
	}

	_, killed, err := NewManager(store, attachUnknown{d}).AdoptOrReclaim()
	if err != nil {
		t.Fatalf("AdoptOrReclaim: %v", err)
	}
	if !hasPane(d, "marvel-beta", id) || killed != 0 {
		t.Errorf("reclaim killed %d and left pane present = %v, want the pane left",
			killed, hasPane(d, "marvel-beta", id))
	}
}
