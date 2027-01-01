package team

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The role step of a relogin move (aae-orc-4kpzt, design section 5.1): ask
// every seat of a role for its handoff without shifting, report each written,
// missing or waiting, then shift the role once all are written. The executor
// in internal/daemon calls it.

// failoverNotice leads the handoff ask of a move.
const failoverNotice = "marvel is about to move this role to another login and restart this seat. Write your handoff"

// RoleHandoffs is where the handoffs asked of a role's seats stand, by session
// key.
type RoleHandoffs struct{ Written, Missing, Waiting []string }

// stepSeatGone reports whether the seat a request asked is no longer there: its
// row is gone or not alive, or a newer session took its name.
func (c *Controller) stepSeatGone(req api.ShiftRequest) bool {
	sess, err := c.store.GetSession(req.Session)
	return err != nil || !sess.State.CountsAsAlive() || !sess.CreatedAt.Before(req.RequestedAt)
}

// superseded reports whether the role no longer declares what req was asked
// under.
func superseded(role *api.Role, req api.ShiftRequest) bool {
	return req.Superseded || role == nil || role.Shift == nil ||
		role.Shift.Handoff != req.AskedHandoff || role.Shift.HandoffMarker != req.AskedMarker
}

// written reports whether every request of the role is answered under what it
// declares now, and names one that is not.
func written(t *api.Team, role *api.Role, name string) (string, bool) {
	reqs := stepRequests(t, name)
	for _, key := range slices.Sorted(maps.Keys(reqs)) {
		if req := reqs[key]; !req.HandoffWritten || superseded(role, req) {
			return key, false
		}
	}
	return "", true
}

// stepRequests are the role's failover requests, by session key.
func stepRequests(t *api.Team, role string) map[string]api.ShiftRequest {
	out := map[string]api.ShiftRequest{}
	for key, req := range t.ShiftRequests {
		if req.Role == role && req.Cause == api.HandoffCauseFailover {
			out[key] = req
		}
	}
	return out
}

// stepSeats are the role's live seats, in session key order: the store lists
// them in none, and a refusal stops at the first seat it names.
func (c *Controller) stepSeats(t *api.Team, role string) []api.Session {
	seats := withoutRetiring(t, aliveSessions(c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role)))
	slices.SortFunc(seats, func(a, b api.Session) int { return strings.Compare(a.Key(), b.Key()) })
	return seats
}

// stepRole is the team and the role when a step may run on it.
func (c *Controller) stepRole(teamKey, name string) (api.Team, *api.Role, error) {
	t, err := c.store.GetTeam(teamKey)
	if err != nil {
		return t, nil, fmt.Errorf("get team %s: %w", teamKey, err)
	}
	role := roleOf(&t, name)
	switch why, standing := ReplacementRefusal(&t); {
	case role == nil:
		return t, nil, fmt.Errorf("team %s: role %s not found", teamKey, name)
	case role.Shift == nil || role.Shift.Handoff == "":
		return t, nil, fmt.Errorf("team %s: role %s declares no handoff", teamKey, name)
	case t.Shift.Phase != api.ShiftNone:
		return t, nil, fmt.Errorf("team %s: shift already in progress (phase: %s)", teamKey, t.Shift.Phase)
	case standing:
		return t, nil, fmt.Errorf("team %s: %s", teamKey, why)
	case t.Pruning != nil:
		return t, nil, fmt.Errorf("team %s is being pruned", teamKey)
	case t.Hibernate.Covers(name):
		return t, nil, fmt.Errorf("team %s: role %s is hibernated", teamKey, name)
	case cannotStartAgain(role):
		return t, nil, fmt.Errorf("team %s: role %s %s", teamKey, name, whyNotStarted(*role))
	}
	return t, role, nil
}

