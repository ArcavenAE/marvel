package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/api"
)

// The environment variables of a freehand launch. FREEHAND_HOME relocates
// freehand's config, sessions and credential file; the Bedrock key is read by
// name, and marvel never holds it in the launch.
const (
	freehandHomeEnv = "FREEHAND_HOME"
	freehandKeyEnv  = "AWS_BEARER_TOKEN_BEDROCK"
)

// The refusal reasons of a freehand launch (docs/design/freehand-posture-f3.md
// section 5). Each is the slug the exit-78 stub prints.
const (
	freehandRefuseNoPrompt        = "no-prompt"
	freehandRefuseRelativeRoot    = "relative-root"
	freehandRefusePermissionMode  = "permission-mode"
	freehandRefuseNoGuard         = "no-guard"
	freehandRefuseTCCDenyOff      = "tcc-deny-off"
	freehandRefuseRoleEnvConflict = "role-env-conflict"
	freehandRefuseModelRoute      = "model-route"
	freehandRefuseRoleArgs        = "role-args"
	freehandRefuseCommand         = "command"
	freehandRefuseNoRole          = "no-role"
	freehandRefuseNoAdapter       = "no-adapter"
	freehandRefuseNoCredential    = "no-credential"
	freehandRefuseKeySource       = "key-source"
)

const (
	freehandDefaultModel  = "openai.gpt-oss-120b-1:0"
	freehandDefaultRegion = "us-east-1"
)

// freehandOwnedFlags pick the route and the key, which follow from the model.
// A role may name the model and none of the others.
var freehandOwnedFlags = []string{"--model", "--provider", "--api-base", "--api-key-env"}

var (
	freehandGPTOSS = regexp.MustCompile(`^(us\.)?openai\.gpt-oss-`)
	freehandGPT    = regexp.MustCompile(`^(us\.)?openai\.gpt-(\d)(?:\.(\d+))?(-|$)`)
	// The commercial and government partitions, whose hosts end in
	// amazonaws.com. A region outside them has no route here.
	awsRegion = regexp.MustCompile(`^(us(-gov)?|eu|ap|sa|ca|me|af|il|mx)-(north|south|east|west|central|northeast|northwest|southeast|southwest)-\d+$`)
)

// freehandBedrockBase is the OpenAI-compatible Bedrock endpoint of a region. It
// is a variable so that a Go test, and nothing else, can point a launch at a
// stand-in address.
var freehandBedrockBase = func(region string) string {
	return "https://bedrock-runtime." + region + ".amazonaws.com/openai/v1"
}

// Freehand is the adapter for the freehand CLI
// (docs/design/freehand-posture-f3.md). freehand has no permission mode, so the
// adapter refuses every role that relies on one.
type Freehand struct{}

func (f *Freehand) Name() string { return "freehand" }

// ProjectionFor reports no projection surface: freehand takes no settings-path
// flag.
func (f *Freehand) ProjectionFor(_ *LaunchContext, _ string) ProjectionTarget {
	return ProjectionTarget{Supported: false}
}

// Prepare builds the launch, or the refusal stub. It returns no error for a
// refusal, because the manager answers a Prepare error with the raw command.
func (f *Freehand) Prepare(ctx *LaunchContext) (*LaunchResult, error) {
	rt := ctx.Session.Runtime
	binary := resolveCommand(&rt)
	if binary == "" {
		return nil, ErrNoCommand
	}
	env := baseEnv(ctx)
	// The pane starts with the key blank, so a value inherited from the
	// daemon's own environment is gone. A delivered seat secret is exported
	// after this, and the launch command checks what is left.
	env[freehandKeyEnv] = ""

	route, reason := freehandCheck(ctx)
	if reason != "" {
		return &LaunchResult{Command: freehandRefusalCommand(reason), Env: env}, nil
	}
	env[freehandHomeEnv] = ctx.HarnessHomePath

	// The model is always written as two words, whatever form the role used.
	args := append(freehandWithoutModel(rt.Args), "--model", route.model)
	args = append(args, "--provider", route.provider, "--api-base", route.base, "--api-key-env", freehandKeyEnv)
	result := &LaunchResult{Env: env}
	headless := rt.Mode == api.RuntimeModeHeadless
	if headless {
		// One argument, so a prompt is never read as a flag. freehand still
		// expands a slash command's name at its start, and reads a lone "-"
		// from stdin, which is refused above.
		args = append(args, "--json", "--print="+rt.Prompt)
		result.FirstPrompt = newFirstPrompt(FirstPromptRole, rt.Prompt)
	}
	// The launch is one simple command: a shell that checks the key and then
	// becomes freehand, with freehand's words as its arguments.
	script := `exec "$@"`
	if !freehandCommandSuppliesKey(rt) {
		script = freehandKeyTest() + script
	}
	cmd := "/bin/sh -c " + shellQuote(script) + " sh " + buildCommand(shellQuote(binary), args)
	if headless {
		// The task is the last argument, so stdin is never read.
		cmd += " < " + shellQuote(os.DevNull)
		if ctx.StreamPath != "" {
			cmd = redirectStdout(cmd, ctx.StreamPath)
			result.Stream = &StreamSpec{Format: StreamFormatFreehandJSON, Path: ctx.StreamPath}
		}
	}
	result.Command = cmd
	return result, nil
}

