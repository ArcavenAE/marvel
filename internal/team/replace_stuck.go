package team

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/arcavenae/marvel/contracts/go/envelope"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// The notice for a ready replacement pair whose predecessor will not die. The
// event is said once. The envelope goes to whoever can act on it, after the
// pass has visited every team: the publish runs under c.mu, so a pass makes at
// most maxStuckPublishesPerTick attempts, the longest waiting pair first.
// Recipients are chosen as handoff-missing chooses them
// (shift_handoff_legs.go); its code is not shared, so it behaves as before.

// maxStuckPublishesPerTick bounds the stuck-notice attempts of one pass, so a
// bus that does not answer costs a pass at most publishTimeout.
const maxStuckPublishesPerTick = 1

// stuckNotice is what has been said about one stuck pair. In memory only.
type stuckNotice struct {
	eventSaid bool
	legs      map[string]*stuckLegState // by recipient
	queued    uint64                    // place in line, 0 when not waiting
	noneSaid  string                    // the last reason logged for having nobody to tell
}

type stuckLegState struct {
	sent, failed bool
	lastAttempt  time.Time
	gateReady    bool // the bus gate's answer at the last attempt
}

// stuckDue is a pair waiting for this pass's publish.
type stuckDue struct{ team, predecessor string }

// stuckLeg is one recipient of a stuck notice.
type stuckLeg struct {
	key, address, msgID string
	publish             func(ctx context.Context, env envelope.Envelope, msgID string) error
}

// noteReplaceStuck says once that a ready pair stands past the shift timeout
// with its predecessor still not deleted, and queues the envelope for anyone
// not yet told. It deletes nothing and clears nothing: the retry goes on.
func (c *Controller) noteReplaceStuck(t *api.Team, e api.Replacement, pred api.Session, overdue bool) {
	if !overdue {
		return
	}
	if c.replaceStuck == nil {
		c.replaceStuck = make(map[string]*stuckNotice)
	}
	n := c.replaceStuck[e.Predecessor]
	if n == nil {
		n = &stuckNotice{legs: make(map[string]*stuckLegState)}
		c.replaceStuck[e.Predecessor] = n
	}
	if !n.eventSaid {
		c.emitReplaceEvent(t, e, pred, events.KindShiftReplaceStuck, events.SeverityWarning, c.stuckText(e))
		n.eventSaid = true
	}
	legs, none := c.stuckLegs(t, e)
	if none != "" && none != n.noneSaid {
		log.Printf("replace: %s: nobody is told that %s is stuck: %s", t.Key(), e.Predecessor, none)
	}
	n.noneSaid = none
	window := stuckRetryWindow(t, e)
	for _, leg := range legs {
		if c.stuckLegDue(n.legs[leg.key], window) {
			if n.queued == 0 {
				c.stuckSeq++
				n.queued = c.stuckSeq
			}
			c.stuckDue = append(c.stuckDue, stuckDue{team: t.Key(), predecessor: e.Predecessor})
			return
		}
	}
}

// publishStuckNotices sends the stuck notices the pass queued, up to the cap.
// Caller holds c.mu.
func (c *Controller) publishStuckNotices() {
	due := c.stuckDue
	c.stuckDue = nil
	place := func(d stuckDue) uint64 {
		if n := c.replaceStuck[d.predecessor]; n != nil {
			return n.queued
		}
		return 0
	}
	slices.SortStableFunc(due, func(a, b stuckDue) int { return cmp.Compare(place(a), place(b)) })
	budget := maxStuckPublishesPerTick
	for _, d := range due {
		n := c.replaceStuck[d.predecessor]
		if budget == 0 || n == nil {
			continue
		}
		t, err := c.store.GetTeam(d.team)
		if err != nil {
			continue
		}
		e, ok := t.Replacements[d.predecessor]
		if !ok {
			continue
		}
		window := stuckRetryWindow(&t, e)
		legs, _ := c.stuckLegs(&t, e)
		for _, leg := range legs {
			if budget == 0 {
				break
			}
			st := n.legs[leg.key]
			if !c.stuckLegDue(st, window) {
				continue
			}
			if st == nil {
				st = &stuckLegState{}
				n.legs[leg.key] = st
			}
			c.publishStuckLeg(&t, e, leg, st)
			budget--
			n.queued = 0 // to the back of the line
		}
	}
}

// stuckLegDue reports whether a recipient is to be tried now: never told, or
// refused at least a window ago, or refused while the bus gate was not ready
// and it is ready now (the handoff-missing retry rule).
func (c *Controller) stuckLegDue(st *stuckLegState, window time.Duration) bool {
	switch {
	case st == nil:
		return true
	case st.sent:
		return false
	case st.failed:
		return c.now().Sub(st.lastAttempt) >= window || (c.busReady() && !st.gateReady)
	}
	return true
}

func (c *Controller) busReady() bool {
	if c.BusGate == nil {
		return true
	}
	ready, _ := c.BusGate()
	return ready
}

// stuckRetryWindow is the role's handoff window: the notice has no window of its
// own, and this is the interval its supervisor already hears the role on.
func stuckRetryWindow(t *api.Team, e api.Replacement) time.Duration {
	for i := range t.Roles {
		if t.Roles[i].Name == e.Role {
			return t.Roles[i].Shift.HandoffWindowOrDefault()
		}
	}
	return api.DefaultShiftHandoffWindow
}

