package team

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
)

// Per-seat replacement (docs/design/per-seat-replace.md, ticket 3). One seat
// is replaced by a successor at its own generation, outside t.Shift, so its
// siblings are never drained. The order is fixed (D2): write the entry with
// the successor's name already chosen, then Create, then delete the
// predecessor once the successor is ready, so a restart re-derives every step
// from the entry and no step leaves a third, unpaired seat for the plain
// reconcile to shed.

// Causes and reasons a replacement carries (D9).
const (
	replaceCauseOperator  = "operator"
	replaceReasonMarker   = "marker"
	replaceReasonOperator = "operator"
	replaceReasonSeatGone = "seat-gone"
	// A health restart of an interactive definition role is a replacement too:
	// the old seat is ended only for a new one that is ready.
	replaceCauseHealth     = "health-restart"
	replaceReasonUnhealthy = "unhealthy"
)

// How many replacements one role may have standing (D7). A context-pressure
// replacement may start beside one other, a cap of two, because its seat wrote
// its handoff close to auto-compaction and does not queue behind a healthy one.
const (
	maxReplacementsPerRole         = 1
	maxPressureReplacementsPerRole = 2
)

// seatOps are the session-manager calls a test can stand in for: a
// replacement's create and delete, and the reconciler's spawn. Production
// leaves them nil and the controller uses sessMgr.
type seatOps struct {
	create func(*api.Session) error
	remove func(key string) error
	spawn  func(*api.Session) error
}

func (c *Controller) spawnSeat(sess *api.Session) error {
	if c.seats.spawn != nil {
		return c.seats.spawn(sess)
	}
	return c.sessMgr.Create(sess)
}

func (c *Controller) createSeat(sess *api.Session) error {
	if c.seats.create != nil {
		return c.seats.create(sess)
	}
	return c.sessMgr.Create(sess)
}

func (c *Controller) removeSeat(key string) error {
	if c.seats.remove != nil {
		return c.seats.remove(key)
	}
	return c.sessMgr.Delete(key)
}

// replaceCause is the cause word a replacement carries: the trigger that
// fired, or operator for a manual request.
func replaceCause(cause string) string {
	if cause == api.HandoffCauseManual {
		return replaceCauseOperator
	}
	return cause
}

// replacementOf returns the standing replacement that holds key as its
// predecessor or its successor.
func replacementOf(t *api.Team, key string) (api.Replacement, bool) {
	if r, ok := t.Replacements[key]; ok {
		return r, true
	}
	for _, r := range t.Replacements {
		if r.Successor == key {
			return r, true
		}
	}
	return api.Replacement{}, false
}

// seatBusy reports whether a seat is already spoken for: it holds a handoff
// request, or it is the predecessor or the successor of a standing
// replacement. Trigger selection skips such a seat (D7), or a predecessor
// still over its threshold would start a second replacement for itself.
func seatBusy(t *api.Team, key string) bool {
	if _, ok := t.ShiftRequests[key]; ok {
		return true
	}
	_, ok := replacementOf(t, key)
	return ok
}

// replacementsOfRole returns the role's standing replacements in key order.
func replacementsOfRole(t *api.Team, role string) []api.Replacement {
	var out []api.Replacement
	for _, k := range slices.Sorted(maps.Keys(t.Replacements)) {
		if r := t.Replacements[k]; r.Role == role {
			out = append(out, r)
		}
	}
	return out
}

