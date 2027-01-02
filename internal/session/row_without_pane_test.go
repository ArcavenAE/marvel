package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/tmux"
)

// A daemon that stops between storing a session's row and recording its pane
// leaves a pending row with no pane id. It counts as alive, so nothing starts
// the seat again, and its pane, if one was made, is matched to nothing. The
// pane carries its row's key in paneSessionOption, which a restart reads.

const (
	paneSessionOption = "@marvel_session"
	paneLaunchOption  = "@marvel_launch"
	paneHomeOption    = "@marvel_home"
)

// launchOf is the launch id the helpers give a key's row and its pane.
func launchOf(key string) string { return "launch-" + key }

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
		State: api.SessionPending, PaneID: paneID, LaunchID: launchOf(h.ws + "/" + name),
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
		h.tmux("set-option", "-p", "-t", id, paneLaunchOption, launchOf(key))
	}
	return id
}

// restart runs the pass a daemon runs at its start, AdoptOrLeave unless
// another is given.
func (h *halfStarted) restart(pass ...func(*Manager) (int, int, error)) {
	h.t.Helper()
	run := (*Manager).AdoptOrLeave
	if len(pass) > 0 {
		run = pass[0]
	}
	if _, _, err := run(h.mgr); err != nil {
		h.t.Fatal(err)
	}
}

// startPasses are the passes of `marvel daemon` and `marvel daemon --reclaim`.
var startPasses = map[string]func(*Manager) (int, int, error){
	"leave":   (*Manager).AdoptOrLeave,
	"reclaim": (*Manager).AdoptOrReclaim,
}

