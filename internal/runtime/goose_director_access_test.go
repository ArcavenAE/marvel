package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A file can carry an execute bit that is not this user's. goose would fail to
// start it, log that, and run on off the bus.
func TestGooseRefusesADirectorCommandThisUserCannotRun(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root may run any file with an execute bit")
	}
	command := filepath.Join(t.TempDir(), "director")
	if err := os.WriteFile(command, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Execute for others only; the owner, who runs this test, has none.
	if err := os.Chmod(command, 0o601); err != nil {
		t.Fatal(err)
	}
	ctx := gooseContext(t, func(rt *api.Runtime) {
		rt.Goose = &api.GooseRuntime{Posture: api.GoosePostureAuto, DirectorCommand: command}
	})
	ctx.SandboxProfile = "/etc/marvel/goose.sb"
	res, err := (&Goose{}).Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if !strings.Contains(res.Command, "goose-refuse") || !strings.Contains(res.Command, "director-command") {
		t.Errorf("command %q is not the director-command refusal", res.Command)
	}
}