// collapseReplacements takes every seat of a standing replacement out of the
// rows plain reconcile counts and may delete, and reports how many slots they
// hold: one per entry, whether or not the successor row exists yet (D3). Two
// entries in one role are two slots.
func collapseReplacements(t *api.Team, role string, rows []api.Session) ([]api.Session, int) {
	entries := replacementsOfRole(t, role)
	// A prune that was asked for takes a held role's pair too, or it could
	// never finish.
	r := roleOf(t, role)
	// A role with a definition hides no more pairs than it asks seats for, so
	// a scale down ends both seats of the others and their records go.
	if r != nil && r.Definition != "" {
		entries = entries[:min(len(entries), max(0, t.DesiredReplicas(r)))]
	}
	if len(entries) == 0 || (t.Pruning != nil && cannotStartAgain(r)) {
		return rows, 0
	}
	paired := make(map[string]bool, 2*len(entries))
	for _, e := range entries {
		paired[e.Predecessor], paired[e.Successor] = true, true
	}
	out := make([]api.Session, 0, len(rows))
	for _, s := range rows {
		if !paired[s.Key()] {
			out = append(out, s)
		}
	}
	return out, len(entries)
}

// replaceRefusal is why startReplacement would not replace pred, before
// admission. It changes nothing. Caller holds c.mu.
func (c *Controller) replaceRefusal(t *api.Team, role *api.Role, pred api.Session, cause string) error {
	switch {
	case cannotStartAgain(role):
		return fmt.Errorf("team %s: role %s %s; it starts no replacement", t.Key(), role.Name, whyNotStarted(*role))
	case t.Shift.Phase != api.ShiftNone:
		return fmt.Errorf("team %s: shift already in progress (phase: %s)", t.Key(), t.Shift.Phase)
	case t.Pruning != nil:
		return fmt.Errorf("team %s is being pruned; it starts no replacement", t.Key())
	case t.Hibernate.Covers(role.Name):
		return fmt.Errorf("team %s: role %s is hibernated; run marvel wake before a replacement", t.Key(), role.Name)
	case role.Schedule != nil || role.Runtime.Mode == api.RuntimeModeHeadless:
		return fmt.Errorf("team %s: role %s runs headless or on a schedule; a seat of it is not replaced", t.Key(), role.Name)
	case !pred.State.CountsAsAlive() || isRetiring(t, pred.Key()):
		return fmt.Errorf("team %s: session %s is not a live seat to replace", t.Key(), pred.Key())
	}
	if e, ok := replacementOf(t, pred.Key()); ok {
		return fmt.Errorf("team %s: session %s is already in the replacement of %s by %s", t.Key(), pred.Key(), e.Predecessor, e.Successor)
	}
	standing := replacementsOfRole(t, role.Name)
	limit := maxReplacementsPerRole
	if cause == api.ShiftTriggerContextPressure {
		limit = maxPressureReplacementsPerRole
	}
	if len(standing) >= limit {
		return fmt.Errorf("team %s: role %s already has the replacement of %s by %s standing; the request for %s waits",
			t.Key(), role.Name, standing[0].Predecessor, standing[0].Successor, pred.Key())
	}
	return nil
}

// ReplaceRefusal says why `marvel shift --session --no-handoff` would not
// replace sess now, or "" when it would. The team's budget is asked only at the
// replacement itself.
func (c *Controller) ReplaceRefusal(sess api.Session) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sess.Team == "" {
		return "it belongs to no team"
	}
	if sess.Ending {
		return "the session is ending"
	}
	t, err := c.store.GetTeam(sess.Workspace + "/" + sess.Team)
	if err != nil {
		return "its team is not declared"
	}
	for i := range t.Roles {
		if t.Roles[i].Name != sess.Role {
			continue
		}
		if err := c.replaceRefusal(&t, &t.Roles[i], sess, replaceCauseOperator); err != nil {
			return err.Error()
		}
		return ""
	}
	return "its role is not declared"
}