// removed asserts the row is gone.
func (h *halfStarted) removed(key string) {
	h.t.Helper()
	if got, err := h.store.GetSession(key); err == nil {
		h.t.Errorf("the row still stands (%s, pane %q), want it removed", got.State, got.PaneID)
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

// said is what the warnings naming the row say.
func (h *halfStarted) said(key string) string {
	var out []string
	for _, ev := range h.ring.Snapshot(events.Filter{}, 0) {
		if ev.Session == key && ev.Severity == events.SeverityWarning {
			out = append(out, ev.Message)
		}
	}
	return strings.Join(out, "\n")
}

// killCommand is the line that kills a pane on the socket marvel uses.
func (h *halfStarted) killCommand(pane string) string {
	h.t.Helper()
	socket, err := tmux.SocketName()
	if err != nil {
		h.t.Fatal(err)
	}
	if socket == "" {
		return "tmux kill-pane -t " + pane
	}
	return "tmux -L " + socket + " kill-pane -t " + pane
}

// held asserts the row is still there with no pane, and that a warning names it.
func (h *halfStarted) held(key string) {
	h.t.Helper()
	got, err := h.store.GetSession(key)
	if err != nil {
		h.t.Fatalf("the row was removed, want it held: %v", err)
	}
	if got.PaneID != "" || got.State != api.SessionPending {
		h.t.Fatalf("the row has pane %q and state %s, want it held pending with none", got.PaneID, got.State)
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

// A tmux hook may open a window while marvel makes a seat's pane. Only the
// pane marvel made ever carries a mark: after an ordinary launch a reclaim
// leaves the hook's window alone, and after a daemon that stopped before it
// marked anything, the seat's own pane is the one taken over.
func TestOnlyThePaneMarvelMadeIsMarked(t *testing.T) {
	for name, stopped := range map[string]bool{"ordinary launch": false, "stopped before the marks": true} {
		t.Run(name, func(t *testing.T) {
			skipIfNoTmux(t)
			if stopped {
				refuseMarkingByPaneID(t)
			}
			h := newHalfStarted(t, "test-hooked-"+strconv.Itoa(len(name)))
			h.tmux("set-hook", "-t", "=marvel-"+h.ws+":", "after-new-window", "new-window -d -a -t '{end}' 'sleep 300'")
			before := h.paneIDs()
			sess := &api.Session{
				Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
				Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
			}
			if err := h.mgr.Create(sess); err != nil {
				t.Fatal(err)
			}
			var hooked []string
			for id := range h.paneIDs() {
				if !before[id] && id != sess.PaneID {
					hooked = append(hooked, id)
				}
			}
			if len(hooked) == 0 {
				t.Fatal("the hook opened no window")
			}
			if stopped {
				if err := h.store.UpdateSession(sess.Key(), func(s *api.Session) error {
					s.PaneID, s.State = "", api.SessionPending
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			h.restart((*Manager).AdoptOrReclaim)
			for _, id := range hooked {
				if marks := h.tmux("display-message", "-p", "-t", id, "#{@marvel_pane}#{"+paneSessionOption+"}#{"+paneLaunchOption+"}#{"+paneHomeOption+"}"); marks != "" {
					t.Errorf("pane %s, opened by a hook, carries %q", id, marks)
				}
				if !h.alive(id) {
					t.Errorf("pane %s, opened by a hook, was killed", id)
				}
			}
			if got, err := h.store.GetSession(sess.Key()); err != nil || got.PaneID != sess.PaneID {
				t.Errorf("row has pane %q (%v), want %s", got.PaneID, err, sess.PaneID)
			}
		})
	}
}

func (h *halfStarted) paneIDs() map[string]bool {
	h.t.Helper()
	panes, err := h.mgr.driver.ListPanes("marvel-" + h.ws)
	if err != nil {
		h.t.Fatal(err)
	}
	out := make(map[string]bool, len(panes))
	for _, p := range panes {
		out[p.ID] = true
	}
	return out
}

// refuseMarkingByPaneID puts a tmux on PATH that runs every call but one that
// sets an option on a pane by its id, as if the daemon had stopped before it.
func refuseMarkingByPaneID(t *testing.T) {
	t.Helper()
	real, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in *' set-option -p -t %'*) exit 1;; esac\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// reapWarning is what a report that names panes to kill says about reap.
const reapWarning = "`marvel reap` does not preserve this hold; it can kill unrecorded panes carrying the created marker"

type rowAtSpawn struct {
	TmuxDriver
	look func()
}

func (r rowAtSpawn) NewPaneAt(session, command, title, dir string, envs map[string]string, keep bool) (string, error) {
	r.look()
	return r.TmuxDriver.NewPaneAt(session, command, title, dir, envs, keep)
}

// A takeover has only the row to go on, so what the launch settled is on it
// before the pane exists.
func TestTheRowHoldsTheLaunchRecordBeforeItsPane(t *testing.T) {
	h := newHalfStarted(t, "test-record-first")
	sess := &api.Session{
		Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}
	var at api.Session
	real := h.mgr.driver
	h.mgr.driver = rowAtSpawn{real, func() {
		got, err := h.store.GetSession(sess.Key())
		if err != nil {
			t.Errorf("no row at spawn: %v", err)
		}
		at = got
	}}
	t.Cleanup(func() { h.mgr.driver = real })
	if err := h.mgr.Create(sess); err != nil {
		t.Fatal(err)
	}
	if at.BackendCredentialSource == "" || at.BackendCredentialSource != sess.BackendCredentialSource {
		t.Errorf("at spawn the row has credential source %q, want %q", at.BackendCredentialSource, sess.BackendCredentialSource)
	}
	if at.State != api.SessionPending || at.PaneID != "" {
		t.Errorf("at spawn the row is %s with pane %q, want pending with none", at.State, at.PaneID)
	}
}

func TestARestartTakesOverTheStampedPane(t *testing.T) {
	for name, pass := range startPasses {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-takeover-"+name)
			key := h.row("worker-0", "")
			pane := h.pane("worker-0", key)
			h.restart(pass)
			got, err := h.store.GetSession(key)
			if err != nil {
				t.Fatalf("the row is gone: %v", err)
			}
			if got.PaneID != pane || got.State != api.SessionRunning {
				t.Fatalf("row has pane %q state %s, want %s running", got.PaneID, got.State, pane)
			}
			if want := h.tmux("display-message", "-p", "-t", pane, "#{pane_pid}"); strconv.Itoa(got.PID) != want {
				t.Errorf("row has pid %d, want %s", got.PID, want)
			}
			// The start is saved beside the pid, as at any adoption.
			start, err := h.mgr.paneStart(got.PID)
			if err != nil {
				t.Fatal(err)
			}
			if got.PanePIDStart == "" || got.PanePIDStart != start {
				t.Errorf("row has pane start %q, want %q", got.PanePIDStart, start)
			}
			// A person has to know: the launch stopped partway through.
			told := h.said(key)
			for _, want := range []string{key, pane, "stopped in the middle of this launch", "first prompt"} {
				if !strings.Contains(told, want) {
					t.Errorf("the takeover event %q does not say %q", told, want)
				}
			}
			for _, ev := range h.ring.Snapshot(events.Filter{Kind: events.KindReconcileLeft}, 0) {
				if strings.Contains(ev.Message, pane) {
					t.Errorf("the pane taken over is also reported left: %s", ev.Message)
				}
			}
		})
	}
}

// With tmux listed, no pane carrying the key and no unstamped marvel pane left
// over, nothing can be running for the row, so it goes and the role starts anew.
func TestARestartRemovesARowThatNeverGotAPane(t *testing.T) {
	for name, around := range map[string]func(*halfStarted){
		"nothing else": func(*halfStarted) {},
		// Every pane is unstamped on the first start after the upgrade.
		"a recorded unstamped pane": func(h *halfStarted) { h.row("worker-1", h.pane("worker-1", "")) },
		"an unrecorded pane stamped for another": func(h *halfStarted) {
			h.pane("worker-9", h.ws+"/worker-9")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-no-pane-"+strconv.Itoa(len(name)))
			key := h.row("worker-0", "")
			around(h)
			h.restart()
			h.removed(key)
		})
	}
}

// After a host restart there is no tmux session at all. The listing succeeds
// and holds no pane, so the row goes too.
func TestARestartRemovesTheRowWhenItsTmuxSessionIsGone(t *testing.T) {
	h := newHalfStarted(t, "test-no-session")
	key := h.row("worker-0", "")
	if err := h.mgr.driver.KillSession("marvel-" + h.ws); err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.removed(key)
}

type unlistable struct{ TmuxDriver }

func (unlistable) ListPanes(string) ([]tmux.PaneInfo, error) {
	return nil, errors.New("list-panes: refused by the test")
}

// A listing that failed says nothing about what is running.
func TestAFailedPaneListingHoldsTheRow(t *testing.T) {
	h := newHalfStarted(t, "test-unlistable")
	key := h.row("worker-0", "")
	real := h.mgr.driver
	h.mgr.driver = unlistable{real}
	t.Cleanup(func() { h.mgr.driver = real })
	h.restart()
	h.held(key)
	// With no pane known, neither killing one nor freeing the row is safe yet.
	all := h.said(key)
	if !strings.Contains(all, "could not list panes") {
		t.Errorf("the report %q does not say the panes could not be listed", all)
	}
	for _, never := range []string{"kill-pane", "delete session"} {
		if strings.Contains(all, never) {
			t.Errorf("the report %q offers %q with no pane listed", all, never)
		}
	}
}

type unlistableOnce struct {
	TmuxDriver
	failed *bool
}

func (u unlistableOnce) ListPanes(name string) ([]tmux.PaneInfo, error) {
	if !*u.failed {
		*u.failed = true
		return nil, errors.New("list-panes: refused once by the test")
	}
	return u.TmuxDriver.ListPanes(name)
}

// A listing that failed and then answered does not let --reclaim kill a pane
// that could be the held row's.
func TestAListingThatFailedOnceKillsNothing(t *testing.T) {
	h := newHalfStarted(t, "test-unlistable-once")
	key := h.row("worker-0", "")
	pane := h.pane("worker-0", "")
	real := h.mgr.driver
	h.mgr.driver = unlistableOnce{real, new(bool)}
	t.Cleanup(func() { h.mgr.driver = real })
	h.restart((*Manager).AdoptOrReclaim)
	h.held(key)
	if !h.alive(pane) {
		t.Errorf("pane %s was killed", pane)
	}
}

// A pane made before stamping could be the row's, so nothing is removed.
func TestAnUnstampedPaneHoldsTheRow(t *testing.T) {
	for name, pass := range startPasses {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-unstamped-"+name)
			key := h.row("worker-0", "")
			pane := h.pane("worker-0", "")
			h.restart(pass)
			h.held(key)
			if !h.alive(pane) {
				t.Errorf("pane %s was killed", pane)
			}
		})
	}
}

func TestTwoPanesWithOneKeyHoldTheRow(t *testing.T) {
	for name, pass := range startPasses {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-two-panes-"+name)
			key := h.row("worker-0", "")
			first, second := h.pane("worker-0", key), h.pane("worker-0", key)
			h.restart(pass)
			h.held(key)
			// Killing only one would leave the other beside the seat that starts.
			all := h.said(key)
			for _, want := range []string{h.killCommand(first), h.killCommand(second), "marvel delete session " + key, reapWarning} {
				if !strings.Contains(all, want) {
					t.Errorf("the report %q does not say %q", all, want)
				}
			}
			if !h.alive(first) || !h.alive(second) {
				t.Errorf("a pane was killed: %s alive %v, %s alive %v", first, h.alive(first), second, h.alive(second))
			}
		})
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
	all := h.said(key)
	for _, want := range []string{key, "marvel delete session " + key} {
		if !strings.Contains(all, want) {
			t.Errorf("the report %q does not say %q", all, want)
		}
	}
	if strings.Contains(all, "kill-pane") {
		t.Errorf("the report %q offers to kill the pane of %s", all, other)
	}
	// No unrecorded pane is held here, so reap has nothing of the hold to kill.
	if strings.Contains(all, "marvel reap") {
		t.Errorf("the report %q warns of reap with no unrecorded pane held", all)
	}
	got, err := h.store.GetSession(other)
	if err != nil || got.PaneID != pane {
		t.Errorf("the recording row lost its pane: %+v %v", got.PaneID, err)
	}
	if !h.alive(pane) {
		t.Errorf("pane %s was killed", pane)
	}
}

// Control: a row that ended has no pane id either, and is no business of this.
// Settling one would free a finished run to start again.
func TestARestartLeavesAnEndedRowWithNoPane(t *testing.T) {
	for _, state := range []api.SessionState{api.SessionCrashed, api.SessionSucceeded, api.SessionFailed} {
		t.Run(string(state), func(t *testing.T) {
			h := newHalfStarted(t, "test-ended-"+string(state))
			key := h.row("worker-0", "")
			if err := h.store.UpdateSession(key, func(s *api.Session) error { s.State = state; return nil }); err != nil {
				t.Fatal(err)
			}
			h.restart()
			got, err := h.store.GetSession(key)
			if err != nil || got.State != state || got.PaneID != "" {
				t.Errorf("row %+v (%v), want it left %s with no pane", got.State, err, state)
			}
		})
	}
}

// Control: `marvel reap` runs AdoptOrKill on a live daemon, where a pending row
// with no pane is a launch in flight.
func TestAReapLeavesAPendingRowWithNoPane(t *testing.T) {
	h := newHalfStarted(t, "test-reap")
	key := h.row("worker-0", "")
	h.restart((*Manager).AdoptOrKill)
	got, err := h.store.GetSession(key)
	if err != nil || got.State != api.SessionPending || got.PaneID != "" {
		t.Errorf("row %+v (%v), want it still pending with no pane", got.State, err)
	}
}

// A held row has a way out on a live daemon: the report says to look at the
// pane first, and names the row, the command that kills the pane on the socket
// marvel uses, and the command that frees the row. The next start settles the
// row too, once the pane is gone.
func TestAHeldRowSettlesOnceThePersonRemovesItsPane(t *testing.T) {
	h := newHalfStarted(t, "test-way-out")
	key := h.row("worker-0", "")
	pane := h.pane("worker-0", "")
	h.restart()
	h.held(key)
	all := h.said(key)
	for _, want := range []string{"look at the pane first", key, h.killCommand(pane), "marvel delete session " + key, reapWarning} {
		if !strings.Contains(all, want) {
			t.Errorf("the report %q does not say %q", all, want)
		}
	}
	h.tmux("kill-pane", "-t", pane)
	h.restart()
	h.removed(key)
}

// A key names a seat, not one launch: nextIndex hands a name out again once its
// row is gone, and a marked pane can outlive its row. Only a pane carrying this
// launch's id is taken over.
func TestAnotherLaunchsPaneIsNotTakenOver(t *testing.T) {
	for name, set := range map[string]func(h *halfStarted, key, pane string){
		"an earlier launch's id": func(h *halfStarted, _, pane string) {
			h.tmux("set-option", "-p", "-t", pane, paneLaunchOption, "an-earlier-launch")
		},
		"no launch id on the pane": func(h *halfStarted, _, pane string) {
			h.tmux("set-option", "-p", "-u", "-t", pane, paneLaunchOption)
		},
		// A row stored before rows had launch ids.
		"no launch id on the row": func(h *halfStarted, key, _ string) {
			if err := h.store.UpdateSession(key, func(s *api.Session) error { s.LaunchID = ""; return nil }); err != nil {
				h.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-launch-"+strconv.Itoa(len(name)))
			key := h.row("worker-0", "")
			pane := h.pane("worker-0", key)
			set(h, key, pane)
			h.restart((*Manager).AdoptOrReclaim)
			h.held(key)
			if !h.alive(pane) {
				t.Errorf("pane %s was killed", pane)
			}
			if all := h.said(key); !strings.Contains(all, pane) {
				t.Errorf("the report %q does not name pane %s", all, pane)
			}
		})
	}
}

func TestCreateGivesEachLaunchItsOwnID(t *testing.T) {
	h := newHalfStarted(t, "test-launch-id")
	var ids []string
	for range 2 {
		sess := &api.Session{
			Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
			Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
		}
		if err := h.mgr.Create(sess); err != nil {
			t.Fatal(err)
		}
		row, err := h.store.GetSession(sess.Key())
		if err != nil {
			t.Fatal(err)
		}
		if got := h.tmux("display-message", "-p", "-t", sess.PaneID, "#{"+paneLaunchOption+"}"); row.LaunchID == "" || got != row.LaunchID {
			t.Errorf("pane carries launch %q, row has %q", got, row.LaunchID)
		}
		ids = append(ids, row.LaunchID)
		if err := h.mgr.Delete(sess.Key()); err != nil {
			t.Fatal(err)
		}
	}
	if ids[0] == ids[1] {
		t.Errorf("two launches of one key share the id %q", ids[0])
	}
}

// At most one of several unmarked panes is the held row's seat, and the rest
// may be live seats.
func TestTwoUnmarkedPanesAreNotBothOfferedForKilling(t *testing.T) {
	h := newHalfStarted(t, "test-two-unmarked")
	key := h.row("worker-0", "")
	h.pane("worker-0", "")
	h.pane("worker-1", "")
	h.restart()
	h.held(key)
	all := h.said(key)
	for _, want := range []string{"at most one of them is this seat's", "leave the others"} {
		if !strings.Contains(all, want) {
			t.Errorf("the report %q does not say %q", all, want)
		}
	}
}

// A pane made with no home on its row could lose that home while it runs, so
// no pane is made when the launch record cannot be stored.
func TestNoPaneWhenTheLaunchRecordCannotBeStored(t *testing.T) {
	h := newHalfStarted(t, "test-unstored")
	sess := &api.Session{
		Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}
	h.mgr.SpawnGate = func() string {
		if err := h.store.DeleteSession(sess.Key()); err != nil {
			t.Error(err)
		}
		return ""
	}
	if err := h.mgr.Create(sess); err == nil {
		t.Error("Create succeeded with no row to store the launch on")
	}
	panes, err := h.mgr.driver.ListPanes("marvel-" + h.ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range panes {
		if p.Created {
			t.Errorf("pane %s was made", p.ID)
		}
	}
}

// Deleting a held row, as a scale-down does, must not take the home of a seat
// that still runs, and neither must a later home sweep.
func TestDeletingAHeldRowKeepsARunningSeatsHome(t *testing.T) {
	for name, c := range map[string]struct{ pane, unlisted, kept bool }{
		"its pane runs":    {pane: true, kept: true},
		"panes not listed": {unlisted: true, kept: true},
		"control: nothing": {},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-home-"+strconv.Itoa(len(name)))
			base := t.TempDir()
			if err := os.Chmod(base, 0o700); err != nil {
				t.Fatal(err)
			}
			h.mgr.HarnessHomeDir = base
			home := filepath.Join(base, "0123456789ab")
			if err := os.Mkdir(home, 0o700); err != nil {
				t.Fatal(err)
			}
			key := h.row("worker-0", "")
			if err := h.store.UpdateSession(key, func(s *api.Session) error { s.HarnessHome = home; return nil }); err != nil {
				t.Fatal(err)
			}
			if c.pane {
				pane := h.pane("worker-0", key)
				h.tmux("set-option", "-p", "-t", pane, paneHomeOption, home)
			}
			if c.unlisted {
				real := h.mgr.driver
				h.mgr.driver = unlistable{real}
				t.Cleanup(func() { h.mgr.driver = real })
			}
			if err := h.mgr.DeleteAndReap(key); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(home)
			if kept := err == nil; kept != c.kept {
				t.Fatalf("home kept %v, want %v", kept, c.kept)
			}
			if !c.kept {
				return
			}
			if all := h.said(key); !strings.Contains(all, "kept its harness home") {
				t.Errorf("the report %q does not say the home was kept", all)
			}
			h.mgr.SweepHomes(true)
			if _, err := os.Stat(home); err != nil {
				t.Errorf("a sweep removed the home: %v", err)
			}
		})
	}
}

