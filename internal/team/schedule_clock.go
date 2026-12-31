package team

import (
	"fmt"
	"log"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// scheduleGrace is how late a firing may start and still be on time when
// the schedule sets no starting_deadline. The reconciler ticks every two
// seconds, so a minute absorbs a slow tick; anything later, such as a
// daemon that was down, is a missed firing, which an unset
// starting_deadline does not catch up. The grace is for the first start
// only; it does not bound retries (api.SettleRun).
const scheduleGrace = time.Minute

// reconcileScheduleClock is the schedule clock (scheduled-runs section 2):
// for each scheduled role it computes the next due time, and when one
// arrives it advances the role's firing in the store. It never spawns. The
// reconciler sees the new firing in planRole, on this same tick, and
// spawns through the path every role uses. The only session it touches is
// a previous run that concurrency = replace kills.
func (c *Controller) reconcileScheduleClock(teams []api.Team) {
	now := c.nowUTC()
	for i := range teams {
		t := &teams[i]
		for j := range t.Roles {
			if t.Roles[j].Schedule != nil {
				c.stepScheduleClock(t, &t.Roles[j], now)
				c.killPastDeadline(t, &t.Roles[j], now)
			}
		}
	}
}

// clockStep is what one step of the clock decided, applied after the
// store update so nothing calls back into the store under its lock.
type clockStep struct {
	events []events.Event
	kill   []string
}

func (c *Controller) stepScheduleClock(t *api.Team, role *api.Role, now time.Time) {
	// While a covered role is hibernated its clock stands still, so the due time
	// stays where it was and the wake finds it: at most one catch-up inside
	// starting_deadline, otherwise schedule.missed, as after any other absence.
	if m := t.Hibernate; m != nil && m.State == api.HibernateHibernated && m.Covers(role.Name) {
		return
	}
	// A held role's clock starts nothing and replaces no run.
	if cannotStartAgain(role) {
		return
	}
	key := t.Workspace + "/" + t.Name + "/" + role.Name
	var live []string
	for _, s := range c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name) {
		if s.State.CountsAsAlive() {
			live = append(live, s.Key())
		}
	}
	withheld := c.roleWithheld(t, role.Name)
	// A run that would be replaced stays until its successor could start; the
	// firing is not advanced, so it is asked again on the next tick.
	if role.Definition != "" && c.wouldReplace(role, key, now, live, withheld) {
		for _, k := range live {
			if s, err := c.store.GetSession(k); err == nil && c.noSuccessor(s, role) {
				return
			}
		}
	}

	var step clockStep
	if _, err := c.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		step = clockStep{}
		return c.advanceFiring(t, role, st, now, live, withheld, &step)
	}); err != nil {
		log.Printf("warning: schedule clock %s: %v", key, err)
		return
	}
	for _, k := range step.kill {
		if err := c.sessMgr.Delete(k); err != nil {
			log.Printf("schedule: replace %s: %v", k, err)
		}
	}
	for _, ev := range step.events {
		events.Emit(c.Events, ev)
	}
}

// wouldReplace says whether this step would end a live run to start another: a
// firing is due, inside its starting deadline, and the schedule replaces. It
// changes nothing, so the clock is otherwise read as always, and a firing that
// waits past its deadline is reported as missed.
func (c *Controller) wouldReplace(role *api.Role, key string, now time.Time, live []string, withheld bool) bool {
	p := *role.Schedule
	st, ok := c.store.GetScheduleStatus(key)
	if !ok || len(live) == 0 || withheld || p.Suspend || st.Suspended || st.Frozen ||
		p.Concurrency != api.ScheduleConcurrencyReplace ||
		st.SpecKey != p.Cron+"|"+p.Timezone || st.NextDueAt.IsZero() || now.Before(st.NextFireAt) {
		return false
	}
	newest, missed, err := p.CatchUp(st.NextDueAt, now)
	if err != nil {
		return false
	}
	fireAt := newest
	if missed == 0 {
		fireAt = st.NextFireAt
	}
	deadline := p.StartingDeadline
	if deadline == 0 {
		deadline = scheduleGrace
	}
	return now.Sub(fireAt) <= deadline
}

