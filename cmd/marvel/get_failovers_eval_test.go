package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// get failovers shows what the last evaluation said: the account the scope is
// on, the decision, the reading it used and since when it has proposed (design
// section 4.1). A policy with no evaluation shows dashes.
func TestPrintFailoversShowsTheLastEvaluation(t *testing.T) {
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	pct := 95.0
	policy := api.Failover{Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: api.FailoverModeDryRun, Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin}
	other := policy
	other.Name = "idle"
	data, _ := json.Marshal([]api.FailoverView{
		{Failover: policy, Evaluation: &api.FailoverEvaluation{
			At: at, Decision: "propose: failover", On: "ultra-a", From: "ultra-a", To: "ultra-b",
			Percent: &pct, ReadAt: at.Add(-3 * time.Minute), ProposedSince: at.Add(-time.Hour),
		}},
		{Failover: other},
	})
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, want := range []string{"ON", "DECISION", "READING", "PROPOSED"} {
		if !slices.Contains(strings.Fields(lines[0]), want) {
			t.Errorf("header lacks %q: %s", want, lines[0])
		}
	}
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want a header and two rows:\n%s", len(lines), out)
	}
	for _, want := range []string{"propose: failover", "95% 3m", "2026-12-04T11:00:00Z"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("row lacks %q: %s", want, lines[1])
		}
	}
	if strings.Contains(lines[2], "propose") {
		t.Errorf("a policy with no evaluation shows one: %s", lines[2])
	}
}

// A policy with lines still to be written says so beside its decision.
func TestPrintFailoversShowsOwedLines(t *testing.T) {
	data := json.RawMessage(`[{"workspace":"demo","name":"owing","enabled":true,"team":"alpha","owed_lines":2,
		"evaluation":{"at":"2026-12-04T12:00:00Z","decision":"hold: below"}},
		{"workspace":"demo","name":"clean","enabled":true,"team":"alpha",
		"evaluation":{"at":"2026-12-04T12:00:00Z","decision":"hold: below"}}]`)
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "hold: below (2 lines owed)") {
		t.Errorf("want the first row to give its owed lines:\n%s", out)
	}
	if len(lines) == 3 && strings.Contains(lines[2], "owed") {
		t.Errorf("a policy that owes nothing says it does: %s", lines[2])
	}
}

// The sign shows with no decision to stand beside.
func TestPrintFailoversShowsOwedLinesWithNoEvaluation(t *testing.T) {
	data := json.RawMessage(`[{"workspace":"demo","name":"off","team":"alpha","owed_lines":1}]`)
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "- (1 line owed)") {
		t.Errorf("want the owed line beside a dash:\n%s", out)
	}
}
