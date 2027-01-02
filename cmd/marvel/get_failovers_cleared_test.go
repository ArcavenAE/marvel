package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// After clear the old places and the old advice are gone from the listing.
func TestPrintFailoversShowsOnlyTheEndOfAClearedMove(t *testing.T) {
	data, err := json.Marshal([]api.FailoverView{{
		Failover:    api.Failover{Workspace: "demo", Name: "alpha-off-ultra", Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin},
		MoveCleared: true,
		Move: &api.FailoverMove{
			State: api.FailoverMoveStopped, From: "ultra-a", To: "ultra-b", Roles: []string{"builder"}, Moved: []string{"builder"},
			Detail: "the policy is held; run marvel failover clear", EndedAt: time.Date(2027, 1, 1, 12, 30, 0, 0, time.UTC),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "last move stopped, ended 2027-01-01T12:30:00Z") || strings.Contains(out, "on ultra-b") || strings.Contains(out, "held") {
		t.Errorf("output = %q, want the state and the end time alone", out)
	}
}

func TestTheClearHelpSaysWhenAMoveCanBeProposedAgain(t *testing.T) {
	help := strings.Join(strings.Fields(failoverCmd().Long), " ")
	want := "after the cooldown and, with the default limit of one move in a window, not before the recorded reset"
	if !strings.Contains(help, want) {
		t.Errorf("help lacks %q:\n%s", want, help)
	}
}
