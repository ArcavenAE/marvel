package team

import (
	"fmt"
	"log"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// finishedRowRetention is how long a finished row of a role out of service is
// kept after the controller first sees it finished
// (docs/design/reap-and-finished-seats.md, R4).
const finishedRowRetention = 7 * 24 * time.Hour

// finishedRow reports whether the row is only a record. A failed row can still
// hold a live pane (a health failure under restart_policy never, a role at
// max_restarts, a kill that did not take), and that one is still a seat.
func finishedRow(s api.Session) bool {
	return s.State.Finished() && s.PaneID == ""
}

// expireFinishedRows records when it first sees each finished row of the team,
// which is not when the run ended, and deletes those past finishedRowRetention whose role is out of service: gone
// from the manifest, or declared at replicas 0 with the row holding no slot.
// A role declared above 0 never loses a row to age. A role declared again
// after a removal loses the rows kept from it, so it starts clean. Sessions
// made by `marvel run` carry no generation and are the operator's. Age is read
// from the wall clock, so a forward jump of that clock can expire a row first
// seen shortly before it. Caller holds c.mu.
func (c *Controller) expireFinishedRows(t *api.Team) {
	now := c.nowUTC()
	for _, sess := range c.store.ListSessionsByTeam(t.Workspace, t.Name) {
		if sess.Generation == 0 || !finishedRow(sess) || isRetiring(t, sess.Key()) {
			continue
		}
		role := roleOf(t, sess.Role)
		if role != nil && sess.RoleRemoved {
			if err := c.sessMgr.DeleteAndReap(sess.Key()); err != nil {
				log.Printf("expire: delete %s, kept from the removal of role %s: %v", sess.Key(), sess.Role, err)
				continue
			}
			c.emitExpired(t, sess, "its role was declared again")
			continue
		}
		if sess.EndedAt.IsZero() {
			if err := c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
				live.EndedAt = now
				return nil
			}); err != nil {
				log.Printf("expire: record the end of %s: %v", sess.Key(), err)
				continue
			}
			sess.EndedAt = now
		}
		outOfService := role == nil || (role.Replicas == 0 && !c.holdsSlot(t, role, sess))
		if !outOfService || now.Sub(sess.EndedAt) < finishedRowRetention {
			continue
		}
		if err := c.sessMgr.DeleteAndReap(sess.Key()); err != nil {
			log.Printf("expire: delete %s: %v", sess.Key(), err)
			continue
		}
		why := "its role is at replicas 0"
		if role == nil {
			why = "its role was removed"
		}
		c.emitExpired(t, sess, why)
	}
}

// holdsSlot is the reconciler's slot rule for one row: a scheduled role's row
// holds a slot of its own firing only.
func (c *Controller) holdsSlot(t *api.Team, role *api.Role, sess api.Session) bool {
	if role.Schedule == nil {
		return api.OccupiesReplicaSlot(sess)
	}
	sched, _ := c.store.GetScheduleStatus(t.Workspace + "/" + t.Name + "/" + role.Name)
	return api.OccupiesFiringSlot(sess, sched.Firing)
}

func (c *Controller) emitExpired(t *api.Team, sess api.Session, why string) {
	row := fmt.Sprintf("deleted the %s row", sess.State)
	if !sess.EndedAt.IsZero() {
		row += " that ended " + sess.EndedAt.Format(time.RFC3339)
	}
	events.Emit(c.Events, events.Event{
		Kind:      events.KindSessionExpired,
		Severity:  events.SeverityInfo,
		Workspace: t.Workspace,
		Team:      t.Name,
		Role:      sess.Role,
		Session:   sess.Key(),
		Message:   row + ": " + why,
	})
}

// setRoleRemoved marks the row and reports whether it did.
func (c *Controller) setRoleRemoved(key string) bool {
	if err := c.store.UpdateSession(key, func(live *api.Session) error {
		live.RoleRemoved = true
		return nil
	}); err != nil {
		log.Printf("expire: mark %s kept: %v", key, err)
		return false
	}
	return true
}
