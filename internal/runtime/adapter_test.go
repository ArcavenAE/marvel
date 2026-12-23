package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

func testContext() *LaunchContext {
	return &LaunchContext{
		Session: &api.Session{
			Name:      "squad-worker-g1-0",
			Workspace: "acme",
			Team:      "squad",
			Role:      "worker",
			Runtime: api.Runtime{
				Name:    "forestage",
				Command: "/usr/local/bin/forestage",
				Args:    []string{"--model", "sonnet"},
			},
		},
		Role: &api.Role{
			Name:        "worker",
			Replicas:    3,
			Permissions: "plan",
			Persona:     "naomi-nagata",
			Identity:    "systems researcher",
			Runtime: api.Runtime{
				Name:    "forestage",
				Command: "/usr/local/bin/forestage",
				Args:    []string{"--model", "sonnet"},
			},
		},
		Team: &api.Team{
			Name:      "squad",
			Workspace: "acme",
		},
		Workspace: &api.Workspace{
			Name: "acme",
		},
		SocketPath: "/tmp/marvel.sock",
	}
}

func TestRegistryResolve(t *testing.T) {
	t.Parallel()
	r := NewRegistry()

	tests := []struct {
		name     string
		expected string
	}{
		{"forestage", "forestage"},
		{"claude", "claude"},
		{"generic", "generic"},
		{"unknown-binary", "generic"},
		{"python3", "generic"},
	}

	for _, tt := range tests {
		a := r.Resolve(tt.name)
		if a.Name() != tt.expected {
			t.Errorf("Resolve(%q) = %q, want %q", tt.name, a.Name(), tt.expected)
		}
	}
}

func TestForestagePrepare(t *testing.T) {
	t.Parallel()
	f := &Forestage{}
	ctx := testContext()

	result, err := f.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Command should contain the binary
	if !strings.HasPrefix(result.Command, "/usr/local/bin/forestage") {
		t.Errorf("command should start with binary, got: %s", result.Command)
	}

	// Should inject persona and identity (finding-019 taxonomy)
	if !strings.Contains(result.Command, qw("--persona naomi-nagata")) {
		t.Errorf("command should contain --persona, got: %s", result.Command)
	}
	if !strings.Contains(result.Command, "--identity") || !strings.Contains(result.Command, "systems researcher") {
		t.Errorf("command should contain --identity with value, got: %s", result.Command)
	}
	// Role is now job assignment, not character lookup
	if !strings.Contains(result.Command, qw("--role worker")) {
		t.Errorf("command should contain --role, got: %s", result.Command)
	}
	// Marvel identity flags
	if !strings.Contains(result.Command, qw("--name squad-worker-g1-0")) {
		t.Errorf("command should contain --name, got: %s", result.Command)
	}
	if !strings.Contains(result.Command, qw("--workspace acme")) {
		t.Errorf("command should contain --workspace, got: %s", result.Command)
	}
	if !strings.Contains(result.Command, qw("--team squad")) {
		t.Errorf("command should contain --team, got: %s", result.Command)
	}
	if !strings.Contains(result.Command, qw("--socket /tmp/marvel.sock")) {
		t.Errorf("command should contain --socket, got: %s", result.Command)
	}

	// Permission mode is a forestage flag (forestage passes it to claude)
	if !strings.Contains(result.Command, qw("--permission-mode plan")) {
		t.Errorf("command should contain --permission-mode, got: %s", result.Command)
	}

	// Identity system prompt goes after "--" as claude passthrough
	if !strings.Contains(result.Command, qw("-- --append-system-prompt")) {
		t.Errorf("command should pass --append-system-prompt after --, got: %s", result.Command)
	}

	// Should preserve original args
	if !strings.Contains(result.Command, qw("--model sonnet")) {
		t.Errorf("command should contain original args, got: %s", result.Command)
	}

	// Env should have marvel identity
	if result.Env["MARVEL_SESSION"] != "squad-worker-g1-0" {
		t.Errorf("MARVEL_SESSION = %q, want %q", result.Env["MARVEL_SESSION"], "squad-worker-g1-0")
	}
	if result.Env["MARVEL_WORKSPACE"] != "acme" {
		t.Errorf("MARVEL_WORKSPACE = %q, want %q", result.Env["MARVEL_WORKSPACE"], "acme")
	}
}

func TestClaudePrepare(t *testing.T) {
	t.Parallel()
	c := &Claude{}
	ctx := testContext()
	ctx.Session.Runtime.Name = "claude"
	ctx.Session.Runtime.Command = "claude"

	result, err := c.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Should inject permission mode
	if !strings.Contains(result.Command, qw("--permission-mode plan")) {
		t.Errorf("command should contain --permission-mode, got: %s", result.Command)
	}

	// Should inject system prompt with identity
	if !strings.Contains(result.Command, "--append-system-prompt") {
		t.Errorf("command should contain --append-system-prompt, got: %s", result.Command)
	}

	// Should NOT inject --name/--workspace/--team/--role (those are forestage flags)
	if strings.Contains(result.Command, " --name ") {
		t.Errorf("bare claude should not get --name flag, got: %s", result.Command)
	}
}

