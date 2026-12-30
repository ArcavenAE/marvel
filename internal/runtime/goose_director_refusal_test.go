package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// goose only logs "Failed to start extension" to its stderr file and runs on,
// so a director_command that cannot run would leave a seat that looks healthy
// and is off the bus. The launch is refused instead.
func TestGooseRefusesADirectorCommandThatCannotRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"missing":        filepath.Join(dir, "absent"),
		"not executable": plain,
		"a directory":    dir,
	}
	for name, command := range cases {
		for mode, mutate := range map[string]func(*api.Runtime){"headless": headless, "interactive": func(*api.Runtime) {}} {
			t.Run(name+" "+mode, func(t *testing.T) {
				t.Parallel()
				ctx := gooseContext(t, func(rt *api.Runtime) {
					mutate(rt)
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
			})
		}
	}
}
