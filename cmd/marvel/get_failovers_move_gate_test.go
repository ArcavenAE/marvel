package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// listedMove is what get failovers prints below the table for a move.
func listedMove(t *testing.T, m *api.FailoverMove) string {
	t.Helper()
	data, err := json.Marshal([]api.FailoverView{{
		Failover: api.Failover{Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: api.FailoverModeEnabled, Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin},
		Move:     m,
	}})
	if err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := printFailovers(data); err != nil {
			t.Fatal(err)
		}
	})
	_, line, found := strings.Cut(out, "last move ")
	if !found {
		t.Fatalf("no move is listed:\n%s", out)
	}
	return line
}

func runningMove() *api.FailoverMove {
	return &api.FailoverMove{
		Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", From: "ultra-a", To: "ultra-b",
		Roles: []string{"builder", "tester", "supervisor"}, Moved: []string{"builder"}, State: api.FailoverMoveRunning,
	}
}

// A role whose shift has begun is on neither account for sure. One only asked
// for its handoff is still on the first.
func TestTheListingNamesTheRoleInHandApart(t *testing.T) {
	m := runningMove()
	m.Step = "tester"
	if line := listedMove(t, m); !strings.Contains(line, "on ultra-a: tester, supervisor") {
		t.Errorf("asked only: %q, want tester still on ultra-a", line)
	}
	m.ShiftedAt = time.Now()
	line := listedMove(t, m)
	if !strings.Contains(line, "on ultra-a: supervisor") || !strings.Contains(line, "on ultra-b: builder") {
		t.Errorf("shifted: %q, want builder on ultra-b and only supervisor on ultra-a", line)
	}
	if strings.Count(line, "tester") != 1 || strings.Contains(line, "on ultra-b: builder, tester") {
		t.Errorf("shifted: %q, want tester named once, apart from both", line)
	}
}

// A fault's detail already says where each role is, so it is not said again.
func TestTheListingSaysAFaultsPlacesOnce(t *testing.T) {
	m := runningMove()
	m.State, m.Detail = api.FailoverMoveFault, "no handoff from tester; on ultra-b: builder; on ultra-a: tester, supervisor"
	line := listedMove(t, m)
	if strings.Count(line, "on ultra-b:") != 1 || !strings.Contains(line, m.Detail) {
		t.Errorf("fault: %q, want its detail alone", line)
	}
}

// Names in a stored record are drawn like every other cell.
func TestTheListingDrawsTheMovesNames(t *testing.T) {
	m := runningMove()
	m.Roles = []string{"buil\x1b[2Jder"}
	m.Moved = nil
	if line := listedMove(t, m); strings.Contains(line, "\x1b") {
		t.Errorf("a control character reached the terminal: %q", line)
	}
}