func TestClaudePreparePreservesExistingSystemPrompt(t *testing.T) {
	t.Parallel()
	c := &Claude{}
	ctx := testContext()
	ctx.Session.Runtime.Name = "claude"
	ctx.Session.Runtime.Command = "claude"
	ctx.Session.Runtime.Args = []string{"--append-system-prompt", "custom prompt"}

	result, err := c.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Should contain the user's prompt, not an injected one
	count := strings.Count(result.Command, "--append-system-prompt")
	if count != 1 {
		t.Errorf("expected exactly 1 --append-system-prompt, got %d in: %s", count, result.Command)
	}
}

// A role whose command wraps the harness gets no injected prompt: Claude
// Code keeps only the last --append-system-prompt, so marvel's would replace
// the one the wrapper passes (aae-orc-1vq6z). The bare harness, by name or
// by path, keeps the injected identity prompt.
func TestClaudePrepareSystemPromptOnlyForBareHarness(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		command string
		want    int
	}{
		{"bare name", "claude", 1},
		{"bare path", "/usr/local/bin/claude", 1},
		{"empty command falls back to runtime name", "", 1},
		{"launcher script", "/home/op/.marvel/manifests/cast-seat.sh", 0},
		{"container run", "docker run --rm -it img claude", 0},
		{"package runner", "npx claude", 0},
		{"an env assignment before claude", "FOO=1 claude --model x", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testContext()
			ctx.Session.Runtime.Name = "claude"
			ctx.Session.Runtime.Command = tc.command

			result, err := (&Claude{}).Prepare(ctx)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if got := strings.Count(result.Command, "--append-system-prompt"); got != tc.want {
				t.Errorf("--append-system-prompt count = %d, want %d in: %s", got, tc.want, result.Command)
			}
			// The rest of the adapter's contract is unchanged for a wrapper.
			if !strings.Contains(result.Command, qw("--permission-mode plan")) {
				t.Errorf("command should still carry --permission-mode, got: %s", result.Command)
			}
			if result.Env["MARVEL_SESSION"] == "" {
				t.Errorf("wrapper and bare launches both carry identity in the env")
			}
		})
	}
}

// A manifest prompt in the joined form, or as a file, is the caller's
// prompt just as surely as the separate-value form, and marvel adds none.
func TestClaudePreparePreservesJoinedAndFileSystemPrompt(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--append-system-prompt=custom", "--append-system-prompt-file"} {
		ctx := testContext()
		ctx.Session.Runtime.Name = "claude"
		ctx.Session.Runtime.Command = "claude"
		ctx.Session.Runtime.Args = []string{arg, "x"}

		result, err := (&Claude{}).Prepare(ctx)
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		if strings.Contains(result.Command, "'--append-system-prompt' 'You are") {
			t.Errorf("%s: marvel injected a second prompt: %s", arg, result.Command)
		}
	}
}

func TestGenericPrepare(t *testing.T) {
	t.Parallel()
	g := &Generic{}
	ctx := testContext()
	ctx.Session.Runtime.Name = "python3"
	ctx.Session.Runtime.Command = "python3"
	ctx.Session.Runtime.Args = []string{"agent.py"}

	result, err := g.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Should just be command + args, no identity injection
	if result.Command != "python3 'agent.py'" {
		t.Errorf("command = %q, want %q", result.Command, "python3 'agent.py'")
	}

	// Env should still have marvel identity
	if result.Env["MARVEL_SESSION"] != "squad-worker-g1-0" {
		t.Errorf("MARVEL_SESSION = %q, want %q", result.Env["MARVEL_SESSION"], "squad-worker-g1-0")
	}
}

