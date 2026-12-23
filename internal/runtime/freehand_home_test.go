package runtime

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

func TestFreehandGivesEachSeatItsOwnHome(t *testing.T) {
	t.Parallel()
	spec, ok := (&Freehand{}).SessionHome(freehandContext(t, nil))
	if !ok {
		t.Fatal("freehand must ask for a private home")
	}
	if spec.EnvVar != "FREEHAND_HOME" || !spec.SeedRequired || spec.Seed == nil {
		t.Errorf("EnvVar %q, SeedRequired %v, seeded %v; want FREEHAND_HOME and a required seed", spec.EnvVar, spec.SeedRequired, spec.Seed != nil)
	}
	if spec.PerLogin {
		t.Error("PerLogin is set; a freehand home follows no login directory")
	}
	if spec.Source != "" || len(spec.LinkIn) != 0 {
		t.Errorf("Source %q, LinkIn %v; want nothing from the operator's home", spec.Source, spec.LinkIn)
	}
}

// seedFreehand runs the adapter's seed into an empty directory and returns the
// directory and the parsed config.json.
func seedFreehand(t *testing.T, mutate func(*api.Runtime)) (string, map[string]any) {
	t.Helper()
	spec, _ := (&Freehand{}).SessionHome(freehandContext(t, mutate))
	if spec.Seed == nil {
		t.Fatal("no seed")
	}
	dir := t.TempDir()
	if err := spec.Seed(dir); err != nil {
		t.Fatalf("seed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("config.json: %v", err)
	}
	return dir, cfg
}

// The seeded config holds the guard and the seat's rules, and nothing else: no
// projects entry (the work folder stays untrusted, so its AGENTS.md is not
// loaded), no MCP server and no credential.
func TestFreehandSeed(t *testing.T) {
	t.Parallel()
	guard := executable(t, t.TempDir(), "my guard", "exit 0")
	dir, cfg := seedFreehand(t, func(rt *api.Runtime) { rt.Freehand = &api.FreehandRuntime{Guard: guard} })

	var keys []string
	for k := range cfg {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"hooks", "shell_environment_policy", "unbounded_connection_retries"}
	if !slices.Equal(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	hooks := map[string]any{"pre_bash": []any{map[string]any{"command": shellQuote(guard)}}}
	if !reflect.DeepEqual(cfg["hooks"], hooks) {
		t.Errorf("hooks = %v, want %v", cfg["hooks"], hooks)
	}
	if cfg["unbounded_connection_retries"] != false {
		t.Errorf("unbounded_connection_retries %v, want false", cfg["unbounded_connection_retries"])
	}
	// Only the key is excluded, by name: freehand's default excludes would
	// also drop marvel's heartbeat token variables.
	policy := map[string]any{
		"inherit": "all", "ignore_default_excludes": true, "exclude": []any{bedrockKey},
	}
	if !reflect.DeepEqual(cfg["shell_environment_policy"], policy) {
		t.Errorf("shell_environment_policy = %v, want %v", cfg["shell_environment_policy"], policy)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("%d files in the home, want only config.json (no auth.json)", len(entries))
	}
	info, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("config.json mode %v, want 0600", info.Mode().Perm())
	}

	// The home is reused, so the seed overwrites what a run left there.
	path := filepath.Join(dir, "config.json")
	seeded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	altered := `{"projects":{"/w":"trusted"},"padding":"` + strings.Repeat("x", len(seeded)) + `"}`
	if err := os.WriteFile(path, []byte(altered), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, _ := (&Freehand{}).SessionHome(freehandContext(t, func(rt *api.Runtime) { rt.Freehand = &api.FreehandRuntime{Guard: guard} }))
	if err := spec.Seed(dir); err != nil {
		t.Fatalf("seed again: %v", err)
	}
	if again, _ := os.ReadFile(path); !bytes.Equal(again, seeded) {
		t.Errorf("an altered config.json survived the seed: %s", again)
	}
}

// A seat the adapter will refuse needs no seed, and must not be held by one.
func TestFreehandSeedWithoutAGuardWritesNothing(t *testing.T) {
	t.Parallel()
	spec, _ := (&Freehand{}).SessionHome(freehandContext(t, func(rt *api.Runtime) { rt.Freehand = nil }))
	if spec.Seed == nil {
		t.Fatal("no seed")
	}
	dir := t.TempDir()
	if err := spec.Seed(dir); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%d files written for a seat with no guard", len(entries))
	}
}

func TestFreehandIsRegistered(t *testing.T) {
	t.Parallel()
	a := NewRegistry().Resolve("freehand")
	if a.Name() != "freehand" {
		t.Fatalf("Resolve(freehand) = %q", a.Name())
	}
	if _, ok := a.(SessionHomeAssigner); !ok {
		t.Error("freehand must give each seat a private home")
	}
}

func TestFreehandTaskIsLastArg(t *testing.T) {
	t.Parallel()
	ctx := freehandContext(t, func(rt *api.Runtime) { rt.Args = []string{"--model", "us.openai.gpt-5.4"} })
	_, _, args, _ := runLaunch(t, prepareFreehand(t, ctx).Command, bedrockKey+"=stand-in")
	if n := len(args); n == 0 || args[n-1] != "--print="+ctx.Session.Runtime.Prompt {
		t.Errorf("args = %q, want the task last, as one --print= argument", args)
	}
}

// A guard that is named is seeded, whether or not it can run at the moment of
// the seed: the launch test is what refuses a guard that cannot.
func TestFreehandSeedsWheneverAGuardIsNamed(t *testing.T) {
	t.Parallel()
	guard := filepath.Join(t.TempDir(), "not-there-yet")
	_, cfg := seedFreehand(t, func(rt *api.Runtime) { rt.Freehand = &api.FreehandRuntime{Guard: guard} })
	if cfg["hooks"] == nil {
		t.Error("no hook seeded for a named guard")
	}
}
