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
	// So does a refused command, saying what a command may be.
	if reason == "command" {
		want += "runtime.command is one plain path or name; words after it go in runtime.args\n"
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
	// The owner may not execute this one, though its mode has an execute bit.
	othersOnly := executable(t, plain, "others-only", "exit 0")
	if err := os.Chmod(othersOnly, 0o601); err != nil {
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
		{"blank prompt", func(rt *api.Runtime) { rt.Prompt = " \n\t " }, nil, "no-prompt"},
		{"policy with bypassPermissions", nil, func(c *LaunchContext) {
			c.Role.Permissions, c.Role.Policy = "bypassPermissions", "supervisor-contract"
		}, "permission-mode"},
		{"no prompt comes before permissions", func(rt *api.Runtime) { rt.Prompt = "" }, func(c *LaunchContext) { c.Role.Permissions = "plan" }, "no-prompt"},
		{"permissions come before the guard", guard(""), func(c *LaunchContext) { c.Role.Permissions = "plan" }, "permission-mode"},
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
		{"guard executable by others only", guard(othersOnly), nil, "no-guard"},
		{"guard is a directory", guard(plain), nil, "no-guard"},
		{"tcc deny off", nil, func(c *LaunchContext) { c.Role.TCCDeny = &off }, "tcc-deny-off"},
		{"role sets the home", env("FREEHAND_HOME", "/elsewhere"), nil, "role-env-conflict"},
		{"claude model", args("--model", "us.anthropic.claude-sonnet-4-6"), nil, "model-route"},
		{"unknown model", args("--model=moonshot.kimi-k3"), nil, "model-route"},
		{"gpt below 5.4", args("--model", "us.openai.gpt-5.2"), nil, "model-route"},
		{"gpt 3.5 with a two digit name", args("--model", "openai.gpt-35-turbo"), nil, "model-route"},
		{"model named twice", args("--model", "openai.gpt-oss-120b-1:0", "--model", "us.openai.gpt-5.6-sol"), nil, "model-route"},
		{"model flag with no value", args("--model"), nil, "model-route"},
		{"provider", args("--provider", "anthropic"), nil, "model-route"},
		{"api base", args("--api-base=https://example.invalid"), nil, "model-route"},
		{"key variable", args("--api-key-env", "OTHER"), nil, "model-route"},
		{"shortened provider", args("--prov", "anthropic"), nil, "model-route"},
		// A role may pass --model and --effort, one value each.
		{"short flag", args("-c"), nil, "role-args"},
		{"bundled short flags", args("-cp"), nil, "role-args"},
		{"long flag", args("--continue"), nil, "role-args"},
		{"shortened long flag", args("--cont"), nil, "role-args"},
		{"another long flag", args("--resume"), nil, "role-args"},
		{"joined value", args("--resume=20261223-000000-abcdef"), nil, "role-args"},
		{"shortened with a value", args("--res", "20261223"), nil, "role-args"},
		{"fork", args("--fork"), nil, "role-args"},
		{"fork long name", args("--fork-session"), nil, "role-args"},
		{"version", args("--version"), nil, "role-args"},
		{"help", args("-h"), nil, "role-args"},
		{"plain word", args("extra"), nil, "role-args"},
		{"bare dashes", args("--"), nil, "role-args"},
		{"stream flag", args("--json"), nil, "role-args"},
		{"task flag", args("-p", "other"), nil, "role-args"},
		{"effort with no value", args("--effort"), nil, "role-args"},
		{"effort with a flag for a value", args("--effort", "-c"), nil, "role-args"},
		{"effort named twice", args("--effort", "low", "--effort=high"), nil, "role-args"},
		{"shortened effort", args("--eff=high"), nil, "role-args"},
		{"two values for effort", args("--effort", "low", "high"), nil, "role-args"},
		{"shortened model", args("--mod=us.openai.gpt-5.6-sol"), nil, "model-route"},
		{"command with a variable", func(rt *api.Runtime) { rt.Command = "$HOME/bin/freehand" }, nil, "command"},
		{"command in quotes", func(rt *api.Runtime) { rt.Command = `"/opt/my dir/freehand"` }, nil, "command"},
		{"command after another", func(rt *api.Runtime) { rt.Command = "true; freehand" }, nil, "command"},
		{"command with a flag", func(rt *api.Runtime) { rt.Command = "freehand --continue" }, nil, "command"},
		{"command with a subcommand", func(rt *api.Runtime) { rt.Command = "freehand mcp add extra -- /usr/bin/true" }, nil, "command"},
		{"command asking the version", func(rt *api.Runtime) { rt.Command = "freehand --version" }, nil, "command"},
		{"command with an assignment", func(rt *api.Runtime) { rt.Command = "FOO=1 wrapper" }, nil, "command"},
		{"command with a second one", func(rt *api.Runtime) { rt.Command = "wrapper && freehand" }, nil, "command"},
		{"command starting with a dash", func(rt *api.Runtime) { rt.Command = "-wrapper" }, nil, "command"},
		{"isolated region", env("AWS_REGION", "us-iso-east-1"), nil, "model-route"},
		{"isolated region b", env("AWS_REGION", "us-isob-east-1"), nil, "model-route"},
		{"isolated europe", env("AWS_REGION", "eu-isoe-west-1"), nil, "model-route"},
		{"sovereign cloud", env("AWS_REGION", "eusc-de-east-1"), nil, "model-route"},
		{"effort off the list", args("--effort", "extreme"), nil, "role-args"},
		{"empty effort", args("--effort="), nil, "role-args"},
		{"prompt that reads stdin", func(rt *api.Runtime) { rt.Prompt = "-" }, nil, "no-prompt"},
		{"model route comes before role args", args("--model", "moonshot.kimi-k3", "extra"), nil, "model-route"},
		{"role args come before key source", func(rt *api.Runtime) {
			rt.Args, rt.Freehand.KeySource = []string{"extra"}, "command"
		}, nil, "role-args"},
		{"region that is not a region", env("AWS_REGION", "x.invalid/y"), nil, "model-route"},
		{"region in another partition", env("AWS_REGION", "cn-north-1"), nil, "model-route"},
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
		"no permissions": func(*LaunchContext) {},
		"effort":         func(c *LaunchContext) { c.Session.Runtime.Args = []string{"--effort", "high"} },
		"model and effort": func(c *LaunchContext) {
			c.Session.Runtime.Args = []string{"--model=openai.gpt-oss-120b-1:0", "--effort=low"}
		},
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
	named := prepareFreehand(t, freehandContext(t, func(rt *api.Runtime) { rt.Freehand.KeySource = "seat_secret" }))
	t.Run("seat_secret named", func(t *testing.T) {
		t.Parallel()
		code, stderr, _, ran := runLaunch(t, named.Command)
		if code != 78 || ran || stderr != "marvel: freehand launch refused: no-credential\n" {
			t.Errorf("exit %d, ran %v, stderr %q; want 78, no harness, no-credential", code, ran, stderr)
		}
	})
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
	if n := len(args); n == 0 || args[n-1] != "--print=review the change" || slices.Contains(args, "-p") {
		t.Errorf("args = %q, want the task last, as one --print= argument", args)
	}
	if res.FirstPrompt == (FirstPrompt{}) {
		t.Error("the launch records no first prompt")
	}
}

// A prompt is one argument whatever it holds, so it is always read as the
// task.
func TestFreehandPromptIsOneArgument(t *testing.T) {
	t.Parallel()
	for name, prompt := range map[string]string{
		"starts like a flag": "--version of the change, review it",
		"starts with a dash": "-c is the flag to look at",
		"holds quotes":       `say it's "done"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := freehandContext(t, func(rt *api.Runtime) { rt.Prompt = prompt })
			_, _, args, _ := runLaunch(t, prepareFreehand(t, ctx).Command, bedrockKey+"=stand-in")
			if n := len(args); n == 0 || args[n-1] != "--print="+prompt {
				t.Errorf("args = %q, want the prompt last, as one --print= argument", args)
			}
		})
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
	if n := len(args); n == 0 || args[n-1] != "--print="+ctx.Session.Runtime.Prompt {
		t.Errorf("args = %q, want the task last, as one --print= argument", args)
	}
}

// Not parallel: it sets the key in this process's own environment.
func TestFreehandKeySourceCommandSkipsTheKeyTest(t *testing.T) {
	t.Setenv(bedrockKey, "inherited")
	dir := t.TempDir()
	record := filepath.Join(dir, "key")
	wrapper := executable(t, dir, "freehand-wrapper", `printf '[%s]' "$`+bedrockKey+`" > `+shellQuote(record))
	res := prepareFreehand(t, freehandContext(t, func(rt *api.Runtime) {
		rt.Command = wrapper
		rt.Freehand.KeySource = "command"
	}))
	if v, set := res.Env[bedrockKey]; !set || v != "" {
		t.Errorf("Env[%s] = %q (set %v), want set and empty", bedrockKey, v, set)
	}
	code, stderr, _, _ := runLaunch(t, res.Command, bedrockKey+"=")
	got, err := os.ReadFile(record)
	if code != 0 || err != nil || string(got) != "[]" {
		t.Errorf("exit %d, stderr %q, key seen %q (%v); want the command to run with the key blank", code, stderr, got, err)
	}
}

func TestFreehandKeySourceCommandNeedsACommand(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]string{
		"no command": "", "freehand": "freehand", "freehand by path": "/opt/bin/freehand",
		"freehand by another case": "/opt/bin/FreeHand",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := freehandContext(t, func(rt *api.Runtime) {
				rt.Command = command
				rt.Freehand.KeySource = "command"
			})
			assertRefused(t, ctx, "key-source")
		})
	}
}

// The region list holds the commercial and government partitions.
func TestFreehandRoutesInListedRegions(t *testing.T) {
	t.Parallel()
	for _, region := range []string{"us-east-2", "us-gov-west-1", "eu-central-2", "ap-southeast-4", "il-central-1", "mx-central-1"} {
		t.Run(region, func(t *testing.T) {
			t.Parallel()
			ctx := freehandContext(t, func(rt *api.Runtime) { rt.Env = map[string]string{"AWS_REGION": region} })
			if _, _, _, ran := runLaunch(t, prepareFreehand(t, ctx).Command, bedrockKey+"=stand-in"); !ran {
				t.Errorf("region %s did not launch", region)
			}
		})
	}
}

func TestFreehandModelIsTwoWords(t *testing.T) {
	t.Parallel()
	ctx := freehandContext(t, func(rt *api.Runtime) {
		rt.Args = []string{"--model=us.openai.gpt-5.4", "--effort", "low"}
	})
	_, _, args, _ := runLaunch(t, prepareFreehand(t, ctx).Command, bedrockKey+"=stand-in")
	if got := flagValues(args, "--model"); !slices.Equal(got, []string{"us.openai.gpt-5.4"}) || slices.Contains(args, "--model=us.openai.gpt-5.4") {
		t.Errorf("args = %q, want --model and the id as two words, once", args)
	}
	if got := flagValues(args, "--effort"); !slices.Equal(got, []string{"low"}) {
		t.Errorf("args = %q, want the effort kept", args)
	}
}