// startReplacement begins the replacement of pred (D1, D2). It refuses with an
// error, naming why, when it may not start: a shift in flight, a pruning or
// hibernated team, a seat already in an entry, or the role's cap (D5, D7).
// req is the handoff request the replacement consumes, nil for an operator
// replacement with none. Caller holds c.mu.
func (c *Controller) startReplacement(t *api.Team, role *api.Role, pred api.Session, cause, reason string, req *api.ShiftRequest) error {
	if err := c.replaceRefusal(t, role, pred, cause); err != nil {
		return err
	}
	standing := replacementsOfRole(t, role.Name)

	// A health restart ends the seat it adds to, so admission is not asked.
	if t.Budget.Declared() && cause != replaceCauseHealth {
		if v := c.admitSeat(t); v.Refused() {
			reasonText := v.Reason(admission.TriggerShift)
			log.Printf("admission: %s replacement refused: %s", t.Key(), reasonText)
			events.Emit(c.Events, events.Event{
				Kind:      events.KindAdmissionRefused,
				Severity:  events.SeverityWarning,
				Workspace: t.Workspace,
				Team:      t.Name,
				Message:   reasonText,
			})
			return fmt.Errorf("team %s: %s", t.Key(), reasonText)
		}
	}

	e := api.Replacement{
		Predecessor: pred.Key(),
		Successor:   fmt.Sprintf("%s/%s-%s-g%d-%d", t.Workspace, t.Name, role.Name, pred.Generation, c.nextIndex(t, role, pred.Generation)),
		Cause:       cause,
		Reason:      reason,
		Role:        role.Name,
		StartedAt:   c.nowUTC(),
	}
	if req != nil {
		e.HandoffRequestedAt = req.RequestedAt
	}
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		// Never an overwrite: a second entry for the key would leave the first
		// successor with no entry, the unpaired third seat D2 exists to prevent.
		if _, ok := replacementOf(&api.Team{Replacements: live.Replacements}, pred.Key()); ok {
			return fmt.Errorf("session %s is already in a standing replacement", pred.Key())
		}
		if live.Replacements == nil {
			live.Replacements = make(map[string]api.Replacement)
		}
		live.Replacements[pred.Key()] = e
		return nil
	}); err != nil {
		return fmt.Errorf("team %s: record the replacement of %s: %w", t.Key(), pred.Key(), err)
	}
	if t.Replacements == nil {
		t.Replacements = make(map[string]api.Replacement)
	}
	t.Replacements[pred.Key()] = e
	log.Printf("replace: %s: replacing %s with %s (cause %s, reason %s)", t.Key(), pred.Key(), e.Successor, cause, reason)
	if len(standing) > 0 {
		// D7's exception: a context-pressure replacement beside one that stands.
		events.Emit(c.Events, events.Event{
			Kind:       events.KindShiftReplaceSecondSlot,
			Severity:   events.SeverityInfo,
			Workspace:  t.Workspace,
			Team:       t.Name,
			Role:       role.Name,
			Session:    pred.Key(),
			Peer:       standing[0].Predecessor,
			Generation: pred.Generation,
			Cause:      cause,
			Message: fmt.Sprintf("cause=%s: the replacement of %s started beside the one of %s, the role's second slot of %d",
				cause, pred.Key(), standing[0].Predecessor, maxPressureReplacementsPerRole),
		})
	}
	c.makeSuccessor(t, role, e)
	return nil
}

// autoReplace starts the replacement a handoff marker asks for. A refusal
// leaves the request standing, to try again on a later tick. Caller holds c.mu.
func (c *Controller) autoReplace(t *api.Team, role *api.Role, sess api.Session, req api.ShiftRequest, msg string) {
	if err := c.startReplacement(t, role, sess, replaceCause(req.Cause), replaceReasonMarker, &req); err != nil {
		log.Printf("replace: %s role %s: %s not started: %v", t.Key(), role.Name, sess.Key(), err)
		return
	}
	log.Printf("replace: %s", msg)
	hold := ""
	c.autoShiftsThisTick++
	if req.Cause == api.HandoffCauseManual {
		hold = holdReasonOperator
	} else {
		events.Emit(c.Events, events.Event{
			Kind:       events.KindShiftAutoTriggered,
			Workspace:  t.Workspace,
			Team:       t.Name,
			Role:       role.Name,
			Session:    sess.Key(),
			Generation: sess.Generation,
			Cause:      req.Cause,
			Reason:     replaceReasonMarker,
			Message:    msg,
		})
	}
	c.dropShiftRequest(t, sess.Key(), hold)
}

