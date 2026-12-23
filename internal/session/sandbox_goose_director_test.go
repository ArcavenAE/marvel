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

// Naming the parameter is not enough: it has to be in a rule that lets the
// program run.
func TestSandboxGooseRefusesAParameterNotInAnExecAllow(t *testing.T) {
	t.Parallel()
	const head = "(version 1)\n(deny default)\n"
	for name, rule := range map[string]string{
		"only in a deny":         `(deny process-exec (literal (param "DIRECTOR_MCP_BIN")))`,
		"only in a read allow":   `(allow file-read* (literal (param "DIRECTOR_MCP_BIN")))`,
		"only inside a string":   `(allow process-exec (literal "(param \"DIRECTOR_MCP_BIN\")"))`,
		"only in a comment":      `; (allow process-exec (literal (param "DIRECTOR_MCP_BIN")))`,
		"an allow inside a text": `(deny file-write* (literal "(allow process-exec") (literal (param "DIRECTOR_MCP_BIN")))`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess, _ := gooseDirectorRig(t, head+rule+"\n")
			_, fail := r.mgr.resolveSandbox(sess)
			if fail == nil || !strings.Contains(fail.msg, "director_command") {
				t.Errorf("resolveSandbox failure = %+v, want a refusal naming director_command", fail)
			}
		})
	}
}

// The forms a profile may use to let the director run.
func TestSandboxGooseAcceptsAnExecAllowOfTheParameter(t *testing.T) {
	t.Parallel()
	const head = "(version 1)\n(deny default)\n"
	for name, rule := range map[string]string{
		"among other literals":    `(allow process-exec (literal "/bin/a") (literal (param "DIRECTOR_MCP_BIN")))`,
		"every process operation": `(allow process* (literal (param "DIRECTOR_MCP_BIN")))`,
		"with two operations":     "(allow file-read* process-exec\n  (literal (param \"DIRECTOR_MCP_BIN\")))",
		"after a read allow":      "(allow file-read* (literal (param \"DIRECTOR_MCP_BIN\")))\n(allow process-exec* (literal (param \"DIRECTOR_MCP_BIN\")))",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess, _ := gooseDirectorRig(t, head+rule+"\n")
			if _, fail := r.mgr.resolveSandbox(sess); fail != nil {
				t.Errorf("resolveSandbox refused: %s", fail.msg)
			}
		})
	}
}

// Some profiles that do let the program run are still refused, because marvel
// reads only one shape of rule. The message has to give that shape, not say
// that the parameter is named nowhere.
func TestSandboxGooseRefusalGivesTheLineToAdd(t *testing.T) {
	t.Parallel()
	const head = "(version 1)\n(deny default)\n"
	const line = `(allow process-exec (literal (param "DIRECTOR_MCP_BIN")))`
	for name, rule := range map[string]string{
		"a modifier before the operation": `(allow (with report) process-exec (literal (param "DIRECTOR_MCP_BIN")))`,
		"a name defined first":            "(define d (param \"DIRECTOR_MCP_BIN\"))\n(allow process-exec (literal d))",
		"no allow at all":                 "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess, _ := gooseDirectorRig(t, head+rule+"\n")
			_, fail := r.mgr.resolveSandbox(sess)
			if fail == nil {
				t.Fatal("resolveSandbox accepted the profile, want a refusal")
			}
			if !strings.Contains(fail.msg, line) {
				t.Errorf("message %q does not give the line %s", fail.msg, line)
			}
		})
	}
}
