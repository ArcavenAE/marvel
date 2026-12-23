package runtime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

const bedrockKey = "AWS_BEARER_TOKEN_BEDROCK"

// executable writes a shell script a test can run and returns its path.
func executable(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// freehandContext is a headless freehand launch that nothing refuses. mutate
// edits the runtime before the launch is built.
func freehandContext(t *testing.T, mutate func(rt *api.Runtime)) *LaunchContext {
	t.Helper()
	ctx := testContext()
	ctx.Session.Runtime = api.Runtime{
		Name:     "freehand",
		Command:  "freehand",
		Mode:     api.RuntimeModeHeadless,
		Prompt:   "review the change",
		Freehand: &api.FreehandRuntime{Guard: executable(t, t.TempDir(), "guard", "exit 0")},
	}
	if mutate != nil {
		mutate(&ctx.Session.Runtime)
	}
	ctx.Role.Runtime = ctx.Session.Runtime
	ctx.Role.Permissions = ""
	ctx.HarnessHomePath = t.TempDir()
	ctx.Placement = api.PlacementLocalhost
	return ctx
}

func prepareFreehand(t *testing.T, ctx *LaunchContext) *LaunchResult {
	t.Helper()
	res, err := (&Freehand{}).Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return res
}

// runLaunch runs a launch command as tmux would, with a stand-in freehand first
// on PATH that records its arguments, and only env set. ran is false when the
// stand-in never started.
func runLaunch(t *testing.T, command string, env ...string) (code int, stderr string, args []string, ran bool) {
	t.Helper()
	bin := t.TempDir()
	record := filepath.Join(bin, "args")
	executable(t, bin, "freehand", `for a in "$@"; do printf '%s\n' "$a"; done > `+shellQuote(record))
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin"}, env...)
	var errOut strings.Builder
	cmd.Stderr = &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run launch: %v", err)
	}
	raw, rerr := os.ReadFile(record)
	if rerr != nil {
		return code, errOut.String(), nil, false
	}
	return code, errOut.String(), strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"), true
}

