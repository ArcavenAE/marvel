package team

import (
	"context"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/arcavenae/marvel/contracts/go/envelope"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// Refused-credential records (marvel#1730, director#835 and #837). A seat's
// director shim that leaves on a refused credential sends one final bus.beat
// marked refused, with one of two causes. The store keeps it on the session.
// This file is what the controller does with it:
//
//   - credential-refused (the shim's bound ended, still refused): reported at
//     once, never a shift, and it opens no episode.
//   - credential-repaired (a probe's dial was accepted): with a stale bus beat,
//     the seat is restarted through the ordinary handoff request, or at once for
//     a role that declares no handoff, as a manual shift is. One such shift per
//     role per episode, an episode lasting an hour from the shift. A second
//     repair inside it is reported, not shifted.
//
// Every report goes out by one delivery path, the legs of handoff-missing: the
// ring event, then a publish to role://<team>/supervisor, or to the director
// when the team has no supervisor role and the leg is on. Strictly older is the
// one comparison for both bounds: a beat is stale when older than
// api.BusHealthTimeout, an episode is over when older than busEpisodeTTL.

// busEpisodeTTL is how long a repaired shift blocks a second one on its role.
const busEpisodeTTL = time.Hour

// busReport is one report's delivery state, kept in memory.
type busReport struct {
	team, role, session, sessionName string
	cause                            string
	episode                          time.Time
	corr                             string
	failed                           bool
	lastAttempt                      time.Time
}

// evaluateBusRefusals reads the refused-credential records of a team's seats
// and acts on them. It runs on the health tick beside evaluateShiftTriggers.
func (c *Controller) evaluateBusRefusals(t *api.Team) {
	now := c.nowUTC()
	c.retryBusReports(t, now)
	c.pruneBusEpisodes(t, now)

	for i := range t.Roles {
		role := &t.Roles[i]
		sessions := c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name)
		sort.Slice(sessions, func(a, b int) bool { return sessions[a].Name < sessions[b].Name })
		for _, sess := range sessions {
			if sess.BusRefusedAt.IsZero() {
				continue
			}
			c.actOnBusRecord(t, role, sess, now)
		}
	}
}

// pruneBusEpisodes forgets the episodes that are over.
func (c *Controller) pruneBusEpisodes(t *api.Team, now time.Time) {
	var over []string
	for role, ep := range t.BusRefusals {
		if now.Sub(ep.At) > busEpisodeTTL {
			over = append(over, role)
		}
	}
	if len(over) == 0 {
		return
	}
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		for _, role := range over {
			delete(live.BusRefusals, role)
		}
		return nil
	}); err != nil {
		log.Printf("bus refusal: %s: prune episodes: %v", t.Key(), err)
	}
	for _, role := range over {
		delete(t.BusRefusals, role)
	}
}

// actOnBusRecord handles one session's record.
func (c *Controller) actOnBusRecord(t *api.Team, role *api.Role, sess api.Session, now time.Time) {
	if sess.BusRefusedCause == api.BusBeatCauseRefused {
		c.consumeBusRecord(sess)
		c.reportBus(t, role, sess, api.BusBeatCauseRefused, now, now, events.SeverityError,
			"its credential stayed refused until the shim's bound ended; marvel does not shift for this")
		return
	}
	if sess.BusRefusedCause != api.BusBeatCauseRepaired {
		c.consumeBusRecord(sess) // not one of the two codes; the store refuses these
		return
	}

	// A seat that is gone. While the shift that held its record is still pending
	// or running, the record waits. Once it clears, a seat that is gone was
	// replaced or retired by it: the record is dropped, reported, and the shift
	// opens the episode. A record that was never held goes quietly.
	if !sess.State.CountsAsAlive() {
		if sess.BusRefusedHeld && c.busShiftHolds(t, role) {
			return
		}
		c.consumeBusRecord(sess)
		if sess.BusRefusedHeld {
			c.openBusEpisode(t, role, sess, now)
			c.reportBus(t, role, sess, api.BusBeatCauseRepaired, now, now, events.SeverityWarning,
				"its shift was already under way, so the record is dropped; that shift opens the hour")
		}
		return
	}

	// A held role starts no shift, so its seat is not asked for a handoff
	// either. The record waits for the hold to end.
	if cannotStartAgain(role) {
		return
	}

	// Not before the bus beat is stale.
	if !c.busBeatStale(sess, now) {
		return
	}

	// An open episode blocks a second shift on the role: report it.
	if ep, ok := t.BusRefusals[role.Name]; ok && now.Sub(ep.At) <= busEpisodeTTL {
		c.consumeBusRecord(sess)
		c.reportBus(t, role, sess, api.BusBeatCauseRepaired, ep.At, now, events.SeverityWarning,
			"its role already shifted for a repaired credential inside the hour, so marvel does not shift again")
		return
	}

	// A pending request, a standing replacement or a shift under way holds the
	// record, whoever it is for. Only what will shift the whole role marks it
	// held: when that hold clears, a record whose seat is gone is dropped and the
	// completed shift opens the episode. A replacement ends one seat and shifts
	// no role. Otherwise the seat's own request opens.
	if c.busShiftHolds(t, role) {
		if roleShiftComing(t, role) {
			c.markBusHeld(sess)
		}
		return
	}

	if c.startBusShift(t, role, sess, now) {
		c.consumeBusRecord(sess)
		c.openBusEpisode(t, role, sess, now)
	}
}

