package session

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/tmux"
)

// A daemon that stops between storing a session's row and recording its pane
// leaves a pending row with no pane id. It counts as alive, so nothing starts
// the seat again, and its pane, if one was made, is matched to nothing. The
// pane carries its row's key in paneSessionOption, which a restart reads.

const paneSessionOption = "@marvel_session"

type halfStarted struct {
	t     *testing.T
	ws    string
	store *api.Store
	mgr   *Manager
	ring  *events.Ring
}

func newHalfStarted(t *testing.T, ws string) *halfStarted {
	t.Helper()
	skipIfNoTmux(t)
	store := api.NewStore()
	mgr, ring := newTmuxManager(t, store)
	if err := store.CreateWorkspace(&api.Workspace{Name: ws}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.driver.NewSession("marvel-" + ws); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.CleanupWorkspace(ws) })
	return &halfStarted{t: t, ws: ws, store: store, mgr: mgr, ring: ring}
}

func (h *halfStarted) tmux(args ...string) string {
	h.t.Helper()
	socket, err := tmux.SocketName()
	if err != nil {
		h.t.Fatal(err)
	}
	if socket != "" {
		args = append([]string{"-L", socket}, args...)
	}
	out, err := exec.Command("tmux", append([]string{"-u"}, args...)...).CombinedOutput()
	if err != nil {
		h.t.Fatalf("tmux %v: %s: %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

// row stores a pending row, with the pane id when one was recorded.
func (h *halfStarted) row(name, paneID string) string {
	h.t.Helper()
	sess := &api.Session{
		Name: name, Workspace: h.ws, Team: "squad", Role: "worker",
		State: api.SessionPending, PaneID: paneID,
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}
	if err := h.store.CreateSession(sess); err != nil {
		h.t.Fatal(err)
	}
	return sess.Key()
}

// pane makes a marvel pane, stamped with key unless key is empty.
func (h *halfStarted) pane(title, key string) string {
	h.t.Helper()
	driver, err := tmux.NewDriver()
	if err != nil {
		h.t.Fatal(err)
	}
	id, err := driver.NewPane("marvel-"+h.ws, "sleep 300", title, nil, false)
	if err != nil {
		h.t.Fatal(err)
	}
	if key != "" {
		h.tmux("set-option", "-p", "-t", id, paneSessionOption, key)
	}
	return id
}

func (h *halfStarted) restart() {
	h.t.Helper()
	if _, _, err := h.mgr.AdoptOrLeave(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *halfStarted) alive(paneID string) bool {
	h.t.Helper()
	panes, err := h.mgr.driver.ListPanes("marvel-" + h.ws)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, p := range panes {
		if p.ID == paneID {
			return true
		}
	}
	return false
}

// held asserts the row is still there with no pane, and that a warning names it.
func (h *halfStarted) held(key string) {
	h.t.Helper()
	got, err := h.store.GetSession(key)
	if err != nil {
		h.t.Fatalf("the row was removed, want it held: %v", err)
	}
	if got.PaneID != "" {
		h.t.Fatalf("the row took pane %s, want it held", got.PaneID)
	}
	for _, ev := range h.ring.Snapshot(events.Filter{}, 0) {
		if ev.Session == key && ev.Severity == events.SeverityWarning {
			return
		}
	}
	h.t.Errorf("no warning event names the held row %s", key)
}

func TestCreateStampsThePaneWithItsSessionKey(t *testing.T) {
	h := newHalfStarted(t, "test-stamp")
	sess := &api.Session{
		Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}
	if err := h.mgr.Create(sess); err != nil {
		t.Fatal(err)
	}
	if got := h.tmux("display-message", "-p", "-t", sess.PaneID, "#{"+paneSessionOption+"}"); got != sess.Key() {
		t.Errorf("pane %s carries %q, want %q", sess.PaneID, got, sess.Key())
	}
}

func TestARestartTakesOverTheStampedPane(t *testing.T) {
	h := newHalfStarted(t, "test-takeover")
	key := h.row("worker-0", "")
	pane := h.pane("worker-0", key)
	h.restart()
	got, err := h.store.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}
	if got.PaneID != pane || got.State != api.SessionRunning {
		t.Fatalf("row has pane %q state %s, want %s running", got.PaneID, got.State, pane)
	}
	if want := h.tmux("display-message", "-p", "-t", pane, "#{pane_pid}"); strconv.Itoa(got.PID) != want {
		t.Errorf("row has pid %d, want %s", got.PID, want)
	}
}

// With tmux listed, no pane carrying the key and no unstamped marvel pane left
// over, nothing can be running for the row, so it goes and the role starts anew.
func TestARestartRemovesARowThatNeverGotAPane(t *testing.T) {
	h := newHalfStarted(t, "test-no-pane")
	key := h.row("worker-0", "")
	h.restart()
	if got, err := h.store.GetSession(key); err == nil {
		t.Errorf("the row still stands (%s, pane %q), want it removed", got.State, got.PaneID)
	}
}

// A pane made before stamping could be the row's, so nothing is removed.
func TestAnUnstampedPaneHoldsTheRow(t *testing.T) {
	h := newHalfStarted(t, "test-unstamped")
	key := h.row("worker-0", "")
	pane := h.pane("worker-0", "")
	h.restart()
	h.held(key)
	if !h.alive(pane) {
		t.Errorf("pane %s was killed", pane)
	}
}

func TestTwoPanesWithOneKeyHoldTheRow(t *testing.T) {
	h := newHalfStarted(t, "test-two-panes")
	key := h.row("worker-0", "")
	first, second := h.pane("worker-0", key), h.pane("worker-0", key)
	h.restart()
	h.held(key)
	if !h.alive(first) || !h.alive(second) {
		t.Errorf("a pane was killed: %s alive %v, %s alive %v", first, h.alive(first), second, h.alive(second))
	}
}

// A stamp is a claim: a pane another row records stays with that row.
func TestAStampedPaneRecordedByAnotherRowHoldsTheRow(t *testing.T) {
	h := newHalfStarted(t, "test-claimed")
	key := h.row("worker-0", "")
	pane := h.pane("worker-1", key)
	other := h.row("worker-1", pane)
	h.restart()
	h.held(key)
	got, err := h.store.GetSession(other)
	if err != nil || got.PaneID != pane {
		t.Errorf("the recording row lost its pane: %+v %v", got.PaneID, err)
	}
	if !h.alive(pane) {
		t.Errorf("pane %s was killed", pane)
	}
}
