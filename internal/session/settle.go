package session

import (
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/tmux"
)

// settleRowsWithoutPane settles every pending row that has no pane id, which a
// daemon leaves when it stops between storing a row and recording its pane.
// Such a row counts as alive, so nothing starts its seat again.
//
// One pane of this launch, by its mark or its window's name and with no mark
// naming another key or launch, that is the only key- or launch-window-matching
// pane, recorded by no other row, is taken over; other unkeyed panes do not
// block that match.
// The row is removed only when tmux listed, no pane carries the key, and no
// marvel pane without a key is left unrecorded in the workspace, since one made
// before keys could be the row's. Anything else holds the row and says why.
//
// A pane taken over is added to recordedByPane. The returned set names what the
// caller leaves running: the panes a held row points at, by id, and the tmux
// session, by name, of a pending row whose listing failed. Within a recorded
// workspace containing a pending row whose listing failed, --reclaim leaves
// unrecorded panes for that startup pass. This does not extend the hold to
// other workspaces or override unknown-workspace reclaim.
func (m *Manager) settleRowsWithoutPane(names []string, prefix, actor string, recordedByPane map[string]string) map[string]bool {
	var rows []api.Session
	for _, sess := range m.store.ListSessions() {
		if sess.State == api.SessionPending && sess.PaneID == "" &&
			strings.HasPrefix(tmuxSessionName(sess.Workspace), prefix) {
			rows = append(rows, sess)
		}
	}
	if len(rows) == 0 {
		return nil
	}

	panes := make(map[string][]tmux.PaneInfo)
	unlisted := make(map[string]error)
	for _, name := range names {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		listed, err := m.driver.ListPanes(name)
		if err != nil {
			unlisted[name] = err
			continue
		}
		panes[name] = listed
	}

	held := make(map[string]bool)
	for _, row := range rows {
		key, name := row.Key(), tmuxSessionName(row.Workspace)
		if err := unlisted[name]; err != nil {
			log.Printf("session %s: list panes %s: %v", key, name, err)
			// A later listing may answer; nothing unread here is killed on it.
			held[name] = true
			m.reportHeld(actor, row, "marvel could not list panes, so it cannot tell whether one is running for it")
			continue
		}
		// marked carry the row's key or its launch's window name; ours are this
		// launch's, and no mark on them names another key or launch. A key alone
		// can be an earlier launch's, since a name is handed out again.
		var marked, ours, unmarked []string
		foreign := map[string]bool{} // marked with another key
		for _, p := range panes[name] {
			born := row.LaunchID != "" && p.Window == row.LaunchID
			switch {
			case p.Stamp == key || born:
				marked = append(marked, p.ID)
				foreign[p.ID] = p.Stamp != "" && p.Stamp != key
				keyFits := p.Stamp == "" || p.Stamp == key
				launchFits := p.Launch == "" || p.Launch == row.LaunchID
				if (born && keyFits && launchFits) ||
					(p.Stamp == key && row.LaunchID != "" && p.Launch == row.LaunchID) {
					ours = append(ours, p.ID)
				}
			case p.Created && p.Stamp == "" && recordedByPane[p.ID] == "":
				unmarked = append(unmarked, p.ID)
			}
		}
		slices.Sort(marked)
		slices.Sort(unmarked)
		switch {
		case len(marked) == 1 && len(ours) == 1 && recordedByPane[marked[0]] == "":
			m.takeOver(actor, row, marked[0], recordedByPane, held)
		case len(marked) == 1 && recordedByPane[marked[0]] != "",
			len(ours) == 1 && recordedByPane[ours[0]] != "":
			note := ""
			for _, pane := range marked {
				if recordedByPane[pane] == "" {
					held[pane], note = true, reapNote
				}
			}
			owned := marked[0]
			if len(ours) == 1 {
				owned = ours[0]
			}
			m.reportHeld(actor, row, fmt.Sprintf(
				"pane %s matches its key or its launch's window name and session %s records it. "+
					"To free it, look at the pane first, then run `marvel delete session %s`%s",
				owned, recordedByPane[owned], key, note))
		case len(marked) > 0 || len(unmarked) > 0:
			candidates, why := marked, "match its key or its launch's window name"
			switch {
			case len(marked) == 0:
				candidates, why = unmarked, "carry no key, so any could be its own"
			case len(ours) == 0:
				candidates = append(slices.Clone(marked), unmarked...)
				why = "carry its key or its launch's window name but not this launch's marks, " +
					"or no key at all, so none is proven its own"
			}
			offered := candidates
			said := fmt.Sprintf("these panes %s: %s", why, strings.Join(candidates, ", "))
			if len(ours) == 1 {
				offered = ours
				others := slices.DeleteFunc(slices.Clone(marked), func(p string) bool { return p == ours[0] })
				said = fmt.Sprintf("pane %s is this launch's. The others (%s) carry its key or its launch's "+
					"window name and may be another seat's", ours[0], strings.Join(others, ", "))
			}
			unrecorded := false
			for _, pane := range candidates {
				if recordedByPane[pane] != "" {
					continue
				}
				held[pane], unrecorded = true, true
				if foreign[pane] {
					said += fmt.Sprintf(". Pane %s carries another seat's key, so no line kills it", pane)
				}
			}
			var kill []string
			for _, pane := range offered {
				if recordedByPane[pane] == "" && !foreign[pane] {
					kill = append(kill, "`"+killPaneCommand(pane)+"`")
				}
			}
			free := fmt.Sprintf("`marvel delete session %s`", key)
			switch len(kill) {
			case 0:
				free = "To free it, look at the pane first, then run " + free
			case 1:
				free = fmt.Sprintf("To free it, look at the pane first, then run %s and %s", kill[0], free)
			default:
				free = fmt.Sprintf("To free it, look at each pane first; at most one of them is this seat's, "+
					"so run only that one's line, leave the others, then run %s. The lines: %s",
					free, strings.Join(kill, ", "))
			}
			if unrecorded {
				free += reapNote
			}
			m.reportHeld(actor, row, said+". "+free)
		default:
			if err := m.dropSession(row, "session removed at start: no pane was recorded and none is running for it"); err != nil {
				log.Printf("session %s: remove row with no pane: %v", key, err)
				break
			}
			m.removedAtStart = append(m.removedAtStart, row)
		}
	}
	return held
}

