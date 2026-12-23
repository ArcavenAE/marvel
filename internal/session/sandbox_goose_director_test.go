package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// gooseDirectorRig is a sandbox rig whose seat is a goose seat with its own
// director_command, beside a different director-mcp that PATH would find.
func gooseDirectorRig(t *testing.T, profileText string) (r *sandboxRig, sess *api.Session, command string) {
	t.Helper()
	r, onPath := shimRig(t, profileText)
	r.mgr.LookPath = func(name string) (string, error) {
		if name == "director-mcp" {
			return onPath, nil
		}
		return "", os.ErrNotExist
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	command = filepath.Join(dir, "director-mcp-own")
	writeFile(t, command, "#!/bin/sh\nexit 0\n", 0o755)
	sess = r.session()
	sess.Runtime = api.Runtime{
		Name: "goose", Command: r.harness,
		Goose: &api.GooseRuntime{Posture: api.GoosePostureAuto, DirectorCommand: command},
	}
	return r, sess, command
}

const shimProfile = "(version 1)\n(deny default)\n(allow process-exec (literal (param \"DIRECTOR_MCP_BIN\")))\n"

func TestSandboxGoosePassesTheRolesDirectorCommandAsTheShim(t *testing.T) {
	t.Parallel()
	r, sess, command := gooseDirectorRig(t, shimProfile)
	plan := r.mgr.planLaunch(sess)
	if plan.sandbox == nil {
		t.Fatalf("plan = %+v", plan)
	}
	plan.command = "'/m/marvel' 'x'"
	if fail := r.mgr.wrapInSandbox(sess, &plan); fail != nil {
		t.Fatal(fail.msg)
	}
	got := ""
	for _, m := range sandboxDParam.FindAllStringSubmatch(plan.command, -1) {
		if m[1] == "DIRECTOR_MCP_BIN" {
			got = m[2]
		}
	}
	if got != command {
		t.Errorf("DIRECTOR_MCP_BIN = %q, want the role's director_command %q", got, command)
	}
}

// A profile that does not name the parameter does not let the director run, and
// the seat would come up off the bus.
func TestSandboxGooseRefusesAProfileThatCannotRunTheDirector(t *testing.T) {
	t.Parallel()
	r, sess, _ := gooseDirectorRig(t, "(version 1)\n(deny default)\n")
	_, fail := r.mgr.resolveSandbox(sess)
	if fail == nil || !strings.Contains(fail.msg, "DIRECTOR_MCP_BIN") || !strings.Contains(fail.msg, "director_command") {
		t.Errorf("resolveSandbox failure = %+v, want a refusal naming DIRECTOR_MCP_BIN and director_command", fail)
	}
}
