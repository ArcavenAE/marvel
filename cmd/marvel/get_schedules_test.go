package main

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

var schedNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func schedFields(line string) []string { return strings.Fields(line) }

// The columns are the design's, in its order, and a role with no status yet
// prints a dash for every time, never a zero time.
func TestRenderScheduleTableColumnsAndNoStatus(t *testing.T) {
	out := renderScheduleTable([]api.ScheduleRow{
		{Workspace: "ws", Team: "t", Role: "r", Cron: "17 6 * * *", Timezone: "Etc/UTC", State: "pending"},
	}, schedNow)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("table is %d lines, want a header and one row:\n%s", len(lines), out)
	}
	want := "WORKSPACE TEAM ROLE CRON TZ STATE NEXT-FIRE LAST-RUN OUTCOME LAST-OK STALE BLOCKED"
	// CRON has spaces of its own, so compare the header with its whitespace collapsed.
	if got := strings.Join(schedFields(lines[0]), " "); got != want {
		t.Errorf("header = %q, want %q", got, want)
	}
	if strings.Contains(lines[1], "0001-01-01") {
		t.Errorf("a role with no status printed a zero time: %q", lines[1])
	}
	if !strings.Contains(lines[1], "pending") {
		t.Errorf("row %q does not show the state pending", lines[1])
	}
}

// Times print as a distance from now, in the style get already uses for AGE
// and resets: ahead with a plus, behind with "ago".
func TestRenderScheduleTableTimesAreRelative(t *testing.T) {
	out := renderScheduleTable([]api.ScheduleRow{{
		Workspace: "ws", Team: "t", Role: "r", Cron: "@hourly", Timezone: "Etc/UTC", State: "waiting",
		NextFireAt: schedNow.Add(2 * time.Hour), LastRunAt: schedNow.Add(-9 * time.Minute),
		Outcome: "succeeded", LastSucceededAt: schedNow.Add(-9 * time.Minute),
	}}, schedNow)
	for _, want := range []string{"+2h0m", "9m ago", "succeeded"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}

// While the cluster is paused or starting, the stored NEXT-FIRE carries a
// trailing question mark, as the account columns mark a stale reading.
func TestRenderScheduleTableMarksAnUncertainNextFire(t *testing.T) {
	out := renderScheduleTable([]api.ScheduleRow{{
		Workspace: "ws", Team: "t", Role: "r", Cron: "@hourly", Timezone: "Etc/UTC", State: "paused",
		NextFireAt: schedNow.Add(-time.Hour), NextFireUncertain: true,
	}}, schedNow)
	if !strings.Contains(out, "?") {
		t.Errorf("a paused row's NEXT-FIRE has no trailing ?:\n%s", out)
	}
	fresh := renderScheduleTable([]api.ScheduleRow{{
		Workspace: "ws", Team: "t", Role: "r", Cron: "@hourly", Timezone: "Etc/UTC", State: "waiting",
		NextFireAt: schedNow.Add(time.Hour),
	}}, schedNow)
	if strings.Contains(fresh, "?") {
		t.Errorf("a waiting row carries a ?:\n%s", fresh)
	}
}

// get schedules reads the daemon and prints the table; with no scheduled role
// it says so instead of printing a bare header.
func TestGetSchedulesPrintsTheTable(t *testing.T) {
	cannedDaemon(t, map[string]any{"schedule": []api.ScheduleRow{
		{Workspace: "ws", Team: "t", Role: "r", Cron: "17 6 * * *", Timezone: "Etc/UTC", State: "waiting", NextFireAt: time.Now().Add(time.Hour)},
	}})
	out, err := runGet(t, "schedules")
	if err != nil {
		t.Fatalf("get schedules: %v", err)
	}
	if !strings.HasPrefix(out, "WORKSPACE") || !strings.Contains(out, "waiting") {
		t.Errorf("get schedules printed %q, want the table", out)
	}
	cannedDaemon(t, map[string]any{"schedule": []api.ScheduleRow{}})
	out, err = runGet(t, "schedules")
	if err != nil || !strings.Contains(out, "no scheduled roles") {
		t.Errorf("empty get schedules = %q, %v, want a line saying no scheduled roles", out, err)
	}
}