// ReplaceSession replaces one seat of a team, as `marvel shift --session`
// does (D10). A role that declares a handoff is asked for it first, as a
// manual role shift is, unless opts.NoHandoff is set; the replacement follows
// on the marker. It takes the controller lock, as InitiateShift does.
func (c *Controller) ReplaceSession(teamKey, sessionKey string, opts ShiftOpts) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.store.GetTeam(teamKey)
	if err != nil {
		return fmt.Errorf("get team %s: %w", teamKey, err)
	}
	sess, err := c.store.GetSession(sessionKey)
	if err != nil || sess.Workspace != t.Workspace || sess.Team != t.Name {
		return fmt.Errorf("team %s: session %s not found", teamKey, sessionKey)
	}
	var role *api.Role
	for i := range t.Roles {
		if t.Roles[i].Name == sess.Role {
			role = &t.Roles[i]
		}
	}
	if role == nil {
		return fmt.Errorf("team %s: role %s of session %s is not declared", teamKey, sess.Role, sessionKey)
	}
	if cannotStartAgain(role) {
		return fmt.Errorf("team %s: role %s %s; its sessions are not replaced", teamKey, role.Name, whyNotStarted(*role))
	}
	if e, ok := replacementOf(&t, sessionKey); ok {
		return fmt.Errorf("team %s: session %s is already in the replacement of %s by %s", teamKey, sessionKey, e.Predecessor, e.Successor)
	}
	pending, hasPending := t.ShiftRequests[sessionKey]
	if !opts.NoHandoff && declaresHandoff(role) && t.Shift.Phase == api.ShiftNone {
		if hasPending {
			state := "waiting for its marker"
			if pending.Escalated {
				state = "escalated: no marker arrived in the window"
			}
			return fmt.Errorf("team %s: session %s already has a handoff request (%s); wait for it, or pass --no-handoff to replace it without one", teamKey, sessionKey, state)
		}
		// Refuse now what the marker would only be refused for later.
		if err := c.checkReplaceable(&t, role, sess, replaceCauseOperator); err != nil {
			return err
		}
		c.requestHandoff(&t, role, api.ShiftCondition{On: api.HandoffCauseManual}, sess, handoffAsk{
			notice:  manualNotice,
			origin:  NoticeManual,
			detail:  fmt.Sprintf("manual replacement of session %s", sessionKey),
			replace: true,
		}, c.nowUTC())
		if _, ok := t.ShiftRequests[sessionKey]; !ok {
			return fmt.Errorf("team %s: session %s: the handoff request was not recorded; see the daemon log", teamKey, sessionKey)
		}
		return nil
	}
	var req *api.ShiftRequest
	if hasPending {
		req = &pending
	}
	if err := c.startReplacement(&t, role, sess, replaceCauseOperator, replaceReasonOperator, req); err != nil {
		return err
	}
	if hasPending {
		c.dropShiftRequest(&t, sessionKey, holdReasonOperator)
	}
	return nil
}

// checkReplaceable reports the refusals startReplacement would give before it
// writes anything, without starting. A manual ask made while a replacement of
// the role stands would only wait behind it, so it is refused at once.
func (c *Controller) checkReplaceable(t *api.Team, role *api.Role, pred api.Session, cause string) error {
	if cannotStartAgain(role) {
		return fmt.Errorf("team %s: role %s %s; its sessions are not replaced", t.Key(), role.Name, whyNotStarted(*role))
	}
	if len(replacementsOfRole(t, role.Name)) >= maxReplacementsPerRole && cause != api.ShiftTriggerContextPressure {
		e := replacementsOfRole(t, role.Name)[0]
		return fmt.Errorf("team %s: role %s already has the replacement of %s by %s standing", t.Key(), role.Name, e.Predecessor, e.Successor)
	}
	if !pred.State.CountsAsAlive() || isRetiring(t, pred.Key()) {
		return fmt.Errorf("team %s: session %s is not a live seat to replace", t.Key(), pred.Key())
	}
	return nil
}