// busBeatStale reports whether the seat's last bus beat is older than the bus
// health timeout. A seat that never beat counts as stale.
func (c *Controller) busBeatStale(sess api.Session, now time.Time) bool {
	return sess.LastBusBeat.IsZero() || now.Sub(sess.LastBusBeat) > api.BusHealthTimeout
}

// busShiftHolds reports whether a record must wait: a request is pending for a
// seat of the role, a replacement of the role stands, a team shift is under way,
// or the team is being pruned and starts none.
func (c *Controller) busShiftHolds(t *api.Team, role *api.Role) bool {
	for _, req := range t.ShiftRequests {
		if req.Role == role.Name {
			return true
		}
	}
	return len(replacementsOfRole(t, role.Name)) > 0 || roleShiftComing(t, role)
}

// roleShiftComing reports whether what holds a record will shift the role: a
// team shift under way, a prune, or a pending request for a role shift.
func roleShiftComing(t *api.Team, role *api.Role) bool {
	if t.Shift.Phase != api.ShiftNone || t.Pruning != nil {
		return true
	}
	for _, req := range t.ShiftRequests {
		if req.Role == role.Name && shiftsRole(req) {
			return true
		}
	}
	return false
}

// startBusShift shifts the seat's role, the way a manual shift does: through the
// handoff request when the role declares a handoff, at once when it does not.
func (c *Controller) startBusShift(t *api.Team, role *api.Role, sess api.Session, now time.Time) bool {
	if declaresHandoff(role) {
		c.requestHandoff(t, role, api.ShiftCondition{On: api.HandoffCauseBusRepaired}, sess, handoffAsk{
			notice: manualNotice,
			origin: NoticeManual,
			detail: fmt.Sprintf("the director shim of %s left on a refused credential that was repaired", sess.Key()),
		}, now)
		_, ok := t.ShiftRequests[sess.Key()]
		return ok
	}
	if c.autoShiftsThisTick >= maxAutoShiftsPerTick {
		return false // the budget is spent this tick; the record waits
	}
	if err := c.initiateShiftLocked(t.Key(), role.Name); err != nil {
		log.Printf("bus refusal: %s role %s: shift not initiated: %v", t.Key(), role.Name, err)
		return false
	}
	c.autoShiftsThisTick++
	return true
}

// consumeBusRecord clears the record once the controller has acted on it.
func (c *Controller) consumeBusRecord(sess api.Session) {
	if err := c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
		live.BusRefusedAt, live.BusRefusedCause, live.BusRefusedHeld = time.Time{}, "", false
		return nil
	}); err != nil {
		log.Printf("bus refusal: %s: clear record: %v", sess.Key(), err)
	}
}

// markBusHeld remembers that the record waits on a shift, so that a seat the
// shift then retires is known to have been held.
func (c *Controller) markBusHeld(sess api.Session) {
	if sess.BusRefusedHeld {
		return
	}
	if err := c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
		live.BusRefusedHeld = true
		return nil
	}); err != nil {
		log.Printf("bus refusal: %s: mark held: %v", sess.Key(), err)
	}
}

// openBusEpisode records the hour a repaired shift opens on its role.
func (c *Controller) openBusEpisode(t *api.Team, role *api.Role, sess api.Session, now time.Time) {
	ep := api.BusRefusal{At: now, Cause: api.BusBeatCauseRepaired, Session: sess.Key()}
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		if live.BusRefusals == nil {
			live.BusRefusals = make(map[string]api.BusRefusal)
		}
		live.BusRefusals[role.Name] = ep
		return nil
	}); err != nil {
		log.Printf("bus refusal: %s role %s: record episode: %v", t.Key(), role.Name, err)
	}
	if t.BusRefusals == nil {
		t.BusRefusals = make(map[string]api.BusRefusal)
	}
	t.BusRefusals[role.Name] = ep
}

