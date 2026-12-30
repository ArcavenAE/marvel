package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
)

// countdownForm matches the days-and-hours countdown formatUntil prints for a
// time far ahead.
var countdownForm = regexp.MustCompile(`\d+d\d+h`)

func budgetAccountRows() []admission.Row {
	// Far ahead on purpose: a countdown to it always reads in days, so the guard
	// below keeps its teeth whatever day the test runs.
	resets := time.Date(2099, 12, 3, 2, 0, 0, 0, time.UTC)
	return []admission.Row{
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-", Account: "claude fresh - h1",
			AccountWindow: "seven_day", Reading: "fresh", Observed: 40, ResetsAt: &resets, ReadingAgeSeconds: 180,
			Note: "reading from ws/a at 2026-12-01T20:00:00Z",
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "reset-passed", Account: "claude passed - h2",
			AccountWindow: "five_hour", Reading: "stale", Observed: 97, ResetsAt: &resets, ReadingAgeSeconds: 7200,
			Note: "reading from ws/b at 2026-12-01T18:00:00Z",
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "unknown", Account: "claude none - h3",
			AccountWindow: "-", Reading: "none", Note: "no reading received for this account",
		},
	}
}

func tableLine(t *testing.T, table, sub string) string {
	t.Helper()
	for _, l := range strings.Split(table, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	t.Fatalf("no row for %q:\n%s", sub, table)
	return ""
}

// RESETS is an absolute UTC time, and no account row prints a countdown.
func TestRenderBudgetTableAbsoluteResetsAndAge(t *testing.T) {
	table := renderBudgetTable(budgetAccountRows())
	header := strings.Fields(strings.Split(table, "\n")[0])
	for _, want := range []string{"AGE", "RESETS"} {
		found := false
		for _, h := range header {
			found = found || h == want
		}
		if !found {
			t.Fatalf("header %v lacks %s", header, want)
		}
	}
	fresh := tableLine(t, table, "claude fresh")
	if !strings.Contains(fresh, "2099-12-03T02:00:00Z") {
		t.Errorf("fresh row lacks the absolute reset time: %q", fresh)
	}
	if !strings.Contains(fresh, "3m") {
		t.Errorf("fresh row lacks its reading age: %q", fresh)
	}
	for _, l := range strings.Split(table, "\n") {
		if strings.Contains(l, string(api.DimAccountWindow)) && countdownForm.MatchString(l) {
			t.Errorf("account row prints a countdown: %q", l)
		}
	}
}

// A passed reset never shows its old percent as current.
func TestRenderBudgetTableResetPassedAndUnknown(t *testing.T) {
	table := renderBudgetTable(budgetAccountRows())
	passed := tableLine(t, table, "claude passed")
	if !strings.Contains(passed, "reset-passed") {
		t.Errorf("passed row lacks its state: %q", passed)
	}
	if strings.Contains(passed, " 97%") && !strings.Contains(passed, "last") {
		t.Errorf("passed row shows 97%% as current: %q", passed)
	}
	unknown := tableLine(t, table, "claude none")
	if !strings.Contains(unknown, "unknown") || strings.Contains(unknown, "%") {
		t.Errorf("unknown row = %q, want the word unknown and no percent", unknown)
	}
}

// -o json for budgets prints each window's resets_at in RFC3339.
func TestRenderBudgetsOutputJSON(t *testing.T) {
	out, err := renderBudgetsOutput(budgetAccountRows(), "json")
	if err != nil {
		t.Fatalf("renderBudgetsOutput: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("not json: %v\n%s", err, out)
	}
	if len(rows) != 3 || rows[0]["resets_at"] != "2099-12-03T02:00:00Z" || rows[0]["reading_age_seconds"] != float64(180) {
		t.Errorf("rows = %v, want resets_at RFC3339 and reading_age_seconds", rows)
	}
}

func TestCheckGetOutputAcceptsBudgets(t *testing.T) {
	if err := checkGetOutput("budgets", "json"); err != nil {
		t.Errorf("get budgets -o json: %v", err)
	}
}