// Before launch ids neither the row nor the pane has one. Two empty ids are not
// a match: they say nothing about which launch made the pane.
func TestTwoMissingLaunchIDsAreNotAMatch(t *testing.T) {
	h := newHalfStarted(t, "test-no-ids")
	key := h.row("worker-0", "")
	if err := h.store.UpdateSession(key, func(s *api.Session) error { s.LaunchID = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	pane := h.pane("worker-0", key)
	h.tmux("set-option", "-p", "-u", "-t", pane, paneLaunchOption)
	h.restart()
	h.held(key)
	if !h.alive(pane) {
		t.Errorf("pane %s was killed", pane)
	}
}

// The row retains its launch ID when the post-spawn write fails. In the hooked
// case, a hook opens a separate window and the created pane receives marks by
// its ID. The plain case also checks takeover after restart.
func TestARowHasItsLaunchIDBeforeItsPane(t *testing.T) {
	for name, hooked := range map[string]bool{"plain": false, "hooked": true} {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-id-first-"+name)
			if hooked {
				h.tmux("set-hook", "-t", "=marvel-"+h.ws+":", "after-new-window", "new-window -d -a -t '{end}' 'sleep 300'")
			}
			before := map[string]bool{}
			panes, err := h.mgr.driver.ListPanes("marvel-" + h.ws)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range panes {
				before[p.ID] = true
			}
			driver, made := h.mgr.driver, ""
			h.store.SessionUpdateFault = func() error {
				now, err := driver.ListPanes("marvel-" + h.ws)
				if err != nil {
					return err
				}
				for _, p := range now {
					if !before[p.ID] && p.Title == "worker-0" {
						made = p.ID
						return errors.New("the daemon stops here")
					}
				}
				return nil
			}
			t.Cleanup(func() { h.store.SessionUpdateFault = nil })
			sess := &api.Session{
				Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
				Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
			}
			if err := h.mgr.Create(sess); err == nil || made == "" {
				t.Fatalf("Create gave %v with pane %q, want a stop once the pane is made", err, made)
			}
			h.store.SessionUpdateFault = nil
			row, err := h.store.GetSession(sess.Key())
			if err != nil {
				t.Fatal(err)
			}
			if got := h.tmux("display-message", "-p", "-t", made, "#{"+paneLaunchOption+"}"); row.LaunchID == "" || got != row.LaunchID {
				t.Errorf("pane %s carries launch %q, the row stored before it has %q", made, got, row.LaunchID)
			}
			if hooked {
				return
			}
			h.restart()
			if got, err := h.store.GetSession(sess.Key()); err != nil || got.PaneID != made {
				t.Errorf("the restart left the row with pane %q (%v), want %s", got.PaneID, err, made)
			}
		})
	}
}

