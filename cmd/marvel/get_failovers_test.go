package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

func TestPrintFailoversShowsOneRowPerPolicy(t *testing.T) {
	data, _ := json.Marshal([]api.Failover{
		{
			Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: api.FailoverModeDryRun, Team: "alpha",
			Accounts: []string{"ultra-a", "enterprise"}, Action: api.FailoverActionRelogin, Cooldown: 12 * time.Hour,
		},
		{
			Workspace: "demo", Name: "beta-off", Enabled: false, Mode: api.FailoverModeEnabled, Team: "beta", Roles: []string{"worker"},
			Accounts: []string{"a", "b"}, Action: api.FailoverActionRelogin,
		},
	})
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"POLICY", "SCOPE", "MODE", "ACCOUNTS", "alpha-off-ultra", "demo/alpha", "dry-run", "ultra-a,enterprise", "relogin", "beta-off", "demo/beta:worker", "disabled"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A name or account a manifest carried must not reach the terminal as a
// control sequence.
func TestPrintFailoversFiltersWhatItPrints(t *testing.T) {
	esc := "x\x1b[2J\u202E"
	data, _ := json.Marshal([]api.Failover{{Workspace: esc, Name: esc, Enabled: true, Mode: api.FailoverModeDryRun, Team: esc, Accounts: []string{esc}, Action: esc}})
	out := captureStdout(t, func() { _ = printFailovers(data) })
	if !strings.Contains(out, "x") {
		t.Fatalf("no row printed:\n%q", out)
	}
	if strings.ContainsAny(out, "\x1b\u202E") {
		t.Errorf("output carries a control sequence: %q", out)
	}
}

// HOLD says who holds the policy and which of its accounts are held, and when
// (design section 2.1: "a hold is shown in get failovers with who set it and
// when"). No hold prints a dash.
func TestPrintFailoversShowsTheHoldColumn(t *testing.T) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	data, _ := json.Marshal([]api.FailoverView{
		{
			Failover: api.Failover{Workspace: "demo", Name: "held-one", Enabled: true, Mode: api.FailoverModeDryRun, Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin},
			Hold:     &api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: "held-one", By: "mike", At: at},
		},
		{
			Failover:     api.Failover{Workspace: "demo", Name: "target-held", Enabled: true, Mode: api.FailoverModeDryRun, Team: "beta", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin},
			HeldAccounts: []api.FailoverHold{{Kind: api.FailoverHoldAccount, Name: "ultra-b", By: "sam", At: at}},
		},
		{Failover: api.Failover{Workspace: "demo", Name: "free", Enabled: true, Mode: api.FailoverModeDryRun, Team: "gamma", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin}},
	})
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], "HOLD") {
		t.Fatalf("want a header with HOLD and three rows:\n%s", out)
	}
	row := func(name string) string {
		for _, l := range lines {
			if strings.HasPrefix(l, name) {
				return l
			}
		}
		t.Fatalf("no row for %s:\n%s", name, out)
		return ""
	}
	if l := row("held-one"); !strings.Contains(l, "mike") || !strings.Contains(l, "2026-12-07T12:00:00Z") {
		t.Errorf("held-one row lacks who and when: %q", l)
	}
	if l := row("target-held"); !strings.Contains(l, "ultra-b") || !strings.Contains(l, "sam") {
		t.Errorf("target-held row lacks the held account and who: %q", l)
	}
	if l := row("free"); strings.Contains(l, "mike") || strings.Contains(l, "sam") {
		t.Errorf("free row shows a hold that is not its own: %q", l)
	}
}

func TestPrintFailoversFiltersTheHoldersName(t *testing.T) {
	esc := "x\x1b[2J\u202E"
	data, _ := json.Marshal([]api.FailoverView{{
		Failover: api.Failover{Workspace: "demo", Name: "p", Enabled: true, Mode: api.FailoverModeDryRun, Team: "alpha", Accounts: []string{"a", "b"}, Action: api.FailoverActionRelogin},
		Hold:     &api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: "p", By: esc, At: time.Now().UTC()},
	}})
	out := captureStdout(t, func() { _ = printFailovers(data) })
	if strings.ContainsAny(out, "\x1b\u202E") {
		t.Errorf("output carries a control sequence from the holder's name: %q", out)
	}
}

// A policy nothing holds prints a bare dash in the HOLD cell.
func TestHoldCellIsADashWhenNothingIsHeld(t *testing.T) {
	var tally undrawTally
	if got := holdCell(api.FailoverView{}, &tally); got != "-" {
		t.Errorf("holdCell with no hold = %q, want %q", got, "-")
	}
}