func (c *Controller) drawJitter(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	if c.jitter != nil {
		return c.jitter(limit)
	}
	return rand.N(limit)
}

// advanceFiring is one step of the clock against the stored status. It
// reports whether it changed the status.
func (c *Controller) advanceFiring(t *api.Team, role *api.Role, st *api.ScheduleStatus, now time.Time, live []string, withheld bool, step *clockStep) bool {
	p := *role.Schedule
	// A schedule's first step after a resume may blame a miss on the suspend.
	// Taken here, before any early return, so a step that finds nothing due
	// still uses the window up.
	susSince, susEnd, inSuspend := c.suspended.take(t.Workspace + "/" + t.Name + "/" + role.Name)
	event := func(kind events.Kind, sev events.Severity, format string, args ...any) {
		step.events = append(step.events, events.Event{
			Kind: kind, Severity: sev,
			Workspace: t.Workspace, Team: t.Name, Role: role.Name,
			Message: fmt.Sprintf(format, args...),
		})
	}

	if p.Suspend {
		if st.Suspended {
			return false
		}
		st.Suspended = true
		event(events.KindScheduleSuspended, events.SeverityInfo, "suspended: no firing runs until suspend is cleared")
		return true
	}
	changed := false
	if st.Suspended {
		// Resuming recomputes from now: a suspended schedule catches
		// nothing up.
		st.Suspended = false
		st.SpecKey = ""
		event(events.KindScheduleSuspended, events.SeverityInfo, "resumed")
		changed = true
	}

	spec := p.Cron + "|" + p.Timezone
	if st.SpecKey != spec || st.NextDueAt.IsZero() {
		// First sight of this schedule, or a changed one: compute the next
		// due time from now and fire nothing in the past.
		next, err := p.NextFiring(now)
		if err != nil {
			log.Printf("schedule %s/%s/%s: %v", t.Workspace, t.Name, role.Name, err)
			return changed
		}
		st.SpecKey = spec
		c.setNextDue(st, p, now, next, event)
		return true
	}

	if now.Before(st.NextFireAt) {
		return changed
	}

	// Due. Skip past any due times the daemon slept through; the newest
	// is the one that may run. This runs under the store lock, so it must
	// not cost one step per due time: CatchUp steps by day, a few
	// milliseconds for a minutely schedule down a year.
	newest, missed, err := p.CatchUp(st.NextDueAt, now)
	if err != nil {
		log.Printf("schedule %s/%s/%s: %v", t.Workspace, t.Name, role.Name, err)
		return changed
	}
	fireAt := newest
	if missed == 0 {
		fireAt = st.NextFireAt
	}
	late := now.Sub(fireAt)
	next, err := p.NextFiring(newest)
	if err != nil {
		log.Printf("schedule %s/%s/%s: %v", t.Workspace, t.Name, role.Name, err)
		return changed
	}
	c.setNextDue(st, p, newest, next, event)

	deadline := p.StartingDeadline
	if deadline == 0 {
		deadline = scheduleGrace
	}
	if late > deadline {
		// A due time that fell inside a fleet suspend names it, so the miss is
		// not read as a daemon that was down.
		during := ""
		if inSuspend && !newest.Before(susSince) && !newest.After(susEnd) {
			during = " during a fleet suspend from " + susSince.Format(time.RFC3339)
		}
		event(events.KindScheduleMissed, events.SeverityWarning,
			"missed %d firing(s)%s; the newest, due %s, is %s late, past starting_deadline %s",
			missed+1, during, newest.Format(time.RFC3339), late.Round(time.Second), deadline)
		return true
	}
	id := api.FiringID(newest)
	switch {
	case st.Frozen:
		event(events.KindScheduleSkipped, events.SeverityWarning, "skipped firing %s: frozen by on_failure; marvel reset-health clears it", id)
		return true
	case withheld:
		event(events.KindScheduleSkipped, events.SeverityWarning, "skipped firing %s: withheld by the convergence posture (hold with nothing live) or by a resume on boot that left the role out; marvel converge starts it", id)
		return true
	}
	replaced := false
	if len(live) > 0 {
		switch p.Concurrency {
		case api.ScheduleConcurrencyAllow:
		case api.ScheduleConcurrencyReplace:
			step.kill = live
			replaced = true
		default:
			event(events.KindScheduleSkipped, events.SeverityInfo, "skipped firing %s: overlap, %d run(s) of an earlier firing still live (concurrency forbid)", id, len(live))
			return true
		}
	}

	st.Firing = id
	st.FiringDueAt = newest
	st.FiringCatchUp = missed > 0 || late > scheduleGrace
	st.FiringMissed = missed
	st.Attempts = 0
	st.RetryAfter = time.Time{}
	st.Settled = false

	var detail []string
	if st.FiringCatchUp {
		detail = append(detail, "catch-up")
	}
	if missed > 0 {
		detail = append(detail, fmt.Sprintf("missed %d", missed))
	}
	msg := fmt.Sprintf("firing %s, due %s", id, newest.Format(time.RFC3339))
	if len(detail) > 0 {
		msg += " (" + strings.Join(detail, ", ") + ")"
	}
	if replaced {
		event(events.KindScheduleReplaced, events.SeverityInfo, "%s; killed %d run(s) of an earlier firing (concurrency replace)", msg, len(live))
	} else {
		event(events.KindScheduleFired, events.SeverityInfo, "%s", msg)
	}
	return true
}