// freehandCheck returns the route of a launch that may start, or the first
// reason it may not, in a fixed order.
func freehandCheck(ctx *LaunchContext) (freehandRoute, string) {
	rt := ctx.Session.Runtime
	switch {
	case rt.Mode == api.RuntimeModeHeadless && (strings.TrimSpace(rt.Prompt) == "" || strings.TrimSpace(rt.Prompt) == "-"):
		return freehandRoute{}, freehandRefuseNoPrompt
	case !filepath.IsAbs(ctx.HarnessHomePath):
		return freehandRoute{}, freehandRefuseRelativeRoot
	// A policy is a settings fragment only the claude harness reads, so a role
	// that holds its limits through one is refused like a restrictive mode.
	case ctx.Role.Permissions != "" && ctx.Role.Permissions != "bypassPermissions", ctx.Role.Policy != "":
		return freehandRoute{}, freehandRefusePermissionMode
	case rt.Freehand == nil || !isExecutableFile(rt.Freehand.Guard):
		return freehandRoute{}, freehandRefuseNoGuard
	case !ctx.Role.TCCDenied():
		return freehandRoute{}, freehandRefuseTCCDenyOff
	}
	if _, set := rt.Env[freehandHomeEnv]; set {
		return freehandRoute{}, freehandRefuseRoleEnvConflict
	}
	if !freehandPlainWord.MatchString(resolveCommand(&rt)) {
		return freehandRoute{}, freehandRefuseCommand
	}
	route, ok := freehandRouteFor(rt)
	if !ok {
		return freehandRoute{}, freehandRefuseModelRoute
	}
	if !freehandRoleArgsAllowed(rt.Args) {
		return freehandRoute{}, freehandRefuseRoleArgs
	}
	if freehandCommandSuppliesKey(rt) && !freehandHasOwnCommand(rt) {
		return freehandRoute{}, freehandRefuseKeySource
	}
	return route, ""
}

// freehandCommandSuppliesKey reports whether the role's command, not marvel,
// puts the key in the environment (runtime.freehand.key_source).
func freehandCommandSuppliesKey(rt api.Runtime) bool {
	return rt.Freehand != nil && rt.Freehand.KeySource == api.FreehandKeyCommand
}

// freehandHasOwnCommand reports whether the role names a command other than
// freehand itself, which could read no key.
func freehandHasOwnCommand(rt api.Runtime) bool {
	return rt.Command != "" && !isFreehandName(rt.Command)
}

// freehandPlainWord is a command that is one plain path or name: no blank,
// quote or shell character, and no leading dash.
var freehandPlainWord = regexp.MustCompile(`^[A-Za-z0-9._/+@][A-Za-z0-9._/+@-]*$`)

// freehandEfforts are the values freehand takes for --effort.
var freehandEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}

