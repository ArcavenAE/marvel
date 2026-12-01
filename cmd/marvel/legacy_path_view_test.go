package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// I-872 S6: a seat cast before the recorded-path change reads legacy-path in
// HEALTH, and describe says it should be re-cast. The legacy mark replaces the
// token-not-held suffix for that seat, because the daemon cannot restore its
// token in place and the seat's remedy is the re-cast.

func TestTheHealthCellShowsALegacyPathSeat(t *testing.T) {
	for _, mark := range []string{"legacy-path", "legacy-path-unknown", "legacy-path-unconfirmed"} {
		s := refusedSeat("agent-0", api.HealthAlive, "")
		s.RefusedCount = 0
		s.LegacyPath = mark
		s.SecretRepairFailed = "token-not-held"
		table := renderSessionTable([]api.Session{s})
		want := "alive (" + mark + ")"
		if got := column(t, table, "HEALTH"); got != want {
			t.Errorf("HEALTH for mark %q = %q, want %q", mark, got, want)
		}
	}
}

func TestDescribeSessionRecommendsAReCastForALegacyPathSeat(t *testing.T) {
	raw, err := json.Marshal(api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, LegacyPath: "legacy-path",
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := withSecretRepairs(raw)
	if err != nil {
		t.Fatalf("withSecretRepairs: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	note, _ := got["legacy_path_note"].(string)
	if !strings.Contains(note, "re-cast") {
		t.Errorf("legacy_path_note = %q, want a re-cast recommendation", note)
	}
}

// The re-cast note stands on its own: a legacy seat that has had no restore
// still gets it, and one that has had a restore gets the note beside the summary.
func TestTheReCastNoteComesBesideTheRepairSummary(t *testing.T) {
	raw, err := json.Marshal(api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, LegacyPath: "legacy-path",
		SecretRepairs: 1, SecretRepairCause: "missing",
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := withSecretRepairs(raw)
	if err != nil {
		t.Fatalf("withSecretRepairs: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if note, _ := got["legacy_path_note"].(string); !strings.Contains(note, "re-cast") {
		t.Errorf("legacy_path_note = %q, want a re-cast recommendation beside the repair summary", note)
	}
	if got["secret_repairs_summary"] == nil {
		t.Errorf("secret_repairs_summary is missing: %v", got)
	}
}