// makeSuccessor creates the entry's successor, behind the same gates a shift's
// launch passes: the exposure verdict, the bus gate, and the seat's views
// (D4, and shiftLaunch). A held gate leaves the entry standing and the next
// tick tries again.
func (c *Controller) makeSuccessor(t *api.Team, role *api.Role, e api.Replacement) {
	// A hibernated team starts nothing until wake (marvel#1857). The entry
	// stands: a wake lets the successor start, under the same gate as any
	// other spawn, and the deadline (D6) still ends an entry left too long.
	if blocked, _ := c.hibernateBlocks(t, role); blocked {
		return
	}
	// A health restart also waits while the team holds, and out the role's
	// backoff window, so a new seat that crashes is not made again every tick.
	if e.Cause == replaceCauseHealth && (t.Posture() == api.PostureHold ||
		c.nowUTC().Before(c.getRoleHealth(t.Key()+"/"+role.Name).BackoffUntil) || c.atRestartLimit(t, role)) {
		return
	}
	if held, reason := c.exposureVerdict(t, role); held {
		c.latchExposureHold(t, role.Name, reason)
		return
	}
	c.clearExposureHold(t, role.Name)
	if c.BusGate != nil {
		if ready, reason := c.BusGate(); !ready {
			c.latchBusHold(t, role.Name, reason)
			return
		}
		c.clearBusHold(t, role.Name)
	}
	pred, err := c.store.GetSession(e.Predecessor)
	if err != nil {
		return
	}
	sess := &api.Session{
		Name:               strings.TrimPrefix(e.Successor, t.Workspace+"/"),
		Workspace:          t.Workspace,
		Team:               t.Name,
		Role:               role.Name,
		Generation:         pred.Generation,
		Runtime:            role.Runtime,
		Definition:         role.Definition,
		WorkDir:            c.placement(t, role),
		Task:               role.Task,
		Predecessor:        e.Predecessor,
		HandoffRequestedAt: e.HandoffRequestedAt,
	}
	if c.sessMgr != nil && !c.sessMgr.PrepareViews(sess, role) {
		return
	}
	if err := c.createSeat(sess); err != nil {
		if !errors.Is(err, session.ErrPlacementRefused) && !errors.Is(err, session.ErrExposureRefused) && !errors.Is(err, session.ErrSettingsFileRefused) {
			log.Printf("replace: create session %s: %v", sess.Key(), err)
		}
		return
	}
}

// advanceReplacements moves each standing replacement one step on a reconcile
// tick. Caller holds c.mu.
func (c *Controller) advanceReplacements(t *api.Team) {
	if len(t.Replacements) == 0 {
		return
	}
	for _, key := range slices.Sorted(maps.Keys(t.Replacements)) {
		e, ok := t.Replacements[key]
		if !ok {
			continue
		}
		var role *api.Role
		for i := range t.Roles {
			if t.Roles[i].Name == e.Role {
				role = &t.Roles[i]
			}
		}
		if role == nil {
			// The role left the manifest: its seats go through the orphan drain.
			c.clearReplacement(t, e)
			continue
		}
		c.advanceReplacement(t, role, e)
	}
}