// freehandWithoutModel returns args, already allowed, less the role's --model.
func freehandWithoutModel(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		name, _, joined := strings.Cut(args[i], "=")
		if name == "--model" {
			if !joined {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// freehandRoleArgsAllowed reports whether args hold only what a role may pass:
// --model and --effort, one value each. Everything else is refused.
func freehandRoleArgsAllowed(args []string) bool {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(args[i], "=")
		if (name != "--model" && name != "--effort") || seen[name] {
			return false
		}
		seen[name] = true
		if !joined {
			if i+1 == len(args) {
				return false
			}
			i++
			value = args[i]
		}
		if value == "" || strings.HasPrefix(value, "-") {
			return false
		}
		if name == "--effort" && !slices.Contains(freehandEfforts, value) {
			return false
		}
	}
	return true
}

// isExecutableFile reports whether path is absolute and names a file, through
// any link, that the user marvel runs as may execute.
func isExecutableFile(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && unix.Access(path, unix.X_OK) == nil
}

type freehandRoute struct {
	model, provider, base string
}

// freehandModel reads the role's --model from its args. ok is false when the
// args set a route or key flag, shorten any of the four (freehand's parser takes
// a shortened flag and a later value wins), or name a model twice or not at all
// after the flag.
func freehandModel(args []string) (model string, ok bool) {
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "--") || len(args[i]) == 2 {
			continue
		}
		name, value, joined := strings.Cut(args[i], "=")
		for _, owned := range freehandOwnedFlags {
			if !strings.HasPrefix(owned, name) {
				continue
			}
			if name != "--model" || model != "" {
				return "", false
			}
			if !joined && i+1 < len(args) {
				i++
				value = args[i]
			}
			if value == "" || strings.HasPrefix(value, "-") {
				return "", false
			}
			model = value
			break
		}
	}
	return model, true
}

// freehandRouteFor picks the Bedrock route from the model id. A model with no
// route here is refused and never swapped for another.
func freehandRouteFor(rt api.Runtime) (freehandRoute, bool) {
	model, ok := freehandModel(rt.Args)
	if !ok {
		return freehandRoute{}, false
	}
	route := freehandRoute{model: model}
	if route.model == "" {
		route.model = freehandDefaultModel
	}
	switch gpt := freehandGPT.FindStringSubmatch(route.model); {
	case freehandGPTOSS.MatchString(route.model):
		route.provider = "openai-chat"
	case gpt != nil && atLeast54(gpt[2], gpt[3]):
		route.provider = "openai-responses"
	default:
		return freehandRoute{}, false
	}
	region := rt.Env["AWS_REGION"]
	if region == "" {
		region = os.Getenv("AWS_REGION")
	}
	if region == "" {
		region = freehandDefaultRegion
	}
	if !awsRegion.MatchString(region) {
		return freehandRoute{}, false
	}
	route.base = freehandBedrockBase(region)
	return route, true
}

func atLeast54(major, minor string) bool {
	maj, err := strconv.Atoi(major)
	if err != nil {
		return false
	}
	mnr, _ := strconv.Atoi(minor) // no minor reads as 0
	return maj > 5 || (maj == 5 && mnr >= 4)
}

// freehandKeyTest refuses, before freehand starts, a launch whose key is
// missing: freehand does not check it before its first request on Bedrock.
func freehandKeyTest() string {
	return `[ -n "${` + freehandKeyEnv + `:-}" ] || { ` + freehandRefusalLine(freehandRefuseNoCredential) + `; }; `
}

// freehandRouteHint tells whoever sets up a seat what a model-route refusal
// will take.
const freehandRouteHint = "models with a route: openai.gpt-oss-*, openai.gpt-5.4 and later (each may start with us.); " +
	"the adapter sets --provider, --api-base and --api-key-env itself"

// FreehandKeySourceRefusal is the launch of a freehand seat that names two
// sources for its key: its command, and a seat secret under the key's name. It
// returns "" for a seat that names at most one. name maps a need to the
// variable it is delivered as.
func FreehandKeySourceRefusal(rt api.Runtime, needs []string, name func(need string) (string, bool)) string {
	if rt.Name != "freehand" || !freehandCommandSuppliesKey(rt) {
		return ""
	}
	for _, need := range needs {
		if v, ok := name(need); ok && v == freehandKeyEnv {
			return freehandRefusalCommand(freehandRefuseKeySource)
		}
	}
	return ""
}

// isFreehandName reports whether a command or adapter name is freehand's own:
// its first word, quotes off, in any case, since macOS file names ignore case.
// It goes by name alone, so a link or a wrapper under another name is not seen.
func isFreehandName(command string) bool {
	return strings.EqualFold(filepath.Base(firstWord(command)), "freehand")
}

