package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// docs/design/per-seat-replace.md, tests 14 and 27: scale is refused while a
// per-seat replacement stands, and describe team shows each standing one.

func seedStandingReplacement(t *testing.T, d *Daemon) api.Replacement {
	t.Helper()
	r := api.Replacement{
		Predecessor: "scalemax/crew-pressured-g1-0",
		Successor:   "scalemax/crew-pressured-g1-1",
		Cause:       api.ShiftTriggerContextPressure,
		Reason:      "marker",
		Role:        "pressured",
		StartedAt:   time.Now().UTC().Add(-2 * time.Minute),
	}
	if err := d.store.UpdateTeam("scalemax/crew", func(live *api.Team) error {
		live.Replacements = map[string]api.Replacement{r.Predecessor: r}
		return nil
	}); err != nil {
		t.Fatalf("seed replacement: %v", err)
	}
	return r
}

// Test 14: the refusal keys on the entries, not on t.Shift, and names the
// standing replacement.
func TestScaleRefusedWhileReplacementStands(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	r := seedStandingReplacement(t, d)
	resp := d.handleScale(mustMarshal(t, daemonrpc.ScaleParams{TeamKey: "scalemax/crew", Role: "pressured", Replicas: 2}))
	if resp.Error == "" || !strings.Contains(resp.Error, "replacement") || !strings.Contains(resp.Error, r.Predecessor) {
		t.Fatalf("scale with a replacement standing: error = %q, want a refusal naming the replacement of %s", resp.Error, r.Predecessor)
	}
	if got := storedReplicas(t, d, "pressured"); got != 1 {
		t.Fatalf("stored replicas = %d after a refused scale, want 1", got)
	}
}

// Test 27: describe team shows each standing replacement with its predecessor,
// successor, cause and reason.
func TestDescribeTeamShowsStandingReplacements(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	const teamKey = "scalemax/crew"
	if out := describeTeam(t, d, teamKey); out["StandingReplacements"] != nil {
		t.Fatalf("a team with no replacement must have no block: %v", out["StandingReplacements"])
	}
	r := seedStandingReplacement(t, d)
	out := describeTeam(t, d, teamKey)
	rows, _ := out["StandingReplacements"].([]any)
	if len(rows) != 1 {
		t.Fatalf("StandingReplacements = %v, want one block", out["StandingReplacements"])
	}
	row, _ := rows[0].(map[string]any)
	if row["role"] != r.Role || row["predecessor"] != r.Predecessor || row["successor"] != r.Successor || row["cause"] != r.Cause || row["reason"] != r.Reason {
		t.Errorf("replacement block = %v, want role %s predecessor %s successor %s cause %s reason %s", row, r.Role, r.Predecessor, r.Successor, r.Cause, r.Reason)
	}
	age, _ := row["age"].(string)
	if !strings.HasPrefix(age, "2m") {
		t.Errorf("age = %q, want it to read 2m...", age)
	}
}

// D10: --session and --role are exclusive, and --role is left to its own path.
func TestShiftSessionAndRoleAreExclusive(t *testing.T) {
	d := newHandlerDaemon(t)
	if resp := applyManifest(t, d, scaleMaxAgeManifest); resp.Error != "" {
		t.Fatalf("apply: %s", resp.Error)
	}
	resp := d.handleShift(mustMarshal(t, daemonrpc.ShiftParams{TeamKey: "scalemax/crew", Role: "aged", Session: "scalemax/crew-aged-g1-0"}))
	if resp.Error == "" || !strings.Contains(resp.Error, "exclusive") {
		t.Fatalf("shift with both --session and --role: error = %q, want an exclusive refusal", resp.Error)
	}
}
