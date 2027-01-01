package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A record written before moves were dated has no end time to show.
func TestTheListingInventsNoEndTime(t *testing.T) {
	data, err := json.Marshal([]api.FailoverView{{
		Failover:    api.Failover{Workspace: "demo", Name: "alpha-off-ultra", Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin},
		MoveCleared: true,
		Move:        &api.FailoverMove{State: api.FailoverMoveDone, From: "ultra-a", To: "ultra-b", Roles: []string{"builder"}, Moved: []string{"builder"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "last move done") || strings.Contains(out, "0001-") || strings.Contains(out, "on ultra-b") {
		t.Errorf("output = %q, want the state alone", out)
	}
}