// The row can still be there when the write fails: a full disk, not a delete.
func TestNoPaneWhenTheStoreRefusesTheLaunchRecord(t *testing.T) {
	full := func() error { return errors.New("the disk is full") }
	for name, set := range map[string]func(s *api.Store, f func() error){
		"refused":    func(s *api.Store, f func() error) { s.SessionUpdateFault = f },
		"not stored": func(s *api.Store, f func() error) { s.SessionPersistFault = f },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-full-"+strconv.Itoa(len(name)))
			t.Cleanup(func() { set(h.store, nil) })
			h.mgr.SpawnGate = func() string { set(h.store, full); return "" }
			sess := &api.Session{
				Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
				Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
			}
			if err := h.mgr.Create(sess); err == nil {
				t.Error("Create succeeded with its launch record not stored")
			}
			set(h.store, nil)
			panes, err := h.mgr.driver.ListPanes("marvel-" + h.ws)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range panes {
				if p.Created {
					t.Errorf("pane %s was made", p.ID)
				}
			}
			// No pane follows, so a row left here would hold the seat's place.
			h.removed(sess.Key())
		})
	}
}

// homeFor makes the home marvel gives the key, and stores it on the key's row.
func (h *halfStarted) homeFor(key string) string {
	h.t.Helper()
	base := h.t.TempDir()
	if err := os.Chmod(base, 0o700); err != nil {
		h.t.Fatal(err)
	}
	h.mgr.HarnessHomeDir = base
	home := h.mgr.harnessHomeFor(key)
	if err := os.Mkdir(home, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := h.store.UpdateSession(key, func(s *api.Session) error { s.HarnessHome = home; return nil }); err != nil {
		h.t.Fatal(err)
	}
	return home
}

// The pane of an earlier marvel, or one whose home mark failed, carries its key
// and no home. Its seat runs in that home all the same.
func TestDeletingAHeldRowKeepsTheHomeOfAPaneThatNamesNone(t *testing.T) {
	h := newHalfStarted(t, "test-home-unnamed")
	key := h.row("worker-0", "")
	home := h.homeFor(key)
	pane := h.pane("worker-0", key)
	if err := h.mgr.DeleteAndReap(key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("the delete removed the home of pane %s, which runs: %v", pane, err)
	}
	h.mgr.SweepHomes(true)
	if _, err := os.Stat(home); err != nil {
		t.Errorf("a sweep removed the home of pane %s, which runs: %v", pane, err)
	}
}

// A pane that ended runs nothing, so it keeps no home once its row is gone.
func TestADeadPaneDoesNotKeepAHome(t *testing.T) {
	h := newHalfStarted(t, "test-home-dead")
	key := h.row("worker-0", "")
	home := h.homeFor(key)
	pane, err := h.mgr.driver.NewPaneAt("marvel-"+h.ws, "true", "worker-0", "", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	h.tmux("set-option", "-p", "-t", pane, paneSessionOption, key)
	h.tmux("set-option", "-p", "-t", pane, paneLaunchOption, launchOf(key))
	h.tmux("set-option", "-p", "-t", pane, paneHomeOption, home)
	for i := 0; h.tmux("display-message", "-p", "-t", pane, "#{pane_dead}") != "1"; i++ {
		if i == 100 {
			t.Fatal("the pane did not end")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := h.mgr.DeleteAndReap(key); err != nil {
		t.Fatal(err)
	}
	h.mgr.SweepHomes(true)
	if _, err := os.Stat(home); err == nil {
		t.Errorf("the home is kept for pane %s, which ended", pane)
	}
}

// No tmux server, or none of the workspace's session, is an answer: no pane
// runs there, so nothing holds a home.
func TestNoServerAndNoTmuxSessionKeepNoHome(t *testing.T) {
	for _, name := range []string{"server", "session"} {
		t.Run(name, func(t *testing.T) {
			if name == "server" {
				skipIfNoTmux(t)
				t.Setenv(tmux.SocketEnv, "marvel-test-absent-"+strconv.Itoa(os.Getpid()))
			}
			store := api.NewStore()
			mgr, ring := newTmuxManager(t, store)
			h := &halfStarted{t: t, ws: "test-gone-" + name, store: store, mgr: mgr, ring: ring}
			if err := store.CreateWorkspace(&api.Workspace{Name: h.ws}); err != nil {
				t.Fatal(err)
			}
			key := h.row("worker-0", "")
			home := h.homeFor(key)
			unused := filepath.Join(filepath.Dir(home), "0123456789ab")
			if err := os.Mkdir(unused, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := mgr.DeleteAndReap(key); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(home); err == nil {
				t.Error("the delete kept a home no pane can be using")
			}
			mgr.SweepHomes(true)
			if _, err := os.Stat(unused); err == nil {
				t.Error("the sweep kept a home no pane can be using")
			}
		})
	}
}

// The mark the home checks read is one a launch really sets.
func TestCreatePutsTheHomeOnThePane(t *testing.T) {
	// No t.Parallel: startingManager sets CODEX_HOME for the process.
	skipIfNoTmux(t)
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatal(err)
	}
	mgr, sess := startingManager(t, driver)
	t.Cleanup(func() { _ = mgr.CleanupWorkspace(sess.Workspace) })
	if err := mgr.Create(sess); err != nil {
		t.Fatal(err)
	}
	h := &halfStarted{t: t, ws: sess.Workspace, mgr: mgr}
	if got := h.tmux("display-message", "-p", "-t", sess.PaneID, "#{"+paneHomeOption+"}"); sess.HarnessHome == "" || got != sess.HarnessHome {
		t.Errorf("pane %s carries home %q, want %q", sess.PaneID, got, sess.HarnessHome)
	}
}

// A pane's title is text anyone can set. Whatever it holds, the listing still
// says which pane is whose.
func TestAPaneTitleDoesNotHideItsPane(t *testing.T) {
	const title = "a\tb\nc\td"
	t.Run("marked", func(t *testing.T) {
		h := newHalfStarted(t, "test-title-marked")
		key := h.row("worker-0", "")
		pane := h.pane("worker-0", key)
		h.tmux("select-pane", "-t", pane, "-T", title)
		h.restart()
		if got, err := h.store.GetSession(key); err != nil || got.PaneID != pane {
			t.Errorf("row has pane %q (%v), want %s", got.PaneID, err, pane)
		}
	})
	t.Run("unmarked", func(t *testing.T) {
		h := newHalfStarted(t, "test-title-unmarked")
		key := h.row("worker-0", "")
		pane := h.pane("worker-0", "")
		h.tmux("select-pane", "-t", pane, "-T", title)
		h.restart()
		h.held(key)
	})
}

// A store on disk whose write fails is left with no pane and nothing that
// claims one, and reads the same after it is reopened.
func TestAFailedWriteOnDiskMakesNoPane(t *testing.T) {
	h := newHalfStarted(t, "test-disk")
	path := filepath.Join(t.TempDir(), "state.bolt")
	if err := h.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	h.mgr.SpawnGate = func() string {
		h.store.SessionPersistFault = func() error { return errors.New("the disk is full") }
		return ""
	}
	sess := &api.Session{
		Name: "worker-0", Workspace: h.ws, Team: "squad", Role: "worker",
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}},
	}
	if err := h.mgr.Create(sess); err == nil {
		t.Error("Create succeeded with its launch record not stored")
	}
	h.store.SessionPersistFault = nil
	panes, err := h.mgr.driver.ListPanes("marvel-" + h.ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range panes {
		if p.Created {
			t.Errorf("pane %s was made", p.ID)
		}
	}
	if err := h.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	again := api.NewStore()
	if err := again.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.CloseBolt() })
	if got, err := again.GetSession(sess.Key()); err == nil && (got.PaneID != "" || got.State != api.SessionPending) {
		t.Errorf("the reopened row is %s with pane %q", got.State, got.PaneID)
	}
}

// A window named for a launch was made by that launch, whether or not its
// marks were ever set. One such pane is taken over, and then marked and given
// its title back; two are not chosen between.
func TestAPaneNamedForItsLaunch(t *testing.T) {
	const launch = "0123456789abcdef0123456789abcdef"
	named := func(h *halfStarted) (key, pane string) {
		h.t.Helper()
		key = h.row("worker-0", "")
		if err := h.store.UpdateSession(key, func(s *api.Session) error { s.LaunchID = launch; return nil }); err != nil {
			h.t.Fatal(err)
		}
		pane = h.pane(launch, "")
		h.tmux("set-option", "-p", "-u", "-t", pane, "@marvel_pane")
		return key, pane
	}
	t.Run("one", func(t *testing.T) {
		h := newHalfStarted(t, "test-named-one")
		key, pane := named(h)
		h.restart()
		if got, err := h.store.GetSession(key); err != nil || got.PaneID != pane {
			t.Fatalf("row has pane %q (%v), want %s", got.PaneID, err, pane)
		}
		got := h.tmux("display-message", "-p", "-t", pane, "#{@marvel_pane} #{"+paneSessionOption+"} #{"+paneLaunchOption+"} #{window_name}")
		if want := "1 " + key + " " + launch + " worker-0"; got != want {
			t.Errorf("after the takeover the pane reads %q, want %q", got, want)
		}
	})
	t.Run("two in the window", func(t *testing.T) {
		h := newHalfStarted(t, "test-named-two")
		key, pane := named(h)
		h.tmux("split-window", "-d", "-t", pane, "sleep 300")
		h.restart((*Manager).AdoptOrReclaim)
		h.held(key)
		if !h.alive(pane) {
			t.Errorf("pane %s was killed", pane)
		}
	})
}

// A live pane with no session mark, in a window named for a launch, is a seat
// whose home is not known: no row may be left to say, so every home is kept.
func TestAnUnmarkedLaunchPaneKeepsEveryHome(t *testing.T) {
	for name, c := range map[string]struct {
		window string
		kept   bool
	}{
		"a launch id":          {"0123456789abcdef0123456789abcdef", true},
		"control: shorter hex": {"cafe", false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-unknown-home-"+strconv.Itoa(len(c.window)))
			key := h.row("worker-0", "")
			if err := h.store.UpdateSession(key, func(s *api.Session) error { s.LaunchID = c.window; return nil }); err != nil {
				t.Fatal(err)
			}
			home := h.homeFor(key)
			pane := h.pane(c.window, "")
			h.tmux("set-option", "-p", "-u", "-t", pane, "@marvel_pane")
			if err := h.mgr.DeleteAndReap(key); err != nil {
				t.Fatal(err)
			}
			got := h.mgr.SweepHomes(true)
			_, err := os.Stat(home)
			if kept := err == nil; kept != c.kept {
				t.Fatalf("home kept %v, want %v", kept, c.kept)
			}
			if notes := strings.Join(got.Notes, "\n"); c.kept && !strings.Contains(notes, pane) {
				t.Errorf("the sweep notes %q do not name pane %s", notes, pane)
			}
		})
	}
}