func (c *Controller) advanceReplacement(t *api.Team, role *api.Role, e api.Replacement) {
	// A held role's pair stands still, neither seat ended, until the hold
	// ends. Its record goes only once both seats are gone.
	if cannotStartAgain(role) {
		_, perr := c.store.GetSession(e.Predecessor)
		_, serr := c.store.GetSession(e.Successor)
		if perr != nil && serr != nil {
			c.clearReplacement(t, e)
		}
		return
	}
	now := c.nowUTC()
	pred, perr := c.store.GetSession(e.Predecessor)
	succ, serr := c.store.GetSession(e.Successor)
	predAlive := perr == nil && pred.State.CountsAsAlive()
	succAlive := serr == nil && succ.State.CountsAsAlive()

	overdue := now.Sub(e.StartedAt) > c.shiftTimeout()
	ready := succAlive && c.allReady([]api.Session{succ}, role)

	// D6: past the shift timeout an unready successor goes and the predecessor
	// stays. A ready pair is past that point: it stays with D2's retry of the
	// delete, and is escalated, deleting nothing (noteReplaceStuck).
	if overdue && !ready {
		if serr == nil {
			if err := c.removeSeat(e.Successor); err != nil {
				log.Printf("replace: %s: delete successor %s at the deadline: %v", t.Key(), e.Successor, err)
				return
			}
		}
		msg := fmt.Sprintf("cause=%s: the replacement of %s by %s stood past %s; the successor was deleted and %s keeps running",
			e.Cause, e.Predecessor, e.Successor, c.shiftTimeout(), e.Predecessor)
		switch {
		case perr == nil && keptFailed(role, pred):
			msg = fmt.Sprintf("cause=%s: the replacement of %s by %s stood past %s; the successor was deleted, and %s reads failed with its pane kept",
				e.Cause, e.Predecessor, e.Successor, c.shiftTimeout(), e.Predecessor)
		case !predAlive:
			c.keepGonePredecessor(t, role, e)
			msg = fmt.Sprintf("cause=%s: the replacement of %s by %s stood past %s with no ready successor, and %s is gone; the role's slot is the plain reconcile's again",
				e.Cause, e.Predecessor, e.Successor, c.shiftTimeout(), e.Predecessor)
		}
		c.emitReplaceEvent(t, e, pred, events.KindShiftReplaceAborted, events.SeverityWarning, msg)
		c.clearReplacement(t, e)
		return
	}

	// Marked failed with its pane still running is not a failed kill: such a
	// seat is treated as live here until the new one is ready or the deadline.
	waiting := perr == nil && keptFailed(role, pred) && !ready
	if !predAlive && !waiting {
		switch {
		case perr == nil:
			// A row that is not alive but is still there: a kill that failed
			// keeps it Failed (F10). Retry; the entry clears when it is gone.
			if err := c.removeSeat(e.Predecessor); err != nil {
				log.Printf("replace: %s: delete predecessor %s: %v", t.Key(), e.Predecessor, err)
				c.noteReplaceStuck(t, e, pred, overdue)
				return
			}
			if _, err := c.store.GetSession(e.Predecessor); err == nil {
				c.noteReplaceStuck(t, e, pred, overdue)
				return
			}
			if ready {
				// The retried kill worked: this is the entry's own drain.
				c.noteHealthRestart(t, role, e, pred)
				c.emitSeatDrained(t, role, e, pred, e.Reason, fmt.Sprintf("handoff_present_at_drain=%t", c.markerPresent(role, pred)))
				c.clearReplacement(t, e)
			}
		case ready:
			// D4: the predecessor went (a health restart, a crash) with a ready
			// successor. The replacement is complete and nothing is recreated.
			c.emitSeatDrained(t, role, e, pred, replaceReasonSeatGone, "")
			c.clearReplacement(t, e)
		case succAlive:
			// Wait for the successor to be ready.
		default:
			c.keepGonePredecessor(t, role, e)
			c.emitReplaceEvent(t, e, pred, events.KindShiftReplaceAborted, events.SeverityWarning,
				fmt.Sprintf("cause=%s: both seats of the replacement of %s are gone; the role's slot is the plain reconcile's again", e.Cause, e.Predecessor))
			c.clearReplacement(t, e)
		}
		return
	}

	if !succAlive {
		if serr == nil {
			// A dead row holds the name (F10). Delete it; if that fails, choose
			// the next free index and store it.
			if err := c.removeSeat(e.Successor); err != nil {
				// No new seat is made at the limit, so the pair keeps the one
				// whose kill failed and tries again.
				if e.Cause == replaceCauseHealth && c.atRestartLimit(t, role) {
					return
				}
				e = c.renameSuccessor(t, role, e, pred)
			}
		}
		c.makeSuccessor(t, role, e)
		return
	}
	if !ready {
		return
	}

	// The successor is ready: record whether the marker is there, then delete.
	present := c.markerPresent(role, pred)
	if err := c.removeSeat(e.Predecessor); err != nil {
		log.Printf("replace: %s: delete predecessor %s: %v", t.Key(), e.Predecessor, err)
		c.noteReplaceStuck(t, e, pred, overdue)
		return
	}
	if _, err := c.store.GetSession(e.Predecessor); err == nil {
		c.noteReplaceStuck(t, e, pred, overdue) // the row is still there; the entry stands and the delete is retried
		return
	}
	c.noteHealthRestart(t, role, e, pred)
	c.emitSeatDrained(t, role, e, pred, e.Reason, fmt.Sprintf("handoff_present_at_drain=%t", present))
	c.clearReplacement(t, e)
}