// setNextDue stores the next due time and its jittered start, and reports
// the daylight-saving facts design 2a asks for at every next-due
// computation: an offset change between from and next, and a zone that
// observes daylight saving without dst_ack.
func (c *Controller) setNextDue(st *api.ScheduleStatus, p api.SchedulePolicy, from, next time.Time, event func(events.Kind, events.Severity, string, ...any)) {
	st.NextDueAt = next
	st.NextFireAt = next.Add(c.drawJitter(p.Jitter))
	shift, observes := api.ScheduleZoneFacts(p.Timezone, from, next)
	if shift != "" {
		event(events.KindScheduleDSTShift, events.SeverityInfo, "%s; the next firing is %s", shift, next.Format(time.RFC3339))
	}
	if observes && !p.DSTAck {
		event(events.KindScheduleDSTUnacknowledged, events.SeverityWarning,
			"timezone %s observes daylight saving and the schedule has no dst_ack; it keeps firing in local time. Add dst_ack = true or use a fixed offset", p.Timezone)
	}
}

// killPastDeadline ends each live run of a scheduled role that has outlived
// the schedule's active_deadline. The run is a failed run (the kill records
// it failed, not cancelled), so retries and on_failure apply to it like
// any other failure. A goose run is skipped: its wrapper already kills at
// the same limit, and one kill should settle the run once.
//
// A run killed while its account reads limited is meant to be recorded
// limited, not failed (the limited row of the outcome table in
// docs/design/scheduled-runs.md). No limited outcome exists yet, so this
// records failed.
func (c *Controller) killPastDeadline(t *api.Team, role *api.Role, now time.Time) {
	p := role.Schedule
	if p.ActiveDeadline <= 0 || role.Runtime.Name == "goose" {
		return
	}
	for _, s := range c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name) {
		if !s.State.CountsAsAlive() || s.Firing == "" || now.Sub(s.CreatedAt) <= p.ActiveDeadline {
			continue
		}
		if err := c.sessMgr.KillPastDeadline(s.Key()); err != nil {
			log.Printf("schedule: deadline kill %s: %v", s.Key(), err)
		}
	}
}