// A window's name says which launch made the window. A mark on the pane that
// names another key or another launch outweighs it: the row is held and the
// pane's marks are left as they are.
func TestAContradictingMarkOutweighsTheWindowName(t *testing.T) {
	const launch = "0123456789abcdef0123456789abcdef"
	for name, c := range map[string]struct {
		key, launch string // marks on the pane; "" for the row's own key
		taken       bool
	}{
		"another key":    {key: "elsewhere/worker-9", launch: launch},
		"another launch": {launch: "an-earlier-launch"},
		"control: empty": {taken: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-mark-"+strconv.Itoa(len(name)))
			key := h.row("worker-0", "")
			if err := h.store.UpdateSession(key, func(s *api.Session) error { s.LaunchID = launch; return nil }); err != nil {
				t.Fatal(err)
			}
			pane := h.pane(launch, "")
			mark := c.key
			if mark == "" && !c.taken {
				mark = key
			}
			if !c.taken {
				h.tmux("set-option", "-p", "-t", pane, paneSessionOption, mark)
				h.tmux("set-option", "-p", "-t", pane, paneLaunchOption, c.launch)
			}
			h.restart((*Manager).AdoptOrReclaim)
			if c.taken {
				if got, err := h.store.GetSession(key); err != nil || got.PaneID != pane {
					t.Fatalf("row has pane %q (%v), want %s", got.PaneID, err, pane)
				}
				return
			}
			h.held(key)
			got := h.tmux("display-message", "-p", "-t", pane, "#{"+paneSessionOption+"} #{"+paneLaunchOption+"}")
			if want := mark + " " + c.launch; got != want {
				t.Errorf("the pane was marked again: it reads %q, want %q", got, want)
			}
		})
	}
}