// firstWord is the first word of a command, without its quotes.
func firstWord(command string) string {
	s := strings.TrimSpace(command)
	if s != "" && (s[0] == '\'' || s[0] == '"') {
		word, _, _ := strings.Cut(s[1:], s[:1])
		return word
	}
	if fields := strings.Fields(s); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

// FreehandNamedElsewhere is the launch of a runtime that names freehand and
// resolved to another adapter: a refusal. It returns "" otherwise.
func FreehandNamedElsewhere(rt api.Runtime, adapter string) string {
	if adapter == "freehand" || (!isFreehandName(rt.Name) && !isFreehandName(rt.Command)) {
		return ""
	}
	return freehandRefusalCommand(freehandRefuseNoAdapter)
}

// FreehandWithoutRole is the launch of a freehand session that has no team or
// role to be checked against: a refusal. It returns "" for any other runtime.
func FreehandWithoutRole(rt api.Runtime) string {
	if !isFreehandName(rt.Name) && !isFreehandName(rt.Command) {
		return ""
	}
	return freehandRefusalCommand(freehandRefuseNoRole)
}

// FreehandAccountEnvRefusal is the launch of a freehand seat whose account env
// would move its private home: a refusal. It returns "" otherwise.
func FreehandAccountEnvRefusal(rt api.Runtime, env map[string]string) string {
	if _, set := env[freehandHomeEnv]; !set || !isFreehandName(rt.Name) {
		return ""
	}
	return freehandRefusalCommand(freehandRefuseRoleEnvConflict)
}

// FreehandNotItsAdapter is the line FreehandNamedElsewhere's refusal prints.
func FreehandNotItsAdapter() string { return freehandRefusalLine(freehandRefuseNoAdapter) }

func freehandRefusalLine(reason string) string {
	lines := []string{"marvel: freehand launch refused: " + reason}
	if reason == freehandRefuseCommand {
		lines = append(lines, "runtime.command is one plain path or name; words after it go in runtime.args")
	}
	if reason == freehandRefuseModelRoute {
		lines = append(lines, freehandRouteHint)
	}
	for i, l := range lines {
		lines[i] = shellQuote(l)
	}
	return fmt.Sprintf("printf '%%s\\n' %s >&2; exit 78", strings.Join(lines, " "))
}

// freehandRefusalCommand is the stub of a refused launch. It never names
// freehand and exits marvel's reserved refusal code.
func freehandRefusalCommand(reason string) string {
	return "/bin/sh -c " + shellQuote(freehandRefusalLine(reason))
}

var _ Adapter = (*Freehand)(nil)

// SupportsStream reports whether this launch produces a parseable stream: a
// headless launch prints --json, and an interactive one draws a terminal UI.
func (f *Freehand) SupportsStream(ctx *LaunchContext) bool {
	return ctx.Session.Runtime.Mode == api.RuntimeModeHeadless
}

// SessionHome gives every freehand seat a private home. Nothing is linked into
// it from the operator's own, and the seed carries the guard, so a seed that
// fails holds the launch.
func (f *Freehand) SessionHome(ctx *LaunchContext) (SessionHomeSpec, bool) {
	return SessionHomeSpec{EnvVar: freehandHomeEnv, Fresh: true, Seed: freehandSeeder(ctx), SeedRequired: true}, true
}

// freehandSeeder writes config.json. It names the guard and the seat's rules and
// nothing else. A role that names no guard gets no file: Prepare refuses that
// launch, as it does a guard that cannot run.
func freehandSeeder(ctx *LaunchContext) func(dir string) error {
	rt := ctx.Session.Runtime
	return func(dir string) error {
		if rt.Freehand == nil || rt.Freehand.Guard == "" {
			return nil
		}
		data, err := json.MarshalIndent(map[string]any{
			// freehand runs a hook through a shell, so the path is quoted.
			"hooks": map[string]any{"pre_bash": []any{
				map[string]any{"command": shellQuote(rt.Freehand.Guard)},
			}},
			"unbounded_connection_retries": false,
			// The key is left out of the environment of freehand's commands;
			// that is not a security boundary. freehand's default excludes would
			// also drop MARVEL_HEARTBEAT_TOKEN and MARVEL_HEARTBEAT_TOKEN_FILE.
			"shell_environment_policy": map[string]any{
				"inherit": "all", "ignore_default_excludes": true, "exclude": []string{freehandKeyEnv},
			},
		}, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal config.json: %w", err)
		}
		return writeHomeFile(filepath.Join(dir, "config.json"), data)
	}
}