// noteHealthRestart counts a health restart, and opens its window, once the old
// seat has been ended for a ready new one. A pair given up counts nothing, and a
// crashed old seat was charged by the reap that found it.
func (c *Controller) noteHealthRestart(t *api.Team, role *api.Role, e api.Replacement, pred api.Session) {
	if e.Cause != replaceCauseHealth || pred.State == api.SessionCrashed {
		return
	}
	c.noteCrashAndBackoff(t.Workspace, t.Name, role.Name, role.MaxRestarts)
	log.Printf("health: restarted session %s as %s", e.Predecessor, e.Successor)
	events.Emit(c.Events, events.Event{
		Kind:      events.KindSessionRestarted,
		Severity:  events.SeverityWarning,
		Workspace: t.Workspace,
		Team:      t.Name,
		Role:      role.Name,
		Session:   e.Predecessor,
		Message:   fmt.Sprintf("restarted as %s", e.Successor),
	})
}

// keptFailed says whether a seat of a definition role was marked failed while
// its pane still runs: a row not alive for another reason than a failed kill.
func keptFailed(role *api.Role, s api.Session) bool {
	return role.Definition != "" && s.State == api.SessionFailed && s.KillError == ""
}

// atRestartLimit says whether the role has used up its max_restarts.
func (c *Controller) atRestartLimit(t *api.Team, role *api.Role) bool {
	return role.MaxRestarts > 0 && c.getRoleHealth(t.Key()+"/"+role.Name).RestartCount >= role.MaxRestarts
}

// leaveToHealthPair is asked for an unhealthy seat of a role at its restart
// limit. It reports true while a health restart that holds the seat can still
// finish. One with no live successor is cleared, so that marking the old seat
// failed is not read as a failed kill, which would end it.
func (c *Controller) leaveToHealthPair(sess *api.Session, team *api.Team) bool {
	t, err := c.store.GetTeam(team.Key())
	if err != nil {
		return false
	}
	e, ok := replacementOf(&t, sess.Key())
	if !ok || e.Cause != replaceCauseHealth {
		return false
	}
	if e.Successor == sess.Key() {
		return true
	}
	succ, err := c.store.GetSession(e.Successor)
	if err == nil && succ.State.CountsAsAlive() {
		return true
	}
	if err == nil {
		if rerr := c.removeSeat(e.Successor); rerr != nil {
			log.Printf("replace: %s: delete successor %s at the restart limit: %v", t.Key(), e.Successor, rerr)
			return true
		}
	}
	events.Emit(c.Events, events.Event{
		Kind:       events.KindShiftReplaceAborted,
		Severity:   events.SeverityWarning,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       e.Role,
		Session:    e.Predecessor,
		Peer:       e.Successor,
		Generation: sess.Generation,
		Cause:      e.Cause,
		Message:    fmt.Sprintf("cause=%s: the role is at max_restarts; no new seat is made for %s", e.Cause, e.Predecessor),
	})
	c.clearReplacement(&t, e)
	return false
}

