package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// RB2 of docs/design/resume-on-boot.md section 2.1: `marvel apply` is a non-start
// writer of the posture, so it clears a carried prior posture. Apply is its own
// writer in this package, apart from converge and wake in package team.
func TestHandleApplyClearsThePriorPosture(t *testing.T) {
	d := newHandlerDaemon(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if resp := applyWithRoot(t, d, workDirManifestYAML, root); resp.Error != "" {
		t.Fatalf("first apply: %s", resp.Error)
	}
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if err := d.store.UpdateTeam("placed/crew", func(live *api.Team) error {
		live.ConvergencePosture = api.PostureHold
		live.PostureSource = api.PostureSourceStart
		live.PriorPosture = &api.PriorPosture{Posture: api.PostureConverge, Source: api.PostureSourceOperator, SetAt: t0}
		return nil
	}); err != nil {
		t.Fatalf("seed the prior posture: %v", err)
	}

	if resp := applyWithRoot(t, d, workDirManifestYAML, root); resp.Error != "" {
		t.Fatalf("second apply: %s", resp.Error)
	}
	team, err := d.store.GetTeam("placed/crew")
	if err != nil {
		t.Fatal(err)
	}
	if team.PriorPosture != nil {
		t.Errorf("PriorPosture after apply = %+v, want nil", *team.PriorPosture)
	}
}