// Of several panes carrying a row's key, one of this launch is the one to look
// at. The others may be another seat's, so no kill line is offered for them.
func TestOnlyThisLaunchsPaneIsOfferedForKilling(t *testing.T) {
	for name, pass := range startPasses {
		t.Run(name, func(t *testing.T) {
			h := newHalfStarted(t, "test-one-ours-"+name)
			key := h.row("worker-0", "")
			ours, other := h.pane("worker-0", key), h.pane("worker-0", key)
			h.tmux("set-option", "-p", "-t", other, paneLaunchOption, "an-earlier-launch")
			h.restart(pass)
			h.held(key)
			all := h.said(key)
			for _, want := range []string{h.killCommand(ours), other, "may be another seat's", "marvel delete session " + key, reapWarning} {
				if !strings.Contains(all, want) {
					t.Errorf("the report %q does not say %q", all, want)
				}
			}
			if strings.Contains(all, h.killCommand(other)) {
				t.Errorf("the report %q offers to kill pane %s", all, other)
			}
			if !h.alive(ours) || !h.alive(other) {
				t.Errorf("a pane was killed: %s alive %v, %s alive %v", ours, h.alive(ours), other, h.alive(other))
			}
		})
	}
}

// launched stores a pending row under a launch id shaped like a real one.
func (h *halfStarted) launched(name, launch string) string {
	h.t.Helper()
	key := h.row(name, "")
	if err := h.store.UpdateSession(key, func(s *api.Session) error { s.LaunchID = launch; return nil }); err != nil {
		h.t.Fatal(err)
	}
	return key
}