// keepGonePredecessor has the next spawn name the seat that went, as a crash
// repair does (marvel#1402), at the generation plain reconcile spawns at.
func (c *Controller) keepGonePredecessor(t *api.Team, role *api.Role, e api.Replacement) {
	c.keepRestartPredecessor(t, role.Name, t.Generation, e.Predecessor)
}

// renameSuccessor chooses the next free index for an entry whose successor
// name a failed row holds, and stores it on the entry.
func (c *Controller) renameSuccessor(t *api.Team, role *api.Role, e api.Replacement, pred api.Session) api.Replacement {
	e.Successor = fmt.Sprintf("%s/%s-%s-g%d-%d", t.Workspace, t.Name, role.Name, pred.Generation, c.nextIndex(t, role, pred.Generation))
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		if cur, ok := live.Replacements[e.Predecessor]; ok {
			cur.Successor = e.Successor
			live.Replacements[e.Predecessor] = cur
		}
		return nil
	}); err != nil {
		log.Printf("replace: %s: store the new successor name for %s: %v", t.Key(), e.Predecessor, err)
		return e
	}
	t.Replacements[e.Predecessor] = e
	return e
}

// markerPresent reports whether the predecessor's declared handoff file ends in
// the marker now. It records and never gates (D8): a marker gone at drain does
// not stop the delete of a seat whose handoff was already read.
func (c *Controller) markerPresent(role *api.Role, pred api.Session) bool {
	if !declaresHandoff(role) || role.Shift.HandoffMarker == "" {
		return false
	}
	path, err := handoffPath(role.Shift.Handoff, pred)
	if err != nil {
		return false
	}
	return handoffComplete(path, role.Shift.HandoffMarker)
}

// clearReplacement removes the entry from the store and the caller's copy.
func (c *Controller) clearReplacement(t *api.Team, e api.Replacement) {
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		delete(live.Replacements, e.Predecessor)
		return nil
	}); err != nil {
		log.Printf("replace: %s: clear the entry for %s: %v", t.Key(), e.Predecessor, err)
		return
	}
	delete(t.Replacements, e.Predecessor)
	delete(c.replaceStuck, e.Predecessor)
}

func (c *Controller) emitSeatDrained(t *api.Team, role *api.Role, e api.Replacement, pred api.Session, reason, note string) {
	msg := fmt.Sprintf("cause=%s: %s replaced by %s", e.Cause, e.Predecessor, e.Successor)
	if note != "" {
		msg += "; " + note
	}
	events.Emit(c.Events, events.Event{
		Kind:       events.KindShiftSeatDrained,
		Severity:   events.SeverityInfo,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Session:    e.Predecessor,
		Peer:       e.Successor,
		Generation: pred.Generation,
		Cause:      e.Cause,
		Reason:     reason,
		Message:    msg,
	})
}

func (c *Controller) emitReplaceEvent(t *api.Team, e api.Replacement, pred api.Session, kind events.Kind, sev events.Severity, msg string) {
	events.Emit(c.Events, events.Event{
		Kind:       kind,
		Severity:   sev,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       e.Role,
		Session:    e.Predecessor,
		Peer:       e.Successor,
		Generation: pred.Generation,
		Cause:      e.Cause,
		Message:    msg,
	})
}

// ReplacementRefusal returns the text a shift or a scale refused for a
// standing replacement carries, each replacement named, and false when none
// stands.
func ReplacementRefusal(t *api.Team) (string, bool) {
	if len(t.Replacements) == 0 {
		return "", false
	}
	parts := make([]string, 0, len(t.Replacements))
	for _, k := range slices.Sorted(maps.Keys(t.Replacements)) {
		r := t.Replacements[k]
		// A held role's record waits with its hold and blocks no one else.
		if cannotStartAgain(roleOf(t, r.Role)) {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s by %s since %s", r.Predecessor, r.Successor, r.StartedAt.Format(time.RFC3339)))
	}
	if len(parts) == 0 {
		return "", false
	}
	return "replacement standing: " + strings.Join(parts, "; "), true
}