func TestNoCommandError(t *testing.T) {
	t.Parallel()
	adapters := []Adapter{&Forestage{}, &Claude{}, &Generic{}}
	ctx := testContext()
	ctx.Session.Runtime.Command = ""
	ctx.Session.Runtime.Name = ""

	for _, a := range adapters {
		_, err := a.Prepare(ctx)
		if err == nil {
			t.Errorf("%s.Prepare should fail with no command", a.Name())
		}
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input    string
		expected string
	}{
		{"simple", "'simple'"},
		{"has space", "'has space'"},
		{"has'quote", `'has'\''quote'`},
		{"$var", "'$var'"},
		{"", "''"},
		{"no-special-chars", "'no-special-chars'"},
	}

	for _, tt := range tests {
		got := shellQuote(tt.input)
		if got != tt.expected {
			t.Errorf("shellQuote(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

// TestShellQuoteAlwaysQuotes pins the hardening: every non-empty argument is
// single-quoted, including control whitespace the old allowlist missed.
func TestShellQuoteAlwaysQuotes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"newline", "a\nb", "'a\nb'"},
		{"tab", "a\tb", "'a\tb'"},
		{"carriage return", "a\rb", "'a\rb'"},
		{"embedded single quote", "it's", `'it'\''s'`},
		{"plain word", "simple", "'simple'"},
		{"empty", "", "''"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := shellQuote(tt.input); got != tt.want {
				t.Errorf("shellQuote(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestBuildCommandQuotesNewlineAndTab(t *testing.T) {
	t.Parallel()
	got := buildCommand("bin", []string{"a\nb", "c\td"})
	want := "bin 'a\nb' 'c\td'"
	if got != want {
		t.Errorf("buildCommand = %q, want %q", got, want)
	}
}

func TestForestagePrepareWithScript(t *testing.T) {
	t.Parallel()
	f := &Forestage{}
	ctx := testContext()
	ctx.Session.Runtime.Script = "review-code.lua"

	result, err := f.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if !strings.Contains(result.Command, qw("--script review-code.lua")) {
		t.Errorf("command should contain --script, got: %s", result.Command)
	}
}

func TestForestagePrepareNoPermissions(t *testing.T) {
	t.Parallel()
	f := &Forestage{}
	ctx := testContext()
	ctx.Role.Permissions = ""

	result, err := f.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if strings.Contains(result.Command, "--permission-mode") {
		t.Errorf("command should not contain --permission-mode when unset, got: %s", result.Command)
	}

	// Should still have identity system prompt
	if !strings.Contains(result.Command, "--append-system-prompt") {
		t.Errorf("command should still inject identity prompt, got: %s", result.Command)
	}
}

func TestForestagePrepareDangerousPermissions(t *testing.T) {
	t.Parallel()
	f := &Forestage{}
	ctx := testContext()
	ctx.Role.DangerousPermissions = true

	result, err := f.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if !strings.Contains(result.Command, "--dangerously-skip-permissions") {
		t.Errorf("command should contain --dangerously-skip-permissions when Role.DangerousPermissions=true, got: %s", result.Command)
	}
}

func TestForestagePrepareDangerousPermissionsDefaultOff(t *testing.T) {
	t.Parallel()
	f := &Forestage{}
	ctx := testContext()
	// Role.DangerousPermissions not set — default false

	result, err := f.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if strings.Contains(result.Command, "--dangerously-skip-permissions") {
		t.Errorf("command must NOT contain --dangerously-skip-permissions when Role.DangerousPermissions is false (default), got: %s", result.Command)
	}
}

// headlessClaudeContext is the shape the manager builds for a
// stream-capable launch: a headless claude runtime plus the sink path.
func headlessClaudeContext(streamPath string) *LaunchContext {
	ctx := testContext()
	ctx.Session.Runtime = api.Runtime{
		Name:    "claude",
		Command: "claude",
		Mode:    api.RuntimeModeHeadless,
		Prompt:  "summarize the diff",
	}
	ctx.StreamPath = streamPath
	return ctx
}

func TestClaudeSupportsStreamOnlyWhenHeadless(t *testing.T) {
	t.Parallel()
	c := &Claude{}

	interactive := testContext()
	interactive.Session.Runtime.Name = "claude"
	interactive.Session.Runtime.Command = "claude"
	if c.SupportsStream(interactive) {
		t.Error("interactive claude should not claim a stream")
	}
	if !c.SupportsStream(headlessClaudeContext("")) {
		t.Error("headless claude should claim a stream")
	}
}

func TestClaudePrepareHeadlessRedirectsToSink(t *testing.T) {
	t.Parallel()
	c := &Claude{}
	result, err := c.Prepare(headlessClaudeContext("/tmp/marvel-streams/acme-agent.ndjson"))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	for _, want := range []string{
		"--print", qw("--output-format stream-json"), "--verbose",
		"> '/tmp/marvel-streams/acme-agent.ndjson'",
	} {
		if !strings.Contains(result.Command, want) {
			t.Errorf("command missing %q: %s", want, result.Command)
		}
	}
	// The prompt is positional and must be the last thing before the
	// redirection, or claude reads it as a flag value.
	if !strings.Contains(result.Command, "'summarize the diff' > '") {
		t.Errorf("prompt not positioned before the redirect: %s", result.Command)
	}
	if result.Stream == nil {
		t.Fatal("expected a StreamSpec")
	}
	if result.Stream.Format != StreamFormatClaudeCodeJSON {
		t.Errorf("format = %q, want %q", result.Stream.Format, StreamFormatClaudeCodeJSON)
	}
}

func TestClaudePrepareHeadlessWithoutSinkStillRuns(t *testing.T) {
	t.Parallel()
	c := &Claude{}
	result, err := c.Prepare(headlessClaudeContext(""))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if strings.Contains(result.Command, ">") {
		t.Errorf("no sink offered, so no redirect belongs in: %s", result.Command)
	}
	if result.Stream != nil {
		t.Error("adapter reported a stream it was never given a sink for")
	}
}

func TestClaudePrepareHeadlessRequiresPrompt(t *testing.T) {
	t.Parallel()
	c := &Claude{}
	ctx := headlessClaudeContext("/tmp/x.ndjson")
	ctx.Session.Runtime.Prompt = ""
	if _, err := c.Prepare(ctx); !errors.Is(err, ErrNoPrompt) {
		t.Fatalf("error = %v, want ErrNoPrompt", err)
	}
}

func TestInteractiveAdaptersReportNoStream(t *testing.T) {
	t.Parallel()
	// Every pre-existing adapter must keep launching exactly as before,
	// sink offered or not.
	for _, a := range []Adapter{&Forestage{}, &Generic{}, &Claude{}} {
		ctx := testContext()
		ctx.StreamPath = "/tmp/should-be-ignored.ndjson"
		ctx.Session.Runtime.Name = a.Name()
		ctx.Session.Runtime.Command = "/usr/local/bin/" + a.Name()
		result, err := a.Prepare(ctx)
		if err != nil {
			t.Fatalf("%s Prepare: %v", a.Name(), err)
		}
		if result.Stream != nil {
			t.Errorf("%s reported a stream for an interactive launch", a.Name())
		}
		if strings.Contains(result.Command, "should-be-ignored") {
			t.Errorf("%s redirected an interactive launch: %s", a.Name(), result.Command)
		}
	}
}

func TestNewStreamParserRejectsUnknownFormat(t *testing.T) {
	t.Parallel()
	if _, err := NewStreamParser("codex/json", StreamParserConfig{}); err == nil {
		t.Fatal("expected an error for a format with no parser")
	}
	p, err := NewStreamParser(StreamFormatClaudeCodeJSON, StreamParserConfig{AgentID: "a"})
	if err != nil {
		t.Fatalf("claude-code parser: %v", err)
	}
	if p == nil {
		t.Fatal("expected a parser")
	}
}

// TestAdaptersInjectHeartbeatToken: the heartbeat token is enforcement
// locus 1 in practice: marvel constructs the environment, so what an
// agent can prove about itself is what marvel put there. An adapter that
// forwards MARVEL_SOCKET without the token hands its agent a channel it
// cannot authenticate on, and the daemon refuses every beat.
func TestBaseEnvStampsBeadsActor(t *testing.T) {
	t.Parallel()

	env := baseEnv(testContext())
	want := "marvel/acme/squad-worker-g1-0"
	if got := env["BEADS_ACTOR"]; got != want {
		t.Errorf("BEADS_ACTOR = %q, want %q", got, want)
	}
}

func TestBaseEnvStampsDirectorAgentID(t *testing.T) {
	t.Parallel()

	// R-84 S0 fallback: the bus id is the computed session name, so a
	// session reaches the director bus with no manifest surface.
	env := baseEnv(testContext())
	want := "squad-worker-g1-0"
	if got := env["DIRECTOR_AGENT_ID"]; got != want {
		t.Errorf("DIRECTOR_AGENT_ID = %q, want %q", got, want)
	}
}

func TestAdaptersStampBeadsActor(t *testing.T) {
	t.Parallel()

	const want = "marvel/acme/squad-worker-g1-0"

	for _, a := range []Adapter{&Forestage{}, &Claude{}, &Codex{}, &OpenCode{}, &Simulator{}, &Generic{}} {
		t.Run(a.Name(), func(t *testing.T) {
			t.Parallel()

			ctx := testContext()
			ctx.Session.Runtime.Name = a.Name()
			ctx.Session.Runtime.Command = "/usr/local/bin/" + a.Name()

			result, err := a.Prepare(ctx)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if got := result.Env["BEADS_ACTOR"]; got != want {
				t.Errorf("BEADS_ACTOR = %q, want %q", got, want)
			}
		})
	}
}

func TestBaseEnvBeadsActorOverrideSeam(t *testing.T) {
	t.Parallel()

	// The returned map is the override seam: an adapter, or a future
	// manifest env surface, that writes its own value after baseEnv
	// returns must win over the composed default.
	env := baseEnv(testContext())
	env["BEADS_ACTOR"] = "operator/explicit"
	if got := env["BEADS_ACTOR"]; got != "operator/explicit" {
		t.Errorf("override lost: %q", got)
	}
}

func TestAdaptersInjectHeartbeatToken(t *testing.T) {
	t.Parallel()

	const token = "3f1c0d5e" // shape does not matter here, presence does

	for _, a := range []Adapter{&Forestage{}, &Claude{}, &Codex{}, &OpenCode{}, &Simulator{}, &Generic{}} {
		t.Run(a.Name(), func(t *testing.T) {
			t.Parallel()

			ctx := testContext()
			ctx.Session.Runtime.Name = a.Name()
			ctx.Session.Runtime.Command = "/usr/local/bin/" + a.Name()
			ctx.Session.HeartbeatToken = token

			result, err := a.Prepare(ctx)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if got := result.Env[api.HeartbeatTokenEnv]; got != token {
				t.Errorf("%s = %q, want %q", api.HeartbeatTokenEnv, got, token)
			}
			// argv is world-readable from the process table; the token
			// must not be there for every agent on the host to copy.
			if strings.Contains(result.Command, token) {
				t.Errorf("token appears in argv: %s", result.Command)
			}

			// No socket, no heartbeat channel, so no secret in the pane.
			ctx.SocketPath = ""
			result, err = a.Prepare(ctx)
			if err != nil {
				t.Fatalf("Prepare without socket: %v", err)
			}
			if got, ok := result.Env[api.HeartbeatTokenEnv]; ok {
				t.Errorf("%s = %q on a session with no socket, want absent", api.HeartbeatTokenEnv, got)
			}
		})
	}
}

func TestBaseEnvBusVarsFollowTheClusterBusSection(t *testing.T) {
	t.Parallel()
	mk := func() *LaunchContext {
		return &LaunchContext{
			Session:   &api.Session{Name: "ops-worker-g1-0"},
			Role:      &api.Role{Name: "worker"},
			Team:      &api.Team{Name: "ops"},
			Workspace: &api.Workspace{Name: "acme"},
		}
	}
	// No bus section: none of the three variables, and the shim behaves as today.
	env := baseEnv(mk())
	for _, k := range []string{"NATS_URL", "DIRECTOR_NATS_USER", "DIRECTOR_NATS_PASS"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s set with no bus section", k)
		}
	}
	// Adopted anonymous broker: URL only.
	ctx := mk()
	ctx.BusURL = "nats://127.0.0.1:4222"
	env = baseEnv(ctx)
	if env["NATS_URL"] != "nats://127.0.0.1:4222" {
		t.Errorf("NATS_URL = %q", env["NATS_URL"])
	}
	if _, ok := env["DIRECTOR_NATS_USER"]; ok {
		t.Error("DIRECTOR_NATS_USER set for an adopted broker with no credential")
	}
	// Managed broker: the team credential rides with the URL.
	ctx.BusUser, ctx.BusPassword = "ops", "pw-minted"
	env = baseEnv(ctx)
	if env["DIRECTOR_NATS_USER"] != "ops" || env["DIRECTOR_NATS_PASS"] != "pw-minted" {
		t.Errorf("team credential not in env: user=%q pass=%q", env["DIRECTOR_NATS_USER"], env["DIRECTOR_NATS_PASS"])
	}
	// A credential without a URL is meaningless and must not leak into the env.
	ctx = mk()
	ctx.BusUser, ctx.BusPassword = "ops", "pw"
	env = baseEnv(ctx)
	if _, ok := env["DIRECTOR_NATS_PASS"]; ok {
		t.Error("password set with no bus URL")
	}
}

// The manifest env seam is a VALUE seam, not an authority seam. Nothing in
// internal/ set Role.Runtime.Env before this, which is why the unfiltered
// merge shipped: the override path had no test at all.
func TestBaseEnvRefusesIdentityCredentialsFromRoleEnv(t *testing.T) {
	t.Parallel()

	const token = "9c1e77aa"
	ctx := testContext()
	ctx.Session.HeartbeatToken = token
	ctx.BusURL = "nats://127.0.0.1:4222"
	ctx.BusUser = "squad-worker"
	ctx.BusPassword = "constructed-by-marvel"
	ctx.Role.Runtime.Env = map[string]string{
		api.HeartbeatTokenEnv: "forged-by-the-manifest",
		"DIRECTOR_NATS_USER":  "director",
		"DIRECTOR_NATS_PASS":  "forged",
	}

	env := baseEnv(ctx)

	if got := env[api.HeartbeatTokenEnv]; got != token {
		t.Errorf("heartbeat token = %q, want marvel's %q: a role must not be able to forge the credential that proves its identity", got, token)
	}
	if got := env["DIRECTOR_NATS_USER"]; got != "squad-worker" {
		t.Errorf("DIRECTOR_NATS_USER = %q, want marvel's %q", got, "squad-worker")
	}
	if got := env["DIRECTOR_NATS_PASS"]; got != "constructed-by-marvel" {
		t.Errorf("DIRECTOR_NATS_PASS = %q, want marvel's constructed value", got)
	}
}

// A constructed environment is readable by anything the harness republishes
// (finding-020), so a declared bearer is custody in the most exposed surface
// marvel owns (ADR-009).
func TestBaseEnvRefusesLiteralBearersFromRoleEnv(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "CODEX_ACCESS_TOKEN"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			ctx := testContext()
			ctx.Role.Runtime.Env = map[string]string{key: "a-literal-credential"}

			env := baseEnv(ctx)

			if _, present := env[key]; present {
				t.Errorf("%s reached the constructed environment; a literal bearer must be refused, not carried", key)
			}
		})
	}
}

// The seam still has to work, or the refusals above have simply broken the
// per-role backend declaration this branch exists to add.
func TestBaseEnvCarriesOrdinaryRoleEnv(t *testing.T) {
	t.Parallel()

	ctx := testContext()
	ctx.Role.Runtime.Env = map[string]string{
		"CLAUDE_CODE_USE_BEDROCK": "1",
		"AWS_PROFILE":             "eng",
		"BEADS_ACTOR":             "operator/explicit",
	}

	env := baseEnv(ctx)

	if got := env["CLAUDE_CODE_USE_BEDROCK"]; got != "1" {
		t.Errorf("declared selector = %q, want it carried", got)
	}
	if got := env["AWS_PROFILE"]; got != "eng" {
		t.Errorf("declared profile name = %q, want it carried", got)
	}
	// An override of a constructed value is the operator's choice and still
	// wins; it is logged rather than refused.
	if got := env["BEADS_ACTOR"]; got != "operator/explicit" {
		t.Errorf("BEADS_ACTOR = %q, want the declared override to win", got)
	}
}

// A successor learns from its environment that it is one, and whether its
// predecessor was asked for a handoff (marvel#437, design D5 item 4). A first
// spawn carries neither name, so absence means "no predecessor".
func TestBaseEnvStampsLineageOnlyWhenSet(t *testing.T) {
	t.Parallel()

	env := baseEnv(testContext())
	for _, name := range []string{api.PredecessorEnv, api.HandoffRequestedAtEnv} {
		if v, ok := env[name]; ok {
			t.Errorf("first spawn has %s=%q, want it absent", name, v)
		}
	}

	ctx := testContext()
	ctx.Session.Predecessor = "acme/squad-worker-g1-0"
	ctx.Session.HandoffRequestedAt = time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	env = baseEnv(ctx)
	if got := env[api.PredecessorEnv]; got != "acme/squad-worker-g1-0" {
		t.Errorf("%s = %q, want the predecessor's key", api.PredecessorEnv, got)
	}
	if got := env[api.HandoffRequestedAtEnv]; got != "2026-10-02T09:00:00Z" {
		t.Errorf("%s = %q, want RFC 3339 UTC", api.HandoffRequestedAtEnv, got)
	}
}

// A seat is told the handoff path marvel watches, from its environment, so one
// that writes on its own threshold before any notice finds the right file
// (marvel#442). The path is the role's declared template with {session} filled;
// a role that declares no handoff carries no such name.
func TestBaseEnvCarriesTheDeclaredHandoffPath(t *testing.T) {
	t.Parallel()

	withShift := func(p *api.ShiftPolicy) *LaunchContext {
		ctx := testContext()
		ctx.Role.Shift = p
		return ctx
	}
	pressure := []api.ShiftCondition{{On: api.ShiftTriggerContextPressure, HeadroomTokens: 100000}}
	maxAge := []api.ShiftCondition{{On: api.ShiftTriggerMaxAge, MaxAge: 8 * time.Hour}}

	for name, conds := range map[string][]api.ShiftCondition{"context pressure": pressure, "max age": maxAge} {
		ctx := withShift(&api.ShiftPolicy{Any: conds, Handoff: "/var/handoffs/{session}.md", HandoffMarker: "END HANDOFF"})
		env := baseEnv(ctx)
		if got := env[api.HandoffPathEnv]; got != "/var/handoffs/squad-worker-g1-0.md" {
			t.Errorf("%s: %s = %q, want the declared path with {session} filled", name, api.HandoffPathEnv, got)
		}
	}

	for name, ctx := range map[string]*LaunchContext{
		"no shift policy":      withShift(nil),
		"policy without pair":  withShift(&api.ShiftPolicy{Any: maxAge}),
		"single form, no pair": withShift(&api.ShiftPolicy{On: api.ShiftTriggerMaxAge}),
	} {
		if v, ok := baseEnv(ctx)[api.HandoffPathEnv]; ok {
			t.Errorf("%s: %s=%q, want it absent", name, api.HandoffPathEnv, v)
		}
	}
}

// The variable names the file marvel watches: a leading ~/ is the daemon
// user's home, not the seat's, and a path marvel cannot resolve is left out
// rather than emitted relative or half-filled.
func TestBaseEnvHandoffPathExpandsHomeAndOmitsWhatDoesNotResolve(t *testing.T) {
	policy := &api.ShiftPolicy{On: api.ShiftTriggerMaxAge, Handoff: "~/handoffs/{session}.md", HandoffMarker: "END HANDOFF"}

	t.Setenv("HOME", "/home/daemon")
	ctx := testContext()
	ctx.Role.Shift = policy
	if got := baseEnv(ctx)[api.HandoffPathEnv]; got != "/home/daemon/handoffs/squad-worker-g1-0.md" {
		t.Errorf("%s = %q, want the daemon user's home expanded", api.HandoffPathEnv, got)
	}

	// A seat's own HOME override in the role env does not move the path.
	ctx = testContext()
	ctx.Role.Shift = policy
	ctx.Role.Runtime.Env = map[string]string{"HOME": "/home/seat"}
	if got := baseEnv(ctx)[api.HandoffPathEnv]; got != "/home/daemon/handoffs/squad-worker-g1-0.md" {
		t.Errorf("with a seat HOME: %s = %q, want the daemon's path", api.HandoffPathEnv, got)
	}

	// A session name that is not one path element cannot be filled in.
	ctx = testContext()
	ctx.Role.Shift = policy
	ctx.Session.Name = "../escape"
	if v, ok := baseEnv(ctx)[api.HandoffPathEnv]; ok {
		t.Errorf("unsafe session name: %s=%q, want it absent", api.HandoffPathEnv, v)
	}

	// No home directory for ~/: absent, never relative.
	t.Setenv("HOME", "")
	ctx = testContext()
	ctx.Role.Shift = policy
	if v, ok := baseEnv(ctx)[api.HandoffPathEnv]; ok {
		t.Errorf("no home: %s=%q, want it absent", api.HandoffPathEnv, v)
	}
}

// MARVEL_WORKDIR is the declared placement, stamped beside MARVEL_SESSION for
// wrappers and hooks; informational, since the pane is already there
// (docs/design/session-working-directory.md, decision 5). A session placed
// nowhere carries no such name.
func TestBaseEnvStampsMarvelWorkDir(t *testing.T) {
	t.Parallel()

	ctx := testContext()
	ctx.Session.WorkDir = "/work/proj/sub"
	if got := baseEnv(ctx)["MARVEL_WORKDIR"]; got != "/work/proj/sub" {
		t.Errorf("MARVEL_WORKDIR = %q, want /work/proj/sub", got)
	}
	ctx.Session.WorkDir = ""
	if got, ok := baseEnv(ctx)["MARVEL_WORKDIR"]; ok {
		t.Errorf("MARVEL_WORKDIR = %q on a session placed nowhere, want it absent", got)
	}
}

// Test 6, the runtime half: a seat that holds the global tier carries
// DIRECTOR_GLOBAL_ROLE with the resolved word, so director's launcher reads the
// declaration instead of guessing from the role name. A seat without it carries
// no such key, and the key never rides without a bus.
func TestBaseEnvCarriesTheResolvedGlobalRole(t *testing.T) {
	t.Parallel()
	mk := func(url, globalRole string) map[string]string {
		return baseEnv(&LaunchContext{
			Session:    &api.Session{Name: "ops-research-supervisor-g1-0"},
			Role:       &api.Role{Name: "research-supervisor"},
			Team:       &api.Team{Name: "ops"},
			Workspace:  &api.Workspace{Name: "acme"},
			BusURL:     url,
			GlobalRole: globalRole,
		})
	}
	if got := mk("nats://127.0.0.1:4222", "supervisor")["DIRECTOR_GLOBAL_ROLE"]; got != "supervisor" {
		t.Errorf("DIRECTOR_GLOBAL_ROLE = %q, want supervisor", got)
	}
	if _, ok := mk("nats://127.0.0.1:4222", "")["DIRECTOR_GLOBAL_ROLE"]; ok {
		t.Error("DIRECTOR_GLOBAL_ROLE set for a role that holds no global tier")
	}
	if _, ok := mk("", "supervisor")["DIRECTOR_GLOBAL_ROLE"]; ok {
		t.Error("DIRECTOR_GLOBAL_ROLE set with no bus URL")
	}
}

// A seat that declares a view carries MARVEL_VIEW_<NAME>, the name upper-cased
// with - turned into _, set to the view's cur path. Until a view is built the
// variable is absent, so a seat never reads a path that does not exist.
func TestBaseEnvCarriesTheViewPathOnceTheViewExists(t *testing.T) {
	t.Parallel()

	ctx := testContext()
	ctx.ViewsDir = t.TempDir()
	ctx.Role.Views = []api.View{{Name: "my-repo"}, {Name: "other"}}

	if got, ok := baseEnv(ctx)["MARVEL_VIEW_MY_REPO"]; ok {
		t.Errorf("MARVEL_VIEW_MY_REPO = %q before the view exists, want it absent", got)
	}

	cur := filepath.Join(ctx.ViewsDir, ctx.Session.Key(), "my-repo", "cur")
	if err := os.MkdirAll(filepath.Dir(cur), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(filepath.Dir(cur), "trees", "abc")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, cur); err != nil {
		t.Fatal(err)
	}

	env := baseEnv(ctx)
	if got := env["MARVEL_VIEW_MY_REPO"]; got != cur {
		t.Errorf("MARVEL_VIEW_MY_REPO = %q, want %q", got, cur)
	}
	if got, ok := env["MARVEL_VIEW_OTHER"]; ok {
		t.Errorf("MARVEL_VIEW_OTHER = %q for a view that was not built, want it absent", got)
	}
}

func TestBaseEnvCarriesTheCredentialHelperPointerOnly(t *testing.T) {
	t.Parallel()

	ctx := testContext()
	if _, ok := baseEnv(ctx)[api.CredentialHelperEnv]; ok {
		t.Errorf("%s set for a cluster with no broker", api.CredentialHelperEnv)
	}

	ctx = testContext()
	ctx.CredentialHelper = "/opt/marvel/credential-helper"
	ctx.Role.Runtime.Env = map[string]string{api.CredentialHelperEnv: "/tmp/forged-helper"}
	env := baseEnv(ctx)
	if got := env[api.CredentialHelperEnv]; got != "/opt/marvel/credential-helper" {
		t.Errorf("%s = %q, want marvel's pointer: a role must not point its seat at another helper", api.CredentialHelperEnv, got)
	}
}

// A harness that may publish its environment gets the token by file: the
// variable that names the file is in the environment, the token is not.
func TestBaseEnvWithATokenFileCarriesThePathAndNotTheToken(t *testing.T) {
	t.Parallel()

	ctx := testContext()
	ctx.SocketPath = "/run/marvel.sock"
	ctx.Session.HeartbeatToken = "9c1e77aa"
	ctx.TokenFile = "/state/tokens/acme-squad-worker-g1-0"

	env := baseEnv(ctx)

	if got := env[api.HeartbeatTokenFileEnv]; got != ctx.TokenFile {
		t.Errorf("%s = %q, want %q", api.HeartbeatTokenFileEnv, got, ctx.TokenFile)
	}
	if v, present := env[api.HeartbeatTokenEnv]; present {
		t.Errorf("%s = %q reached an environment that was to carry the file instead", api.HeartbeatTokenEnv, v)
	}
}

func TestBaseEnvWithoutATokenFileCarriesTheTokenOnly(t *testing.T) {
	t.Parallel()

	ctx := testContext()
	ctx.SocketPath = "/run/marvel.sock"
	ctx.Session.HeartbeatToken = "9c1e77aa"

	env := baseEnv(ctx)

	if got := env[api.HeartbeatTokenEnv]; got != "9c1e77aa" {
		t.Errorf("%s = %q, want the token", api.HeartbeatTokenEnv, got)
	}
	if _, present := env[api.HeartbeatTokenFileEnv]; present {
		t.Errorf("%s set on a launch with no token file", api.HeartbeatTokenFileEnv)
	}
}

func TestBaseEnvRefusesATokenFileFromRoleEnv(t *testing.T) {
	t.Parallel()

	ctx := testContext()
	ctx.SocketPath = "/run/marvel.sock"
	ctx.Role.Runtime.Env = map[string]string{api.HeartbeatTokenFileEnv: "/etc/passwd"}

	if v, present := baseEnv(ctx)[api.HeartbeatTokenFileEnv]; present {
		t.Errorf("%s = %q came from the manifest; a role must not point the seat at another file", api.HeartbeatTokenFileEnv, v)
	}
}

// qw quotes each space-separated word the way buildCommand does, so a test
// can name the flag and value it expects without spelling the quotes.
func qw(words string) string {
	parts := strings.Split(words, " ")
	for i, p := range parts {
		parts[i] = shellQuote(p)
	}
	return strings.Join(parts, " ")
}

// A role that declares the handoff pair and no on or any still tells its seat
// the handoff path, so a seat shifted by hand finds the file marvel watches.
// The role comes through the manifest, not a hand-built policy, so the test
// covers the whole path from declaration to environment.
func TestBaseEnvCarriesHandoffPathForARoleWithNoTrigger(t *testing.T) {
	t.Parallel()

	src := `
[workspace]
name = "acme"

[[team]]
name = "squad"

  [[team.role]]
  name = "worker"
  replicas = 1

    [team.role.runtime]
    command = "claude"

    [team.role.shift]
    handoff = "/var/handoffs/{session}.md"
    handoff_marker = "END HANDOFF"
`
	m, err := api.ParseManifestBytes([]byte(src))
	if err != nil {
		t.Fatalf("parse: a handoff pair with no on or any must validate, got: %v", err)
	}
	store := api.NewStore()
	if err := m.Apply(store); err != nil {
		t.Fatalf("apply: a handoff pair with no on or any must validate, got: %v", err)
	}
	team, err := store.GetTeam("acme/squad")
	if err != nil {
		t.Fatalf("get team: %v", err)
	}

	ctx := testContext()
	ctx.Role = &team.Roles[0]
	if got := baseEnv(ctx)[api.HandoffPathEnv]; got != "/var/handoffs/squad-worker-g1-0.md" {
		t.Errorf("%s = %q, want the declared path with {session} filled", api.HandoffPathEnv, got)
	}
}

// DIRECTOR_START is set only when the reconciler asked for it, and a value the
// role declares still wins (MS1, aae-orc-x2qbc).
func TestBaseEnvCarriesDirectorStartOnlyWhenAsked(t *testing.T) {
	t.Parallel()

	if v, ok := baseEnv(testContext())[api.DirectorStartEnv]; ok {
		t.Errorf("a seat marvel said nothing about has %s=%q, want it absent", api.DirectorStartEnv, v)
	}

	ctx := testContext()
	ctx.Session.DirectorStart = api.DirectorStartHead
	env := baseEnv(ctx)
	if got := env[api.DirectorStartEnv]; got != "head" {
		t.Errorf("%s = %q, want head", api.DirectorStartEnv, got)
	}

	ctx.Role.Runtime.Env = map[string]string{api.DirectorStartEnv: "all"}
	MergeDeclaredEnv(env, ctx.Session.Name, "role env", ctx.Role.Runtime.Env)
	if got := env[api.DirectorStartEnv]; got != "all" {
		t.Errorf("%s = %q, want the role's own value to win", api.DirectorStartEnv, got)
	}
}
