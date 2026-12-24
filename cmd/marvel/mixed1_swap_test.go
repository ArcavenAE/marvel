package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/arcavenae/marvel/internal/api"
)

const mixed1SwapFixture = `[workspace]
name = "fixture"

[[team]]
name = "crew"

  [[team.role]]
  name = "supervisor"
  replicas = 1
  restart_policy = "never"

    [team.role.runtime]
    image = "claude"
    command = "claude"
    context_feed = "statusline"
    args = [
      "--model", "sonnet",
      "--tools", "Bash",
    ]

      [team.role.runtime.env]
      KEPT = "yes"

  [[team.role]]
  name = "opencode"
  replicas = 1

    [team.role.runtime]
    image = "opencode"
    command = "opencode"
    args = ["-m", "opencode/some-model"]
`

// mixed1Roles decodes a manifest and hands back the whole document and its
// roles' runtime tables.
func mixed1Roles(t *testing.T, path string) (map[string]any, []map[string]any) {
	t.Helper()
	var doc map[string]any
	if _, err := toml.DecodeFile(path, &doc); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	var runtimes []map[string]any
	teams, _ := doc["team"].([]map[string]any)
	for _, team := range teams {
		roles, _ := team["role"].([]map[string]any)
		for _, role := range roles {
			rt, ok := role["runtime"].(map[string]any)
			if !ok {
				t.Fatalf("%s: role %v has no runtime table", path, role["name"])
			}
			runtimes = append(runtimes, rt)
		}
	}
	return doc, runtimes
}

// mixed1Seats is the seats the reel drives and the harness each runs.
var mixed1Seats = map[string]string{"supervisor": "claude", "opencode": "opencode"}

// mixed1CheckSeats reads path the way marvel does and requires an interactive
// seat for each of mixed1Seats, running command(role).
func mixed1CheckSeats(t *testing.T, path string, command func(role string) string) {
	t.Helper()
	m, err := api.ParseManifest(path)
	if err != nil {
		t.Errorf("marvel does not accept %s: %v", path, err)
		return
	}
	found := map[string]bool{}
	for _, team := range m.Teams {
		for _, role := range team.Roles {
			found[role.Name] = true
			want := command(role.Name)
			if role.Runtime.Image != want {
				t.Errorf("%s: role %s runs image %q, want %q", path, role.Name, role.Runtime.Image, want)
			}
			if role.Runtime.Mode == api.RuntimeModeHeadless {
				t.Errorf("%s: role %s is headless, and the reel types into interactive seats", path, role.Name)
			}
		}
	}
	for name := range mixed1Seats {
		if !found[name] {
			t.Errorf("%s has no role %q", path, name)
		}
	}
}

// The tape runs the real manifest with only the harnesses swapped for the
// simulator, so the swap may change image, command and args and nothing else.
func TestMixed1SwapChangesOnlyImageCommandAndArgs(t *testing.T) {
	t.Parallel()
	fixture := filepath.Join(t.TempDir(), "fixture.toml")
	if err := os.WriteFile(fixture, []byte(mixed1SwapFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join("..", "..", "examples", "mixed-team.toml")
	for name, in := range map[string]string{"fixture": fixture, "examples/mixed-team.toml": real} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mixed1CheckSeats(t, in, func(role string) string { return mixed1Seats[role] })
			out := filepath.Join(t.TempDir(), "out.toml")
			script := filepath.Join("..", "..", "scripts", "mixed1-swap.sh")
			if said, err := exec.Command("/bin/bash", script, in, out).CombinedOutput(); err != nil {
				t.Fatalf("scripts/mixed1-swap.sh <in> <out> did not write the swapped manifest: %v\n%s", err, said)
			}
			mixed1CheckSeats(t, out, func(string) string { return "simulator" })
			before, beforeRT := mixed1Roles(t, in)
			after, afterRT := mixed1Roles(t, out)
			if len(afterRT) != len(beforeRT) || len(afterRT) == 0 {
				t.Fatalf("the swapped manifest has %d roles, want %d", len(afterRT), len(beforeRT))
			}
			for i, rt := range afterRT {
				if rt["image"] != "simulator" || rt["command"] != "marvel-simulator" {
					t.Errorf("role %d runs image %v command %v, want simulator and marvel-simulator", i, rt["image"], rt["command"])
				}
				if want := []any{"--echo"}; !reflect.DeepEqual(rt["args"], want) {
					t.Errorf("role %d args are %v, want %v", i, rt["args"], want)
				}
			}
			for _, rt := range append(beforeRT, afterRT...) {
				delete(rt, "image")
				delete(rt, "command")
				delete(rt, "args")
			}
			if !reflect.DeepEqual(before, after) {
				t.Errorf("the swap changed more than image, command and args:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}