// AskRoleHandoffs asks every live seat of the role for a handoff, without
// shifting. A second call asks only the seats not yet asked, a restarted one
// included. A max-age or context-pressure request is taken over. A request of
// any other cause but failover on a live seat, an operator's or a bus
// repair's among them, refuses the step before anyone is asked. A seat whose
// handoff path cannot be read is not asked: the call stops there with an error
// naming it.
func (c *Controller) AskRoleHandoffs(teamKey, roleName string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, role, err := c.stepRole(teamKey, roleName)
	if err != nil {
		return err
	}
	seats := c.stepSeats(&t, roleName)
	if len(seats) == 0 {
		return fmt.Errorf("team %s: role %s has no live seat to ask", teamKey, roleName)
	}
	if err := c.heldForAnother(&t, teamKey, seats); err != nil {
		return err
	}
	now := c.nowUTC()
	cond := api.ShiftCondition{On: api.HandoffCauseFailover}
	ask := handoffAsk{notice: failoverNotice, origin: NoticeFailover, detail: "asked ahead of an account move"}
	for _, sess := range seats {
		key := sess.Key()
		if req, ok := t.ShiftRequests[key]; ok && req.Cause == api.HandoffCauseFailover && !c.stepSeatGone(req) && !superseded(role, req) {
			continue
		}
		// What is at the path now answers an earlier ask, or none. It is
		// read before the notice goes, so a quick seat is not refused, and
		// before an earlier request is dropped, so a refusal keeps it.
		over, err := handoffThere(role.Shift.Handoff, sess)
		if err != nil {
			return fmt.Errorf("team %s: %s is not asked: %w", teamKey, key, err)
		}
		ask.handoff, ask.marker, ask.over = role.Shift.Handoff, role.Shift.HandoffMarker, over
		c.dropShiftRequest(&t, key, "")
		c.requestHandoff(&t, role, cond, sess, ask, now)
		if req, ok := t.ShiftRequests[key]; !ok || req.Cause != api.HandoffCauseFailover {
			return fmt.Errorf("team %s: the handoff ask of %s was not recorded", teamKey, key)
		}
	}
	return nil
}

// heldForAnother refuses a step over a live seat that already holds a request
// the step may not take over: dropping the step would not bring it back.
func (c *Controller) heldForAnother(t *api.Team, teamKey string, seats []api.Session) error {
	for _, sess := range seats {
		req, ok := t.ShiftRequests[sess.Key()]
		if !ok || c.stepSeatGone(req) {
			continue
		}
		switch req.Cause {
		case api.ShiftTriggerMaxAge, api.ShiftTriggerContextPressure, api.HandoffCauseFailover:
		default:
			return fmt.Errorf("team %s: %s holds a %s request; the role is not asked", teamKey, sess.Key(), req.Cause)
		}
	}
	return nil
}

// handoffThere is the version of the file at the seat's handoff path, zero
// when there is nothing there. Not being able to tell is an error.
func handoffThere(template string, sess api.Session) (api.HandoffFile, error) {
	path, err := handoffPath(template, sess)
	if err != nil {
		return api.HandoffFile{}, fmt.Errorf("work out its handoff path: %w", err)
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return api.HandoffFile{}, nil
	case err != nil:
		return api.HandoffFile{}, fmt.Errorf("read its handoff path: %w", err)
	}
	return handoffFile(info), nil
}

// record keeps what a step learned of one asked seat, and reports whether it
// was stored.
func (c *Controller) record(t *api.Team, role *api.Role, req api.ShiftRequest) bool {
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		if cur, ok := live.ShiftRequests[req.Session]; ok {
			cur.HandoffWritten, cur.Escalated, cur.EscalatedAt = req.HandoffWritten, req.Escalated, req.EscalatedAt
			cur.Superseded = req.Superseded
			live.ShiftRequests[req.Session] = cur
		}
		return nil
	}); err != nil {
		log.Printf("shift: %s role %s: record the asked handoff: %v", t.Key(), role.Name, err)
		return false
	}
	t.ShiftRequests[req.Session] = req
	return true
}

// advanceStepRequest reads the marker of one asked seat. It never shifts: it
// records the handoff as written, or as missing when the window ends, and
// either answer stays while the declaration it was asked under does. The
// window is judged at a read: a complete handoff found at the first read
// after it counts as written, since a late handoff is safer kept than thrown
// away.
func (c *Controller) advanceStepRequest(t *api.Team, role *api.Role, req api.ShiftRequest, now time.Time) {
	if req.Superseded || c.stepSeatGone(req) {
		return
	}
	// An apply may have changed or taken away the role's handoff since the
	// ask. The answer, given or not, was for the old one: the seat is missing
	// until it is asked again.
	if superseded(role, req) {
		req.Superseded, req.HandoffWritten = true, false
		if c.record(t, role, req) {
			log.Printf("shift: %s session %s: role %s no longer declares the handoff asked for; missing", t.Key(), req.Session, role.Name)
		}
		return
	}
	if req.HandoffWritten {
		return
	}
	sess, err := c.store.GetSession(req.Session)
	if err != nil {
		return
	}
	if req.Escalated {
		c.deliverHandoffMissing(t, role, sess, now)
		c.repeatHandoffMissing(t, role, sess, req, now)
		return
	}
	path, pathErr := handoffPath(role.Shift.Handoff, sess)
	var read handoffProbeResult
	var haveRead bool
	if pathErr == nil {
		// A file's time may be coarser than the ask's, so the bound is the
		// whole second, and AskedOver refuses what was there before.
		read, haveRead = c.handoffProbes.completeOver(sess.Key(), path, role.Shift.HandoffMarker, req.RequestedAt.Truncate(time.Second), req.AskedOver, now)
	}
	window := role.Shift.HandoffWindowOrDefault()
	switch {
	case haveRead && read.complete:
		req.HandoffWritten = true
	case now.Sub(req.RequestedAt) < window:
		return
	case pathErr == nil && (!haveRead || read.startedAt.Before(req.RequestedAt.Add(window))):
		return // wait for a read begun after the window
	default:
		req.Escalated = true
		req.EscalatedAt = now
	}
	if !c.record(t, role, req) {
		return
	}
	if req.Escalated {
		c.deliverHandoffMissing(t, role, sess, now)
		c.emitHandoffMissing(t, role, sess, t.ShiftRequests[req.Session], now, false, false)
	}
}

