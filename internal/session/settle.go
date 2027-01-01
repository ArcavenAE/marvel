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
// One pane carrying the row's key, and recorded by no other row, is taken over.
// The row is removed only when tmux listed, no pane carries the key, and no
// marvel pane without a key is left unrecorded in the workspace, since one made
// before keys could be the row's. Anything else holds the row and says why.
//
// A pane taken over is added to recordedByPane. The returned set names what the
// caller leaves running: the panes a held row points at, by id, and any tmux
// session whose panes could not be listed, by name.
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
		var marked, unmarked []string
		for _, p := range panes[name] {
			switch {
			case p.Stamp == key:
				marked = append(marked, p.ID)
			case p.Created && p.Stamp == "" && recordedByPane[p.ID] == "":
				unmarked = append(unmarked, p.ID)
			}
		}
		slices.Sort(marked)
		slices.Sort(unmarked)
		switch {
		case len(marked) == 1 && recordedByPane[marked[0]] == "":
			pane := marked[0]
			if err := m.store.UpdateSession(key, func(live *api.Session) error {
				live.PaneID = pane
				live.State = api.SessionRunning
				return nil
			}); err != nil {
				log.Printf("session %s: take over pane %s: %v", key, pane, err)
				held[pane] = true
				continue
			}
			recordedByPane[pane] = key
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
		case len(marked) == 1:
			m.reportHeld(actor, row, fmt.Sprintf(
				"pane %s carries its key and session %s records it. To free it, look at the pane first, "+
					"then run `marvel delete session %s`", marked[0], recordedByPane[marked[0]], key))
		case len(marked) > 1 || len(unmarked) > 0:
			candidates, why := marked, "carry its key"
			if len(marked) == 0 {
				candidates, why = unmarked, "carry no key, so any could be its own"
			}
			var kill []string
			reap := ""
			for _, pane := range candidates {
				if recordedByPane[pane] == "" {
					held[pane] = true
					kill = append(kill, "`"+killPaneCommand(pane)+"`")
				}
			}
			if len(kill) > 0 {
				reap = ". `marvel reap` does not know a held row and kills these panes"
			}
			m.reportHeld(actor, row, fmt.Sprintf(
				"these panes %s: %s. To free it, look at the pane first, then run %s and `marvel delete session %s`%s",
				why, strings.Join(candidates, ", "), strings.Join(kill, ", "), key, reap))
		default:
			if err := m.dropSession(row, "session removed at start: no pane was recorded and none is running for it"); err != nil {
				log.Printf("session %s: remove row with no pane: %v", key, err)
			}
		}
	}
	return held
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
