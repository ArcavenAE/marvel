package session

import (
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/blocked"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
	"github.com/arcavenae/marvel/internal/usage"
)

// runTail is what a run record takes from a session's stream: the final
// assistant message, the denial count from the final result line, and the
// accountant's spend read just before the session's accounting retires.
//
// The result is the last assistant message rather than a field on
// session.ended, so the adapter event contract (contracts/schema) and
// everything that consumes it are unchanged. On claude the two carry the
// same text.
type runTail struct {
	result  string
	denials int
	spend   usage.Spend
	metered bool
	// endReason is the reason the harness's end event gave: for a goose run
	// ended by its watchdog, "watchdog: wall-clock" or "watchdog: idle".
	endReason string
	// endFailed is whether the last end event reported failure. A harness can
	// say so and still exit 0, as freehand does when a run stops early.
	endFailed bool
	// ended is whether an end event was seen and the whole stream folded;
	// endAt and refused are that event's time and refused calls.
	ended   bool
	endAt   time.Time
	refused []rtevents.PermissionDenial
	// refusalsRead is the end event's word that refused holds every one.
	refusalsRead bool
}

// spendReader is the accountant's per-session spend. Optional on the
// UsageObserver so a recorder in tests need not implement it.
type spendReader interface {
	SessionSpend(agentID string) (usage.Spend, bool)
}

// note keeps the parts of ev a run record needs. It runs on every event, and
// it copies the end event's fields, its refused calls included.
func (d *usageDrain) note(ev rtevents.Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch data := ev.Data.(type) {
	case rtevents.MessageData:
		if data.Role == "assistant" && data.Text != "" {
			d.tail.result = data.Text
		}
	case rtevents.SessionEndedData:
		d.tail.ended, d.tail.endAt = true, ev.TS
		d.tail.denials, d.tail.refused = 0, nil
		if data.Metering != nil {
			d.tail.denials = len(data.Metering.PermissionDenials)
			d.tail.refused = slices.Clone(data.Metering.PermissionDenials)
		}
		d.tail.refusalsRead = data.RefusalsRead
		d.tail.endReason = data.Reason
		d.tail.endFailed = data.ExitCode != 0
	}
}

// gooseStderrTail is the stderr tail a goose run's record keeps, and "" for a
// run on any other harness: only the goose reap fills stderr_tail. The reader
// has already replaced credential shapes. A failure to read it costs the tail,
// never the record, and the log line names no path content.
func (m *Manager) gooseStderrTail(sess api.Session) string {
	if sess.Runtime.Name != "goose" || sess.HarnessHome == "" {
		return ""
	}
	tail, err := runtime.GooseStderrTail(sess.HarnessHome)
	if err != nil {
		log.Printf("warning: session %s: goose stderr tail: %v", sess.Key(), err)
		return ""
	}
	return tail
}

// recordScheduledRun adds a session's run to its role's history when the
// role is on a schedule, settles it against the role's current firing
// (retries, on_failure), and emits run.succeeded, run.failed or
// run.cancelled, plus schedule.frozen when the run froze the schedule.
// The event carries status only, never the result text (scheduled-runs
// section 5). A session whose role is not scheduled records nothing.
func (m *Manager) recordScheduledRun(sess api.Session, outcome api.RunOutcome, exitStatus string, tail runTail) {
	var kind events.Kind
	// A goose run its wrapper ended at the wall-clock limit is a deadline
	// failure, which the per-tick kill leaves to the wrapper. The key is the
	// parser's end reason: the idle limit exits the same way and stays
	// run.failed.
	if outcome == api.RunFailed && sess.Runtime.Name == "goose" && tail.endReason == gooseWallClockReason {
		kind = events.KindRunDeadline
	}
	m.recordRun(sess, outcome, exitStatus, tail, kind)
}

// gooseWallClockReason is the end reason the goose parser gives a run its
// watchdog wrapper ended at the wall-clock limit, which is active_deadline.
const gooseWallClockReason = "watchdog: wall-clock"

