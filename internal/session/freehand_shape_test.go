package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	marvelruntime "github.com/arcavenae/marvel/internal/runtime"
)

// freehandLaunches is one launch of each kind the freehand adapter builds: the
// harness itself, in both modes, and each refusal.
func freehandLaunches(t *testing.T) map[string]string {
	t.Helper()
	guard := filepath.Join(t.TempDir(), "guard")
	if err := os.WriteFile(guard, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	off := false
	out := map[string]string{}
	for name, edit := range map[string]func(*marvelruntime.LaunchContext){
		"headless":    func(*marvelruntime.LaunchContext) {},
		"interactive": func(c *marvelruntime.LaunchContext) { c.Session.Runtime.Mode = "" },
		"stream sink": func(c *marvelruntime.LaunchContext) { c.StreamPath = "/tmp/a sink's path" },
		"quoted prompt": func(c *marvelruntime.LaunchContext) {
			c.Session.Runtime.Prompt = "it's \"done\"; $(true) & |\n#"
		},
		"command key source": func(c *marvelruntime.LaunchContext) {
			c.Session.Runtime.Command = "/opt/bin/wrapper"
			c.Session.Runtime.Freehand = &api.FreehandRuntime{Guard: guard, KeySource: api.FreehandKeyCommand}
		},
		"refused for the command": func(c *marvelruntime.LaunchContext) { c.Session.Runtime.Command = "true; freehand" },
		"refused for no prompt":   func(c *marvelruntime.LaunchContext) { c.Session.Runtime.Prompt = "" },
		"refused for tcc_deny":    func(c *marvelruntime.LaunchContext) { c.Role.TCCDeny = &off },
		"refused for the model":   func(c *marvelruntime.LaunchContext) { c.Session.Runtime.Args = []string{"--model", "x"} },
	} {
		rt := api.Runtime{
			Name: "freehand", Command: "freehand", Mode: api.RuntimeModeHeadless,
			Prompt: "review the change", Freehand: &api.FreehandRuntime{Guard: guard},
		}
		ctx := &marvelruntime.LaunchContext{
			Session:         &api.Session{Name: "squad-worker-g1-0", Workspace: "acme", Team: "squad", Role: "worker", Runtime: rt},
			Role:            &api.Role{Name: "worker", Runtime: rt},
			Team:            &api.Team{Name: "squad", Workspace: "acme"},
			Workspace:       &api.Workspace{Name: "acme"},
			HarnessHomePath: t.TempDir(),
			Placement:       api.PlacementLocalhost,
		}
		edit(ctx)
		res, err := (&marvelruntime.Freehand{}).Prepare(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = res.Command
	}
	return out
}

// Every freehand launch is one simple command.
func TestFreehandLaunchIsOneSimpleCommand(t *testing.T) {
	t.Parallel()
	for name, command := range freehandLaunches(t) {
		if issue := shapeIssue(command, true); issue != "" {
			t.Errorf("%s: the launch holds %s: %s", name, issue, command)
		}
	}
}

func TestFreehandPlannedLaunchStartsWithSandboxExec(t *testing.T) {
	t.Parallel()
	m := &Manager{SandboxExec: "/usr/bin/sandbox-exec"}
	for name, command := range freehandLaunches(t) {
		sess := &api.Session{Name: "squad-worker-g1-0", Workspace: "acme"}
		plan := &launchPlan{command: command, sandbox: &sandboxPlan{copyPath: filepath.Join(t.TempDir(), "deny.sb")}}
		m.wrapTCCOnly(sess, plan)
		if !strings.HasPrefix(plan.command, shellQuote("/usr/bin/sandbox-exec")+" -f ") {
			t.Errorf("%s: the planned launch does not start with sandbox-exec", name)
		}
	}
}
