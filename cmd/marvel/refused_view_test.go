package main

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// I-872 S4: a seat refused for presenting no token reads in HEALTH, whatever
// its healthcheck type, and the default sessions view says how many.

func refusedSeat(name string, health api.HealthState, cause string) api.Session {
	return api.Session{
		Name: name, Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		HealthState: health, RefusedCause: cause, RefusedCount: 3,
	}
}

func TestTheHealthCellShowsARefusalForAProcessAliveRole(t *testing.T) {
	for _, tc := range []struct {
		health api.HealthState
		want   string
	}{
		{api.HealthAlive, "alive (refused: token-file-missing)"},
		{api.HealthHealthy, "healthy (refused: token-file-missing)"},
		{"", "unknown (refused: token-file-missing)"},
	} {
		table := renderSessionTable([]api.Session{refusedSeat("agent-0", tc.health, "token-file-missing")})
		if got := column(t, table, "HEALTH"); got != tc.want {
			t.Errorf("HEALTH for health %q = %q, want %q", tc.health, got, tc.want)
		}
	}
}

func TestTheDefaultSessionsViewNotesRefusedSeats(t *testing.T) {
	clean := refusedSeat("agent-0", api.HealthHealthy, "")
	clean.RefusedCount = 0
	if out := sessionsView(t, []api.Session{clean}, "", fitOptions{}); strings.Contains(out, "REFUSED") {
		t.Errorf("a view with no refused seat prints a REFUSED line:\n%s", out)
	}

	seats := []api.Session{
		refusedSeat("agent-1", api.HealthAlive, "token-file-missing"),
		refusedSeat("agent-2", api.HealthAlive, "token-file-present"),
		clean,
	}
	out := sessionsView(t, seats, "", fitOptions{})

	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "REFUSED") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("REFUSED lines = %d, want 1:\n%s", len(lines), out)
	}
	for _, want := range []string{"2 seats", "token-file-missing 1", "token-file-present 1"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("REFUSED line %q does not contain %q", lines[0], want)
		}
	}
}

// The refusal suffix sits beside the other advisories and does not displace
// them, and an unhealthy seat reads it too.
func TestTheHealthCellShowsRefusalBesideStalledAndForUnhealthy(t *testing.T) {
	stalled := refusedSeat("agent-0", api.HealthHealthy, "token-file-missing")
	stalled.ActivityState = api.ActivityStalled
	if got := column(t, renderSessionTable([]api.Session{stalled}), "HEALTH"); got != "healthy (stalled) (refused: token-file-missing)" {
		t.Errorf("HEALTH = %q, want both advisories", got)
	}
	unhealthy := refusedSeat("agent-1", api.HealthUnhealthy, "token-dir-missing")
	if got := column(t, renderSessionTable([]api.Session{unhealthy}), "HEALTH"); got != "unhealthy (refused: token-dir-missing)" {
		t.Errorf("HEALTH = %q, want the suffix on an unhealthy seat", got)
	}
	// A seat that is not running keeps no suffix: its last refusal is not news.
	gone := refusedSeat("agent-2", api.HealthUnhealthy, "token-file-missing")
	gone.State = api.SessionFailed
	if got := column(t, renderSessionTable([]api.Session{gone}), "HEALTH"); strings.Contains(got, "refused") {
		t.Errorf("HEALTH = %q for a failed seat, want no refusal suffix", got)
	}
}
