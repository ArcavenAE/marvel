package daemon

import (
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// scheduleState is the STATE word of a scheduled role, from a closed list where
// the first match wins (docs/design/2026-11-19-i638-marvel-read-verbs/design.md
// section 2 in aae-orc). held comes first and is set by scheduleRows from the
// role, since it is not on the status; this function gives the rest: starting, paused, suspended, frozen, retrying, firing, late,
// pending, waiting. have says whether a stored status exists; paused and
// starting are daemon facts the status does not carry. pending sits after
// suspended on purpose: a role applied with suspend = true keeps a zero
// NextDueAt, and an earlier pending would hide the suspension. late needs
// NextFireAt past by more than the reconcile interval, so a tick that has not
// yet run does not read late.
func scheduleState(st api.ScheduleStatus, have bool, now time.Time, paused, starting bool) string {
	switch {
	case starting:
		return "starting"
	case paused:
		return "paused"
	case have && st.Suspended:
		return "suspended"
	case have && st.Frozen:
		return "frozen"
	case have && st.Firing != "" && st.RetryAfter.After(now):
		return "retrying"
	case have && st.Firing != "" && !st.Settled:
		return "firing"
	case have && st.Firing == "" && !st.NextFireAt.IsZero() && now.Sub(st.NextFireAt) > ReconcileInterval:
		return "late"
	// pending and waiting do not overlap: waiting is a status with a due time.
	case !have || st.NextDueAt.IsZero():
		return "pending"
	default:
		return "waiting"
	}
}

// scheduleRows is the rows of `get schedules`: one per declared scheduled role,
// joined to its stored status by the same join describe team uses.
func (d *Daemon) scheduleRows(now time.Time) []api.ScheduleRow {
	paused := d.clusterSuspended()
	starting := d.adoptingSince.Load() != 0
	rows := []api.ScheduleRow{}
	for _, t := range d.store.ListTeams() {
		for _, role := range t.Roles {
			if role.Schedule == nil {
				continue
			}
			desc, st, have := d.joinScheduleStatus(t, role)
			row := api.ScheduleRow{
				Workspace: t.Workspace,
				Team:      t.Name,
				Role:      role.Name,
				Cron:      role.Schedule.Cron,
				Timezone:  role.Schedule.Timezone,
				State:     scheduleState(st, have, now, paused, starting),
				Stale:     desc.Stale,
			}
			// held is first in the list: a stored role that apply would now
			// refuse (api.Role.Held) is not started, so any other word would
			// promise a firing that is not coming.
			if role.Held != "" {
				row.State = "held"
			}
			row.NextFireUncertain = row.State == "paused" || row.State == "starting" || row.State == "held"
			if have {
				row.NextFireAt, row.NextDueAt, row.LastSucceededAt = st.NextFireAt, st.NextDueAt, st.LastSucceededAt
				if n := len(st.History); n > 0 {
					last := st.History[n-1]
					row.LastRunAt = last.StartedAt
					if row.LastRunAt.IsZero() {
						row.LastRunAt = last.EndedAt
					}
					row.Outcome = string(last.Outcome)
					row.Blocked = last.Blocked
				}
			}
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b api.ScheduleRow) int {
		if c := strings.Compare(a.Workspace, b.Workspace); c != 0 {
			return c
		}
		if c := strings.Compare(a.Team, b.Team); c != 0 {
			return c
		}
		return strings.Compare(a.Role, b.Role)
	})
	return rows
}