// recordRun is recordScheduledRun with an event kind that replaces the
// outcome's own: a deadline kill is recorded failed and announced as
// run.deadline. An empty kind keeps the outcome's.
func (m *Manager) recordRun(sess api.Session, outcome api.RunOutcome, exitStatus string, tail runTail, kindOverride events.Kind) {
	team, err := m.store.GetTeam(sess.Workspace + "/" + sess.Team)
	if err != nil {
		return
	}
	var sched *api.SchedulePolicy
	for i := range team.Roles {
		if team.Roles[i].Name == sess.Role {
			sched = team.Roles[i].Schedule
			break
		}
	}
	if sched == nil {
		return
	}

	// The pane's exit status chose the outcome; an end event that reports
	// failure overrules a success, and the last text is then no result.
	var endedEarly string
	if outcome == api.RunSucceeded && tail.endFailed {
		outcome, tail.result = api.RunFailed, ""
		endedEarly = "; end event: " + rtevents.TruncateString(orNone(tail.endReason), 64)
	}

	rec := api.RunRecord{
		Session:    sess.Key(),
		StartedAt:  sess.CreatedAt,
		EndedAt:    m.now(),
		Firing:     sess.Firing,
		Outcome:    outcome,
		ExitStatus: exitStatus,
		Tokens: api.RunTokens{
			Prompt:       tail.spend.PromptTokens,
			Out:          tail.spend.Out,
			CostUSD:      tail.spend.CostUSD,
			CostReported: tail.spend.CostReported,
			Metered:      tail.metered,
		},
		PermissionDenials: tail.denials,
	}
	if reading, ok := m.streamReading(sess, tail); ok {
		rec.Blocked = &api.RunBlocked{Refusals: *reading.Refusals}
		if reading.Op == blocked.Set {
			cause := reading.Cause
			rec.Blocked.Cause = &cause
		}
	}
	rec.SetResult(tail.result)
	rec.SetStderrTail(m.gooseStderrTail(sess))

	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role
	bound := sched.HistoryBound()
	policy := *sched
	var froze bool
	if _, err := m.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		if rec.Firing != "" && rec.Firing == st.Firing {
			rec.DueAt = st.FiringDueAt
			rec.CatchUp = st.FiringCatchUp
		}
		st.AddRun(rec, bound)
		froze = st.SettleRun(rec, policy, rec.EndedAt)
		return true
	}); err != nil {
		log.Printf("warning: session %s: record run: %v", sess.Key(), err)
	}

	kind, sev := events.KindRunSucceeded, events.SeverityInfo
	switch outcome {
	case api.RunFailed:
		kind, sev = events.KindRunFailed, events.SeverityWarning
	case api.RunCancelled:
		kind = events.KindRunCancelled
	}
	tokens := "unmetered"
	if rec.Tokens.Metered {
		tokens = fmt.Sprintf("tokens prompt=%d out=%d", rec.Tokens.Prompt, rec.Tokens.Out)
	}
	msg := fmt.Sprintf("%s (exit %s%s) after %s; %s", outcome, orNone(exitStatus), endedEarly, rec.Duration().Round(time.Second), tokens)
	if outcome == api.RunCancelled {
		msg = fmt.Sprintf("cancelled by a kill after %s; %s", rec.Duration().Round(time.Second), tokens)
	}
	if kindOverride != "" {
		kind = kindOverride
		msg = fmt.Sprintf("ended after %s, past active_deadline %s; recorded %s; %s", rec.Duration().Round(time.Second), sched.ActiveDeadline, outcome, tokens)
	}
	if rec.PermissionDenials > 0 {
		msg += fmt.Sprintf("; %d permission denials", rec.PermissionDenials)
	}
	if froze {
		why := "with its retries used up"
		if endedEarly != "" {
			why = "and takes no retry"
		}
		events.Emit(m.Events, events.Event{
			Kind:      events.KindScheduleFrozen,
			Severity:  events.SeverityWarning,
			Workspace: sess.Workspace,
			Team:      sess.Team,
			Role:      sess.Role,
			Session:   sess.Key(),
			Message:   fmt.Sprintf("firing %s failed %s; on_failure = freeze stops the schedule until reset-health", rec.Firing, why),
		})
	}
	events.Emit(m.Events, events.Event{
		Kind:      kind,
		Severity:  sev,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   sess.Key(),
		Message:   msg,
	})
}

func orNone(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