// reapNote follows a report that leaves an unrecorded pane held.
const reapNote = ". `marvel reap` does not preserve this hold; it can kill unrecorded panes " +
	"carrying the created marker"

// paneMarker is a driver that can mark a pane by its id; *tmux.Driver is one.
type paneMarker interface {
	MarkPane(paneID, key, launch, home, title string) error
}

// takeOver records pane as the row's. The seat's launch stopped partway, so
// the person is told, and the resume journal is written as Create writes it.
func (m *Manager) takeOver(actor string, row api.Session, pane string, recordedByPane map[string]string, held map[string]bool) {
	key := row.Key()
	if err := m.store.UpdateSession(key, func(live *api.Session) error {
		live.PaneID = pane
		live.State = api.SessionRunning
		return nil
	}); err != nil {
		held[pane] = true
		m.reportHeld(actor, row, fmt.Sprintf("pane %s is its own, and that could not be stored: %v", pane, err))
		return
	}
	recordedByPane[pane] = key
	// A pane found by its window's name may lack its marks: set them now, and
	// give the window its title.
	if s, ok := m.driver.(paneMarker); ok {
		if err := s.MarkPane(pane, key, row.LaunchID, row.HarnessHome, row.Name); err != nil {
			log.Printf("session %s: %v", key, err)
		}
	}
	if rec, err := m.store.GetSession(key); err == nil {
		m.recordResume(&rec)
	}
	msg := fmt.Sprintf("took over pane %s for session %s: the daemon stopped in the middle of this launch, "+
		"so the seat may not have had its first prompt", pane, key)
	log.Printf("[%s]: %s", actor, msg)
	events.Emit(m.Events, events.Event{
		Kind:      events.KindReconcileAdopted,
		Severity:  events.SeverityWarning,
		Workspace: row.Workspace,
		Team:      row.Team,
		Role:      row.Role,
		Session:   key,
		Actor:     actor,
		Message:   msg,
	})
}

// paneHomes is the harness homes the panes of marvel's tmux sessions carry. No
// tmux server means no panes; an error means not every running seat's home is
// known.
func (m *Manager) paneHomes() ([]string, error) {
	if m.driver == nil {
		return nil, nil
	}
	names, err := m.driver.ListSessions()
	if err != nil {
		return nil, err
	}
	var homes []string
	for _, name := range names {
		if !strings.HasPrefix(name, marvelSessionPrefix) {
			continue
		}
		panes, err := m.driver.ListPanes(name)
		if err != nil {
			return nil, err
		}
		for _, p := range panes {
			switch {
			case p.Dead:
			case p.Stamp == "" && len(p.Window) == launchIDLen:
				// Named for a launch and never marked: nothing says its home.
				return nil, fmt.Errorf("pane %s in %s runs a launch that was never marked", p.ID, name)
			case p.Home != "":
				homes = append(homes, p.Home)
			case p.Stamp != "":
				// Marked with no home: the one its key is given is kept.
				homes = append(homes, m.harnessHomeFor(p.Stamp))
			}
		}
	}
	return homes, nil
}

// mayStillRun says why the seat of a row with no pane may be running, or "".
func (m *Manager) mayStillRun(row api.Session) string {
	if m.driver == nil {
		return ""
	}
	names, err := m.driver.ListSessions()
	if err != nil {
		return "panes could not be listed"
	}
	name := tmuxSessionName(row.Workspace)
	if !slices.Contains(names, name) {
		return ""
	}
	panes, err := m.driver.ListPanes(name)
	if err != nil {
		return "panes could not be listed"
	}
	for _, p := range panes {
		if !p.Dead && (p.Stamp == row.Key() || (row.LaunchID != "" && p.Window == row.LaunchID)) {
			return fmt.Sprintf("pane %s carries its key", p.ID)
		}
	}
	return ""
}

// RemovedAtStart is the rows with no pane that the last start removed. The boot
// decision reads them, since each shows its team was there.
func (m *Manager) RemovedAtStart() []api.Session {
	return slices.Clone(m.removedAtStart)
}

// reportHeld says a row with no pane is kept, and why.
func (m *Manager) reportHeld(actor string, row api.Session, why string) {
	msg := fmt.Sprintf("held session %s, pending with no pane; marvel removed nothing: %s", row.Key(), why)
	log.Printf("[%s]: %s", actor, msg)
	events.Emit(m.Events, events.Event{
		Kind:      events.KindReconcileLeft,
		Severity:  events.SeverityWarning,
		Workspace: row.Workspace,
		Team:      row.Team,
		Role:      row.Role,
		Session:   row.Key(),
		Actor:     actor,
		Message:   msg,
	})
}

// killPaneCommand is the line that kills a pane on the tmux server marvel uses.
func killPaneCommand(pane string) string {
	socket, err := tmux.SocketName()
	if err != nil || socket == "" {
		return "tmux kill-pane -t " + pane
	}
	return "tmux -L " + socket + " kill-pane -t " + pane
}
