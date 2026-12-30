package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/arcavenae/marvel/internal/api"
)

// testDirectorCommand is an absolute, executable regular file: the running
// test binary. Nothing here starts it.
var testDirectorCommand, _ = os.Executable()

func directorGoose(rt *api.Runtime) {
	rt.Goose = &api.GooseRuntime{Posture: api.GoosePostureAuto, DirectorCommand: testDirectorCommand}
}

// seededGooseExtensions runs the launch's Seed step and returns config.yaml's
// extensions map.
func seededGooseExtensions(t *testing.T, ctx *LaunchContext) map[string]any {
	t.Helper()
	spec, ok := (&Goose{}).SessionHome(ctx)
	if !ok || spec.Seed == nil {
		t.Fatalf("SessionHome = %+v, %v", spec, ok)
	}
	dir := t.TempDir()
	if err := spec.Seed(dir); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(readFile(t, filepath.Join(dir, "config", "config.yaml")), &cfg); err != nil {
		t.Fatalf("config.yaml: %v", err)
	}
	exts, _ := cfg["extensions"].(map[string]any)
	return exts
}

func TestGooseSeedsTheDirectorAsAStdioExtension(t *testing.T) {
	t.Parallel()
	exts := seededGooseExtensions(t, gooseContext(t, directorGoose))
	d, _ := exts["director"].(map[string]any)
	if d == nil {
		t.Fatalf("config.yaml carries no director extension: %v", exts)
	}
	args, isList := d["args"].([]any)
	if d["enabled"] != true || d["type"] != "stdio" || d["name"] != "director" ||
		d["cmd"] != testDirectorCommand || !isList || len(args) != 0 {
		t.Errorf("director extension = %v, want an enabled stdio entry running %s with an empty args list", d, testDirectorCommand)
	}
}

func TestGooseSeedKeepsTheBuiltinsBesideTheDirector(t *testing.T) {
	t.Parallel()
	exts := seededGooseExtensions(t, gooseContext(t, func(rt *api.Runtime) {
		directorGoose(rt)
		rt.Goose.Extensions = []string{"developer"}
	}))
	if len(exts) != 2 || exts["developer"] == nil || exts["director"] == nil {
		t.Errorf("extensions = %v, want developer and director", exts)
	}
}

// A headless launch names the director on the command line and must not also
// load config.yaml's entry: goose refuses to start when an explicitly named
// extension is already in use (v1.57.0, disambiguate_stdio_extension_names).
func TestGooseHeadlessLaunchPassesTheDirectorOnce(t *testing.T) {
	t.Parallel()
	for name, extensions := range map[string][]string{"no builtins": nil, "builtins": {"developer"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := gooseContext(t, func(rt *api.Runtime) {
				headless(rt)
				directorGoose(rt)
				rt.Goose.Extensions = extensions
			})
			ctx.SandboxProfile = "/etc/marvel/goose.sb"
			res, err := (&Goose{}).Prepare(ctx)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			want := []string{"'--no-profile'", "'--with-extension' 'director:" + testDirectorCommand + "'"}
			if extensions != nil {
				want = append(want, "'--with-builtin' 'developer'")
			}
			for _, w := range want {
				if strings.Count(res.Command, w) != 1 {
					t.Errorf("command %q does not carry %q exactly once", res.Command, w)
				}
			}
			if extensions == nil && strings.Contains(res.Command, "--with-builtin") {
				t.Errorf("command %q carries --with-builtin for a role with none", res.Command)
			}
		})
	}
}

// An interactive goose reads config.yaml, so a flag beside it would be the
// second load.
func TestGooseInteractiveLaunchLeavesTheDirectorToTheConfig(t *testing.T) {
	t.Parallel()
	ctx := gooseContext(t, directorGoose)
	res, err := (&Goose{}).Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if strings.Contains(res.Command, "--with-extension") {
		t.Errorf("interactive command %q carries --with-extension", res.Command)
	}
	if seededGooseExtensions(t, ctx)["director"] == nil {
		t.Error("an interactive director seat has no director extension in config.yaml")
	}
}