// reportBus raises the ring event and starts delivery of the report. episode is
// the time its text names.
func (c *Controller) reportBus(t *api.Team, role *api.Role, sess api.Session, cause string, episode, now time.Time, sev events.Severity, why string) {
	events.Emit(c.Events, events.Event{
		Kind:       events.KindBusRefusalReported,
		Severity:   sev,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Session:    sess.Key(),
		Generation: sess.Generation,
		Cause:      cause,
		Message:    fmt.Sprintf("cause=%s: the director shim of %s left on a refused bus credential; %s", cause, sess.Key(), why),
	})
	corr := fmt.Sprintf("bus-credential/%s/%s/%s/%d/%s", t.Workspace, t.Name, sess.Name, episode.Unix(), cause)
	if c.busReports == nil {
		c.busReports = make(map[string]*busReport)
	}
	r := &busReport{
		team: t.Key(), role: role.Name, session: sess.Key(), sessionName: sess.Name,
		cause: cause, episode: episode, corr: corr,
	}
	c.busReports[corr] = r
	c.deliverBusReport(t, role, sess, r, now)
}

// retryBusReports sends again, at the next window, every report of this team
// whose publish failed.
func (c *Controller) retryBusReports(t *api.Team, now time.Time) {
	for _, r := range c.busReports {
		if r.team != t.Key() || !r.failed {
			continue
		}
		var role *api.Role
		for i := range t.Roles {
			if t.Roles[i].Name == r.role {
				role = &t.Roles[i]
			}
		}
		if role == nil {
			delete(c.busReports, r.corr)
			continue
		}
		if now.Sub(r.lastAttempt) < role.Shift.HandoffWindowOrDefault() {
			continue
		}
		sess, err := c.store.GetSession(r.session)
		if err != nil {
			sess = api.Session{Name: r.sessionName, Workspace: t.Workspace, Team: t.Name, Role: r.role}
		}
		c.deliverBusReport(t, role, sess, r, now)
	}
}

// deliverBusReport publishes one report on its leg and keeps the state for a
// retry. With no publisher there is nothing to send; a team with no supervisor
// role sends on the director leg when it is on, and no role publish at all.
func (c *Controller) deliverBusReport(t *api.Team, role *api.Role, sess api.Session, r *busReport, now time.Time) {
	done := func() { delete(c.busReports, r.corr) }
	if c.Publisher == nil || !addressable.MatchString(t.Workspace) || !addressable.MatchString(t.Name) {
		done()
		return
	}
	env := busEnvelope(t, role, sess, r, now)
	var err error
	var to string
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	switch {
	case hasSupervisorRole(t) && role.Name != supervisorRoleName:
		to = "the " + supervisorRoleName + " role"
		err = c.Publisher.PublishRoleInbox(ctx, t.Workspace, t.Name, supervisorRoleName, env, r.corr)
	case c.LeafUp != nil && c.LeafUp():
		to = "the director"
		env.Recipient.Address = directorAddress
		err = c.Publisher.PublishDirectorInbox(ctx, env, r.corr+"/director/0")
	default:
		done()
		return
	}
	r.lastAttempt = now
	if err != nil {
		if !r.failed {
			events.Emit(c.Events, events.Event{
				Kind:       events.KindShiftHandoffUndelivered,
				Severity:   events.SeverityWarning,
				Workspace:  t.Workspace,
				Team:       t.Name,
				Role:       role.Name,
				Session:    sess.Key(),
				Generation: sess.Generation,
				Message:    fmt.Sprintf("the bus-credential report for %s could not be published to %s: %v; marvel tries again at the next window", sess.Key(), to, err),
			})
			log.Printf("bus refusal: %s role %s: publish to %s: %v", t.Key(), role.Name, to, err)
		}
		r.failed = true
		return
	}
	done()
}

// busEnvelope is the report as a message: a request from marvel with authority
// none, the way handoff-missing sends. Its text holds the seat key, the team,
// the role, the cause code and the episode start, and nothing else.
func busEnvelope(t *api.Team, role *api.Role, sess api.Session, r *busReport, now time.Time) envelope.Envelope {
	window := role.Shift.HandoffWindowOrDefault()
	replyBy := now.Add(window)
	expires := replyBy.Add(window)
	text := fmt.Sprintf("bus-credential: seat %s in %s role %s reported %s, episode started %s.",
		sess.Key(), t.Key(), role.Name, r.cause, r.episode.UTC().Format(time.RFC3339))
	corr := r.corr
	return envelope.Envelope{
		SchemaVersion: 1,
		MessageID:     newULID(now),
		CorrelationID: &corr,
		Sender:        envelope.Sender{AgentID: escalationSender, Workspace: t.Workspace},
		Recipient:     envelope.Recipient{Address: fmt.Sprintf("role://%s/%s", t.Name, supervisorRoleName)},
		Performative:  envelope.PerformativeREQUEST,
		Authority:     &envelope.Authority{Strength: envelope.StrengthNone},
		Content:       envelope.Content{Type: envelope.TypeSignal, Data: text},
		SentAt:        now.UTC(),
		ReplyBy:       &replyBy,
		ExpiresAt:     &expires,
	}
}
