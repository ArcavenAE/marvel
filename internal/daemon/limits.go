package daemon

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// evaluateLimits sets and clears the reading-sourced "limited" condition on
// every live session from its account's reading, once per transition. It is a
// restart-neutral advisory: nothing it does restarts, kills or shifts anything.
func (d *Daemon) evaluateLimits(now time.Time) {
	// One write set per tick (marvel#1214): the limited condition is written
	// once at the end for the sessions it changed, not once per live session.
	ws := d.store.NewWriteSet()
	defer func() {
		if err := ws.Flush(); err != nil {
			log.Printf("warning: limits tick: %v", err)
		}
	}()
	// A tick that finds nothing to change skips the write only for a session the
	// health tick evaluates, because that tick carries a record's memory-only
	// changes to the file. Any other session is still compared with the file.
	healthVisits := func(*api.Session) bool { return false }
	if d.teamCtrl != nil {
		healthVisits = d.teamCtrl.HealthVisits()
	}
	for _, sess := range d.store.ListSessions() {
		if !sess.State.CountsAsAlive() && sess.Limit == nil {
			continue
		}
		key := api.AccountKeyOf(sess)
		reading, state := d.accounts.Reading(key, now)
		var (
			change api.LimitChange
			reason string
			prov   *api.LimitProvenance
		)
		err := ws.UpdateSession(sess.Key(), func(live *api.Session) error {
			next, ch, why := api.EvaluateLimit(live.Limit, key, reading, state, now)
			if ch == api.LimitUnchanged {
				if healthVisits(live) {
					return api.ErrUnchanged
				}
				return nil
			}
			change, reason = ch, why
			prov = next
			switch ch {
			case api.LimitSet, api.LimitRebound:
				live.Condition, live.Limit = api.ConditionLimited, next
			case api.LimitCleared:
				prov = live.Limit
				live.Condition, live.Limit = "", nil
			}
			return nil
		})
		// A rebind is a change of which window binds a session that stays
		// limited: stored, but not a transition, so no event.
		if err != nil || change == api.LimitUnchanged || change == api.LimitRebound {
			continue
		}
		ev := events.Event{
			Kind: events.KindSessionLimited, Severity: events.SeverityWarning,
			Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Key(),
			Message: prov.Text(),
		}
		if change == api.LimitCleared {
			ev.Kind, ev.Severity = events.KindSessionUnlimited, events.SeverityInfo
			// One reset rule: a session limited on a window ends on that window's
			// account.window-reset, and says so.
			why := reason
			if reason == api.LimitClearResetReached {
				why = string(events.KindAccountWindowReset)
			}
			ev.Message = fmt.Sprintf("limit cleared (%s): was %s", why, prov.Text())
		}
		events.Emit(d.events, ev)
		if change == api.LimitCleared && sess.State.CountsAsAlive() {
			// Option A (design 9.4): say the seat can be resumed. Nothing is typed.
			events.Emit(d.events, events.Event{
				Kind: events.KindSeatResumeProposed, Severity: events.SeverityWarning,
				Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Key(),
				Message: fmt.Sprintf("%s is no longer limited (%s); it can be resumed", sess.Key(), reason),
			})
		}
	}
}

// RunLimits evaluates the limited condition on a tick, so a condition ends at
// its reset time without a new reading arriving. A sibling of the reconcile
// loop and not a step in it, as RunMetrics is.
func (d *Daemon) RunLimits(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.limitsPass(time.Now().UTC(), d.accountEventsPass, d.evaluateLimits, d.evaluatePaneMenus, d.refreshPaneReads)
		}
	}
}

// limitsPass runs one tick's passes in order. While the cluster is suspended it
// runs none of them: the limit action presses a key and the menu and pane reads
// capture a pane, and tmux is stopped.
func (d *Daemon) limitsPass(now time.Time, passes ...func(time.Time)) {
	if d.clusterSuspended() {
		return
	}
	for _, pass := range passes {
		pass(now)
	}
}

// stampLimitReading fills the view-only reading fields on session copies.
func (d *Daemon) stampLimitReading(sessions []api.Session, now time.Time) {
	for i := range sessions {
		reading, state := d.accounts.Reading(api.AccountKeyOf(sessions[i]), now)
		sessions[i].LimitReading = state
		sessions[i].LimitReadingText = api.LimitReadingText(reading, state)
		stampLimitWindows(&sessions[i], reading, state, now)
	}
}

// stampLimitWindows fills the per-window figures a client lays out in columns.
// An account with no reading gets none. The stale flag follows the design's
// edge, fresh until the reading is 15 minutes old and stale from 15 minutes
// (docs/design/get-sessions-output.md section 4.3); the reading state above
// keeps its own rule, strictly older than api.ReadingMaxAge, and is untouched.
func stampLimitWindows(s *api.Session, reading api.AccountReading, state api.ReadingState, now time.Time) {
	if state == api.ReadingNone {
		return
	}
	s.LimitWindows = make([]api.LimitWindowView, len(reading.Windows))
	for i, w := range reading.Windows {
		v := api.LimitWindowView{Name: w.Name, UsedPercent: w.UsedPercent}
		if !w.ResetsAt.IsZero() {
			reset := w.ResetsAt
			v.ResetsAt = &reset
		}
		s.LimitWindows[i] = v
	}
	at := reading.At
	s.LimitReadAt = &at
	stale := now.Sub(reading.At) >= api.ReadingMaxAge
	s.LimitStale = &stale
}