// RoleHandoffsOf reports the asked handoffs of a role. A seat that is gone is
// missing, whatever it wrote.
func (c *Controller) RoleHandoffsOf(teamKey, role string) RoleHandoffs {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out RoleHandoffs
	t, err := c.store.GetTeam(teamKey)
	if err != nil {
		return out
	}
	declared := roleOf(&t, role)
	reqs := stepRequests(&t, role)
	for _, key := range slices.Sorted(maps.Keys(reqs)) {
		switch req := reqs[key]; {
		case c.stepSeatGone(req), superseded(declared, req):
			out.Missing = append(out.Missing, key)
		case req.HandoffWritten:
			out.Written = append(out.Written, key)
		case req.Escalated:
			out.Missing = append(out.Missing, key)
		default:
			out.Waiting = append(out.Waiting, key)
		}
	}
	return out
}

// ShiftAskedRole shifts the role once every asked handoff is written and every
// live seat of the role was asked. On a refusal the requests are kept.
func (c *Controller) ShiftAskedRole(teamKey, roleName string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, role, err := c.stepRole(teamKey, roleName)
	if err != nil {
		return err
	}
	reqs := stepRequests(&t, roleName)
	if len(reqs) == 0 {
		return fmt.Errorf("team %s: role %s has no seat asked for a handoff", teamKey, roleName)
	}
	for key, req := range reqs {
		if !req.HandoffWritten || c.stepSeatGone(req) || superseded(role, req) {
			return fmt.Errorf("team %s: the handoff of %s is not written", teamKey, key)
		}
	}
	for _, sess := range c.stepSeats(&t, roleName) {
		if _, ok := reqs[sess.Key()]; !ok {
			return fmt.Errorf("team %s: %s was not asked for a handoff", teamKey, sess.Key())
		}
	}
	// An apply does not take c.mu, so the answers are judged again under the
	// store's lock, as the shift is stored.
	stillWritten := func(live *api.Team) error {
		if key, ok := written(live, roleOf(live, roleName), roleName); !ok {
			return fmt.Errorf("team %s: the handoff of %s is not written", teamKey, key)
		}
		return nil
	}
	if err := c.initiateShiftIfLocked(teamKey, roleName, stillWritten); err != nil {
		return fmt.Errorf("shift the asked role: %w", err)
	}
	return nil
}

// DropRoleHandoffs drops the handoffs asked of a role's seats, so its triggers
// may ask them again. Nothing shifts.
func (c *Controller) DropRoleHandoffs(teamKey, role string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.store.GetTeam(teamKey)
	if err != nil {
		return fmt.Errorf("get team %s: %w", teamKey, err)
	}
	for _, key := range slices.Sorted(maps.Keys(stepRequests(&t, role))) {
		c.dropShiftRequest(&t, key, "failover handoff dropped")
		if _, left := t.ShiftRequests[key]; left {
			log.Printf("shift: %s session %s: failover request not dropped", teamKey, key)
			return fmt.Errorf("team %s: the request of %s was not dropped", teamKey, key)
		}
	}
	// An earlier failed write can leave a dropped request in the file with
	// nothing left to drop here. This write changes nothing when the file is
	// current, and saves the drop when it is not.
	if err := c.store.UpdateTeam(teamKey, func(*api.Team) error { return nil }); err != nil {
		return fmt.Errorf("team %s: the dropped requests were not saved: %w", teamKey, err)
	}
	return nil
}
