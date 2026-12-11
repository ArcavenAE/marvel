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