// reports asserts what the held row's report says and does not say.
func (h *halfStarted) reports(key string, says, not []string) {
	h.t.Helper()
	h.held(key)
	all := h.said(key)
	for _, want := range says {
		if !strings.Contains(all, want) {
			h.t.Errorf("the report %q does not say %q", all, want)
		}
	}
	for _, unwanted := range not {
		if strings.Contains(all, unwanted) {
			h.t.Errorf("the report %q says %q", all, unwanted)
		}
	}
}

// A pane in the launch's window that is marked with another key is another
// seat's: it is held and named, and no line to kill it is offered.
func TestAPaneWithAnotherKeyGetsNoKillLine(t *testing.T) {
	const launch = "0123456789abcdef0123456789abcdef"
	h := newHalfStarted(t, "test-foreign-key")
	key := h.launched("worker-0", launch)
	pane := h.pane(launch, "")
	h.tmux("set-option", "-p", "-t", pane, paneSessionOption, "elsewhere/worker-9")
	h.restart((*Manager).AdoptOrReclaim)
	h.reports(key, []string{pane, "carries another seat's key", "marvel delete session " + key},
		[]string{h.killCommand(pane)})
	if !h.alive(pane) {
		t.Errorf("pane %s was killed", pane)
	}
}

// Where another row records this launch's pane, that row is named and no pane
// is offered for killing.
func TestThisLaunchsRecordedPaneOffersNoKill(t *testing.T) {
	h := newHalfStarted(t, "test-ours-recorded")
	key := h.row("worker-0", "")
	ours, other := h.pane("worker-0", key), h.pane("worker-0", key)
	h.tmux("set-option", "-p", "-t", other, paneLaunchOption, "an-earlier-launch")
	recorder := h.row("worker-1", ours)
	h.restart((*Manager).AdoptOrReclaim)
	h.reports(key, []string{ours, recorder, "marvel delete session " + key, reapWarning}, []string{"kill-pane"})
	if !h.alive(ours) || !h.alive(other) {
		t.Errorf("a pane was killed: %s alive %v, %s alive %v", ours, h.alive(ours), other, h.alive(other))
	}
}