func (c *Controller) stuckText(e api.Replacement) string {
	return fmt.Sprintf("cause=%s: the successor %s is ready but %s is still not deleted after %s; the delete is retried each tick and nothing else is touched",
		e.Cause, e.Successor, e.Predecessor, c.shiftTimeout())
}

// stuckLegs is who can act on the pair now, or why nobody can. A team's
// supervisor role is told; with none declared, the director. A stuck supervisor
// seat is never told of itself: the other running supervisor seats of its team,
// the supervisor roles of the workspace's other teams and the director are.
func (c *Controller) stuckLegs(t *api.Team, e api.Replacement) (legs []stuckLeg, none string) {
	switch {
	case c.Publisher == nil:
		return nil, "no managed bus"
	case !addressable.MatchString(t.Workspace) || !addressable.MatchString(t.Name):
		return nil, "team name not addressable"
	}
	corr := stuckCorrelation(t, e)
	role := func(team, msgID string) stuckLeg {
		return stuckLeg{
			key: "role/" + team, address: fmt.Sprintf("role://%s/%s", team, supervisorRoleName), msgID: msgID,
			publish: func(ctx context.Context, env envelope.Envelope, id string) error {
				return c.Publisher.PublishRoleInbox(ctx, t.Workspace, team, supervisorRoleName, env, id)
			},
		}
	}
	supervisorSeat := e.Role == supervisorRoleName
	if supervisorSeat {
		for _, s := range c.store.ListSessionsByTeamRole(t.Workspace, t.Name, supervisorRoleName) {
			if s.State != api.SessionRunning || s.Key() == e.Predecessor || !addressable.MatchString(s.Name) {
				continue
			}
			legs = append(legs, stuckLeg{
				key: "seat/" + s.Name, address: fmt.Sprintf("agent://%s/%s", t.Name, s.Name), msgID: corr + "/seat/" + s.Name,
				publish: func(ctx context.Context, env envelope.Envelope, id string) error {
					return c.Publisher.PublishSeatInbox(ctx, t.Workspace, t.Name, s.Name, env, id)
				},
			})
		}
		for _, other := range c.store.ListTeams() {
			if other.Workspace != t.Workspace || other.Name == t.Name || !addressable.MatchString(other.Name) || !hasSupervisorRole(&other) {
				continue
			}
			for _, s := range c.store.ListSessionsByTeamRole(other.Workspace, other.Name, supervisorRoleName) {
				if s.State == api.SessionRunning {
					legs = append(legs, role(other.Name, corr+"/role/"+other.Name))
					break
				}
			}
		}
	} else if hasSupervisorRole(t) {
		return []stuckLeg{role(t.Name, corr)}, ""
	}
	if c.directorOn() {
		legs = append(legs, stuckLeg{
			key: "director", address: directorAddress, msgID: corr + "/director",
			publish: c.Publisher.PublishDirectorInbox,
		})
	}
	if len(legs) == 0 {
		return nil, "no supervisor to tell and the director leg is off"
	}
	return legs, ""
}

// stuckCorrelation is the same on every send about one pair.
func stuckCorrelation(t *api.Team, e api.Replacement) string {
	return fmt.Sprintf("replace-stuck/%s/%s/%d", t.Workspace, e.Predecessor, e.StartedAt.Unix())
}

// publishStuckLeg sends one REQUEST signal and records what became of it. An
// envelope the bus can never take is tried once a window like any other failure.
func (c *Controller) publishStuckLeg(t *api.Team, e api.Replacement, leg stuckLeg, st *stuckLegState) {
	now := c.nowUTC()
	corr := stuckCorrelation(t, e)
	replyBy := now.Add(c.shiftTimeout())
	expires := replyBy.Add(c.shiftTimeout())
	env := envelope.Envelope{
		SchemaVersion: 1,
		MessageID:     newULID(now),
		CorrelationID: &corr,
		Sender:        envelope.Sender{AgentID: escalationSender, Workspace: t.Workspace},
		Recipient:     envelope.Recipient{Address: leg.address},
		Performative:  envelope.PerformativeREQUEST,
		Authority:     &envelope.Authority{Strength: envelope.StrengthNone},
		Content: envelope.Content{Type: envelope.TypeSignal, Data: fmt.Sprintf(
			"replace-stuck: in %s role %s the replacement of %s by %s is past the shift timeout; the successor is ready and the predecessor is not deleted (%s). Check why the kill fails, or delete %s by hand.",
			t.Key(), e.Role, e.Predecessor, e.Successor, c.stuckText(e), e.Predecessor)},
		SentAt:    now.UTC(),
		ReplyBy:   &replyBy,
		ExpiresAt: &expires,
	}
	st.lastAttempt, st.gateReady = c.now(), c.busReady()
	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	if err := leg.publish(ctx, env, leg.msgID); err != nil {
		if !st.failed {
			log.Printf("replace: %s: publish replace-stuck for %s to %s: %v", t.Key(), e.Predecessor, leg.address, err)
		}
		st.failed = true
		return
	}
	st.sent, st.failed = true, false
}
