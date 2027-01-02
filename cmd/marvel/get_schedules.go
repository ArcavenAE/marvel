package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// printSchedules prints the get schedules table from the daemon's rows.
func printSchedules(data json.RawMessage) error {
	var rows []api.ScheduleRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Println("no scheduled roles")
		return nil
	}
	fmt.Print(renderScheduleTable(rows, time.Now()))
	return nil
}

// scheduleHeader is the get schedules header, one cell per column of
// scheduleCells.
var scheduleHeader = []string{"WORKSPACE", "TEAM", "ROLE", "CRON", "TZ", "STATE", "NEXT-FIRE", "LAST-RUN", "OUTCOME", "LAST-OK", "STALE", "BLOCKED"}

// scheduleCells is one scheduled role's row of the table. A time the role has
// not reached or not recorded prints a dash, never a zero time.
func scheduleCells(r api.ScheduleRow, now time.Time) []string {
	next := scheduleWhen(now, r.NextFireAt)
	if r.NextFireUncertain && next != "-" {
		next += "?"
	}
	stale := "no"
	if r.Stale {
		stale = "yes"
	}
	return []string{
		r.Workspace, r.Team, r.Role, r.Cron, r.Timezone, r.State, next,
		scheduleWhen(now, r.LastRunAt), orDash(r.Outcome), scheduleWhen(now, r.LastSucceededAt), stale, scheduleBlocked(r),
	}
}

// scheduleBlocked is the BLOCKED cell: the last run's cause, "-" where a
// measured run has none or no run is recorded, and "n/m" where the last run
// could not be measured.
func scheduleBlocked(r api.ScheduleRow) string {
	switch {
	case r.Outcome == "":
		return "-"
	case r.Blocked == nil:
		return "n/m"
	case r.Blocked.Cause == nil:
		return "-"
	}
	return fmt.Sprintf("%s:%s", r.Blocked.Cause.Kind, r.Blocked.Cause.Reason)
}

// renderScheduleTable is the get schedules table, one row per scheduled role.
// It is pure, split out so its cells can be asserted without a daemon.
func renderScheduleTable(rows []api.ScheduleRow, now time.Time) string {
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, strings.Join(scheduleHeader, "\t"))
	for _, r := range rows {
		_, _ = fmt.Fprintln(w, strings.Join(scheduleCells(r, now), "\t"))
	}
	_ = w.Flush()
	return buf.String()
}

// scheduleWhen renders a time as a distance from now in the form get uses for
// ages and resets: ahead with a plus, behind with "ago", and "now" inside a
// minute. A zero time is a dash.
func scheduleWhen(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := t.Sub(now)
	switch {
	case d > -time.Minute && d < time.Minute:
		return "now"
	case d > 0:
		return "+" + formatUntil(d)
	default:
		return formatUntil(-d) + " ago"
	}
}