// Of several panes of one launch at most one is the seat's, so the report says
// to run only that one's line.
func TestTwoPanesOfOneLaunchAreNotBothOfferedForKilling(t *testing.T) {
	h := newHalfStarted(t, "test-two-ours")
	key := h.row("worker-0", "")
	h.pane("worker-0", key)
	h.pane("worker-0", key)
	h.restart()
	h.reports(key, []string{"at most one of them is this seat's", "leave the others"}, nil)
}

// `marvel reap` kills neither a recorded pane nor one without the created mark,
// so the report does not say it kills the panes it names.
func TestTheReapSentenceClaimsOnlyWhatReapDoes(t *testing.T) {
	t.Run("another pane is recorded", func(t *testing.T) {
		h := newHalfStarted(t, "test-reap-recorded")
		key := h.row("worker-0", "")
		h.pane("worker-0", key)
		other := h.pane("worker-1", key)
		h.tmux("set-option", "-p", "-t", other, paneLaunchOption, "an-earlier-launch")
		h.row("worker-1", other)
		h.restart()
		h.reports(key, []string{reapWarning}, []string{"kills these panes"})
	})
	t.Run("a pane without the created mark", func(t *testing.T) {
		const launch = "0123456789abcdef0123456789abcdef"
		h := newHalfStarted(t, "test-reap-uncreated")
		key := h.launched("worker-0", launch)
		pane := h.pane(launch, "")
		h.tmux("set-option", "-p", "-u", "-t", pane, "@marvel_pane")
		h.tmux("set-option", "-p", "-t", pane, paneLaunchOption, "an-earlier-launch")
		h.restart()
		h.reports(key, []string{reapWarning}, []string{"kills these panes"})
	})
}
