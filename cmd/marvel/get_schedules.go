package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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

// renderScheduleTable is the get schedules table, one row per scheduled role.
// It is pure, split out so its cells can be asserted without a daemon. A time
// the role has not reached or not recorded prints a dash, never a zero time.
func renderScheduleTable(rows []api.ScheduleRow, now time.Time) string {
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "WORKSPACE\tTEAM\tROLE\tCRON\tTZ\tSTATE\tNEXT-FIRE\tLAST-RUN\tOUTCOME\tLAST-OK\tSTALE")
	for _, r := range rows {
		next := scheduleWhen(now, r.NextFireAt)
		if r.NextFireUncertain && next != "-" {
			next += "?"
		}
		stale := "no"
		if r.Stale {
			stale = "yes"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Workspace, r.Team, r.Role, r.Cron, r.Timezone, r.State, next,
			scheduleWhen(now, r.LastRunAt), orDash(r.Outcome), scheduleWhen(now, r.LastSucceededAt), stale)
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