func flagValues(args []string, flag string) []string {
	var out []string
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			out = append(out, args[i+1])
		} else if v, ok := strings.CutPrefix(a, flag+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

func assertRefused(t *testing.T, ctx *LaunchContext, reason string) {
	t.Helper()
	res := prepareFreehand(t, ctx)
	code, stderr, _, ran := runLaunch(t, res.Command, bedrockKey+"=stand-in")
	if code != 78 || ran {
		t.Errorf("exit %d, harness ran %v; want exit 78 and no harness", code, ran)
	}
	want := "marvel: freehand launch refused: " + reason + "\n"
	// A refused route also says which models have one.
	if reason == "model-route" {
		want += "models with a route: openai.gpt-oss-*, openai.gpt-5.4 and later (each may start with us.); " +
			"the adapter sets --provider, --api-base and --api-key-env itself\n"
	}
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestFreehandRefusals(t *testing.T) {
	t.Parallel()
	off := false
	plain := t.TempDir()
	notExec := filepath.Join(plain, "guard")
	if err := os.WriteFile(notExec, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := func(path string) func(*api.Runtime) {
		return func(rt *api.Runtime) { rt.Freehand = &api.FreehandRuntime{Guard: path} }
	}
	args := func(a ...string) func(*api.Runtime) {
		return func(rt *api.Runtime) { rt.Args = a }
	}
	env := func(k, v string) func(*api.Runtime) {
		return func(rt *api.Runtime) { rt.Env = map[string]string{k: v} }
	}
	tests := []struct {
		name   string
		mutate func(*api.Runtime)
		adjust func(*LaunchContext)
		want   string
	}{
		{"no prompt", func(rt *api.Runtime) { rt.Prompt = "" }, nil, "no-prompt"},
		{"empty home", nil, func(c *LaunchContext) { c.HarnessHomePath = "" }, "relative-root"},
		{"relative home", nil, func(c *LaunchContext) { c.HarnessHomePath = "rel/home" }, "relative-root"},
		{"permissions plan", nil, func(c *LaunchContext) { c.Role.Permissions = "plan" }, "permission-mode"},
		{"permissions auto", nil, func(c *LaunchContext) { c.Role.Permissions = "auto" }, "permission-mode"},
		{"projected policy", nil, func(c *LaunchContext) { c.Role.Policy = "supervisor-contract" }, "permission-mode"},
		{"no freehand table", func(rt *api.Runtime) { rt.Freehand = nil }, nil, "no-guard"},
		{"guard unset", guard(""), nil, "no-guard"},
		{"guard relative", guard("guard"), nil, "no-guard"},
		{"guard missing", guard(filepath.Join(plain, "absent")), nil, "no-guard"},
		{"guard not executable", guard(notExec), nil, "no-guard"},
		{"guard is a directory", guard(plain), nil, "no-guard"},
		{"tcc deny off", nil, func(c *LaunchContext) { c.Role.TCCDeny = &off }, "tcc-deny-off"},
		{"role sets the home", env("FREEHAND_HOME", "/elsewhere"), nil, "role-env-conflict"},
		{"claude model", args("--model", "us.anthropic.claude-sonnet-4-6"), nil, "model-route"},
		{"unknown model", args("--model=moonshot.kimi-k3"), nil, "model-route"},
		{"gpt below 5.4", args("--model", "us.openai.gpt-5.2"), nil, "model-route"},
		{"model named twice", args("--model", "openai.gpt-oss-120b-1:0", "--model", "us.openai.gpt-5.6-sol"), nil, "model-route"},
		{"model flag with no value", args("--model"), nil, "model-route"},
		{"provider", args("--provider", "anthropic"), nil, "model-route"},
		{"api base", args("--api-base=https://example.invalid"), nil, "model-route"},
		{"key variable", args("--api-key-env", "OTHER"), nil, "model-route"},
		{"shortened provider", args("--prov", "anthropic"), nil, "model-route"},
		// A resumed session keeps the API it was started with: freehand
		// ignores --provider, --api-base and --api-key-env for it.
		{"continue", args("--continue"), nil, "resume"},
		{"continue short", args("-c"), nil, "resume"},
		{"continue bundled", args("-cp"), nil, "resume"},
		{"continue shortened", args("--cont"), nil, "resume"},
		{"resume", args("--resume"), nil, "resume"},
		{"resume joined", args("--resume=20261223-000000-abcdef"), nil, "resume"},
		{"resume shortened", args("--res", "20261223"), nil, "resume"},
		{"fork", args("--fork"), nil, "resume"},
		{"fork long name", args("--fork-session"), nil, "resume"},
		{"shortened model", args("--mod=us.openai.gpt-5.6-sol"), nil, "model-route"},
		{"region that is not a region", env("AWS_REGION", "x.invalid/y"), nil, "model-route"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := freehandContext(t, tc.mutate)
			if tc.adjust != nil {
				tc.adjust(ctx)
			}
			assertRefused(t, ctx, tc.want)
		})
	}
}

// An empty permissions value and bypassPermissions pass, and so does an
// interactive role with no prompt.
func TestFreehandLaunchesWhatItDoesNotRefuse(t *testing.T) {
	t.Parallel()
	for name, adjust := range map[string]func(*LaunchContext){
		"no permissions":    func(*LaunchContext) {},
		"bypassPermissions": func(c *LaunchContext) { c.Role.Permissions = "bypassPermissions" },
		"interactive, no prompt": func(c *LaunchContext) {
			c.Session.Runtime.Mode, c.Session.Runtime.Prompt = "", ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := freehandContext(t, nil)
			adjust(ctx)
			code, stderr, _, ran := runLaunch(t, prepareFreehand(t, ctx).Command, bedrockKey+"=stand-in")
			if code != 0 || !ran {
				t.Errorf("exit %d, ran %v, stderr %q; want the harness to run", code, ran, stderr)
			}
		})
	}
}

// The launch command checks the key itself, and the pane starts with the name
// blank so an inherited value never counts.
func TestFreehandWithoutAKeyNeverStartsTheHarness(t *testing.T) {
	t.Parallel()
	res := prepareFreehand(t, freehandContext(t, nil))
	if v, set := res.Env[bedrockKey]; !set || v != "" {
		t.Errorf("Env[%s] = %q (set %v), want set and empty", bedrockKey, v, set)
	}
	for name, env := range map[string][]string{"unset": nil, "empty": {bedrockKey + "="}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, stderr, _, ran := runLaunch(t, res.Command, env...)
			if code != 78 || ran || stderr != "marvel: freehand launch refused: no-credential\n" {
				t.Errorf("exit %d, ran %v, stderr %q; want 78, no harness, no-credential", code, ran, stderr)
			}
		})
	}
}

func TestFreehandRoutesByModel(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	const east = "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"
	for name, tc := range map[string]struct {
		args                  []string
		region                string
		model, provider, base string
	}{
		"default":        {nil, "", "openai.gpt-oss-120b-1:0", "openai-chat", east},
		"gpt-oss named":  {[]string{"--model", "openai.gpt-oss-20b-1:0"}, "", "openai.gpt-oss-20b-1:0", "openai-chat", east},
		"gpt 5.4":        {[]string{"--model", "us.openai.gpt-5.4"}, "", "us.openai.gpt-5.4", "openai-responses", east},
		"gpt 6":          {[]string{"--model=us.openai.gpt-6.3-sol"}, "", "us.openai.gpt-6.3-sol", "openai-responses", east},
		"another region": {nil, "eu-west-2", "openai.gpt-oss-120b-1:0", "openai-chat", "https://bedrock-runtime.eu-west-2.amazonaws.com/openai/v1"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := freehandContext(t, func(rt *api.Runtime) {
				rt.Args = tc.args
				if tc.region != "" {
					rt.Env = map[string]string{"AWS_REGION": tc.region}
				}
			})
			res := prepareFreehand(t, ctx)
			code, stderr, args, ran := runLaunch(t, res.Command, bedrockKey+"=stand-in")
			if code != 0 || !ran {
				t.Fatalf("exit %d, ran %v, stderr %q", code, ran, stderr)
			}
			for flag, want := range map[string]string{
				"--model": tc.model, "--provider": tc.provider, "--api-base": tc.base, "--api-key-env": bedrockKey,
			} {
				if got := flagValues(args, flag); !slices.Equal(got, []string{want}) {
					t.Errorf("%s = %v, want [%s]", flag, got, want)
				}
			}
		})
	}
}

func TestFreehandHeadlessLaunchLine(t *testing.T) {
	t.Parallel()
	ctx := freehandContext(t, nil)
	ctx.StreamPath = filepath.Join(t.TempDir(), "sink")
	res := prepareFreehand(t, ctx)
	if res.Env["FREEHAND_HOME"] != ctx.HarnessHomePath {
		t.Errorf("FREEHAND_HOME = %q, want the private home", res.Env["FREEHAND_HOME"])
	}
	if !strings.HasSuffix(res.Command, " < '/dev/null' > "+shellQuote(ctx.StreamPath)) {
		t.Errorf("command does not close stdin and fill the sink: %s", res.Command)
	}
	_, _, args, _ := runLaunch(t, res.Command, bedrockKey+"=stand-in")
	if !slices.Contains(args, "--json") {
		t.Errorf("args = %q, want --json", args)
	}
	if got := flagValues(args, "-p"); !slices.Equal(got, []string{"review the change"}) {
		t.Errorf("-p = %v", got)
	}
	if res.FirstPrompt == (FirstPrompt{}) {
		t.Error("the launch records no first prompt")
	}
}

// The adapter owns --api-base, so a test sets the address here and no role can.
// Not parallel: it swaps a package variable.
func TestFreehandBaseAddressCanBeSetByAGoTest(t *testing.T) {
	was := freehandBedrockBase
	t.Cleanup(func() { freehandBedrockBase = was })
	freehandBedrockBase = func(region string) string { return "http://127.0.0.1:1/" + region }
	ctx := freehandContext(t, func(rt *api.Runtime) { rt.Env = map[string]string{"AWS_REGION": "eu-west-2"} })
	_, _, args, _ := runLaunch(t, prepareFreehand(t, ctx).Command, bedrockKey+"=stand-in")
	if got := flagValues(args, "--api-base"); !slices.Equal(got, []string{"http://127.0.0.1:1/eu-west-2"}) {
		t.Errorf("--api-base = %v, want the address the test set", got)
	}
	if n := len(args); n < 2 || args[n-2] != "-p" || args[n-1] != ctx.Session.Runtime.Prompt {
		t.Errorf("args = %q, want the task last, directly after -p", args)
	}
}
