package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// mixed1SwapOrRefuse runs the swap over a two-role manifest written in a form
// TOML allows. The script may refuse it with a non-zero exit. If it exits 0,
// every role must run the simulator and nothing but image, command and args may
// differ, so a reader never gets a half-swapped or shortened manifest.
func mixed1SwapOrRefuse(t *testing.T, manifest string) {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.toml"), filepath.Join(dir, "out.toml")
	if err := os.WriteFile(in, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	before, beforeRT := mixed1Roles(t, in)
	if len(beforeRT) != 2 {
		t.Fatalf("the fixture has %d roles, want 2", len(beforeRT))
	}
	if said, err := mixed1RunSwap(in, out); err != nil {
		mixed1CheckRefusal(t, out, said)
		return
	}
	after, afterRT := mixed1Roles(t, out)
	if len(afterRT) != len(beforeRT) {
		t.Errorf("the swap exited 0 and left %d roles, want %d", len(afterRT), len(beforeRT))
		return
	}
	for i, rt := range afterRT {
		if rt["image"] != "simulator" || rt["command"] != "marvel-simulator" || !reflect.DeepEqual(rt["args"], []any{"--echo"}) {
			t.Errorf("the swap exited 0 and left role %d on image %v command %v args %v", i, rt["image"], rt["command"], rt["args"])
		}
	}
	for _, rt := range append(beforeRT, afterRT...) {
		delete(rt, "image")
		delete(rt, "command")
		delete(rt, "args")
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("the swap exited 0 and changed more than image, command and args:\nbefore %v\nafter  %v", before, after)
	}
}

// mixed1RunSwap runs the swap script and hands back what it said.
func mixed1RunSwap(in, out string) (string, error) {
	script := filepath.Join("..", "..", "scripts", "mixed1-swap.sh")
	said, err := exec.Command("/bin/bash", script, in, out).CombinedOutput()
	return string(said), err
}

// mixed1CheckRefusal requires that a non-zero exit was the script's own
// refusal, so a crash does not count, and that it left no output behind.
func mixed1CheckRefusal(t *testing.T, out, said string) {
	t.Helper()
	if !strings.Contains(said, "mixed1-swap: ") {
		t.Errorf("the swap failed without its own message: %q", said)
	}
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused swap left a file at its output path (lstat: %v)", err)
	}
	left, err := os.ReadDir(filepath.Dir(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		t.Errorf("the refused swap left %d entries beside its input, want the input alone: %v", len(left), left)
	}
}

// mixed1MustRefuse runs the swap over a manifest it cannot swap in full.
func mixed1MustRefuse(t *testing.T, manifest string) {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.toml"), filepath.Join(dir, "out.toml")
	if err := os.WriteFile(in, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	said, err := mixed1RunSwap(in, out)
	if err == nil {
		t.Errorf("the swap exited 0 on a manifest it must refuse:\n%s", manifest)
		return
	}
	mixed1CheckRefusal(t, out, said)
}

// An args array that never closes must not swallow the tables after it, even
// when a later array's bracket would end the skip.
func TestMixed1SwapRefusesAnUnclosedArgsArray(t *testing.T) {
	t.Parallel()
	open := strings.Replace(mixed1SwapFixture, `      "--tools", "Bash",
    ]
`, `      "--tools", "Bash",
`, 1)
	manifest := strings.Replace(open, `    args = ["-m", "opencode/some-model"]
`, `    args = [
      "-m", "opencode/some-model",
    ]
`, 1)
	if open == mixed1SwapFixture || manifest == open {
		t.Fatal("one of the fixture's args arrays was not found")
	}
	mixed1MustRefuse(t, manifest)
}

// A multi-line string can hold a line that reads as a runtime header, which
// hides a role whose runtime is written another way.
func TestMixed1SwapRefusesAMultilineString(t *testing.T) {
	t.Parallel()
	for name, quote := range map[string]string{"basic": `"""`, "literal": `'''`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			noted := strings.Replace(mixed1SwapFixture, `      KEPT = "yes"
`, "      KEPT = "+quote+"\n[team.role.runtime]\n"+quote+"\n", 1)
			head, _, found := strings.Cut(noted, "    [team.role.runtime]\n    image = \"opencode\"")
			if noted == mixed1SwapFixture || !found {
				t.Fatal("the fixture's env value or second runtime table was not found")
			}
			mixed1MustRefuse(t, head+`    runtime = { image = "opencode", command = "opencode" }
`)
		})
	}
}

// The string itself is refused, not only what it can hide.
func TestMixed1SwapRefusesAHarmlessMultilineString(t *testing.T) {
	t.Parallel()
	for name, quote := range map[string]string{"basic": `"""`, "literal": "'''"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			manifest := strings.Replace(mixed1SwapFixture, `      KEPT = "yes"
`, "      KEPT = "+quote+"\nyes\n"+quote+"\n", 1)
			if manifest == mixed1SwapFixture {
				t.Fatal("the fixture's env value was not found")
			}
			mixed1MustRefuse(t, manifest)
		})
	}
}

// A refusal leaves nothing for a later step to pick up.
func TestMixed1SwapRefusalLeavesNoFile(t *testing.T) {
	t.Parallel()
	manifest := strings.Replace(mixed1SwapFixture, "[team.role.runtime]", `[team.role."runtime"]`, 1)
	if manifest == mixed1SwapFixture {
		t.Fatal("the fixture's runtime header was not found")
	}
	mixed1MustRefuse(t, manifest)
}

// An args array may close on its last element's line.
func TestMixed1SwapArgsClosingOnAnElementLine(t *testing.T) {
	t.Parallel()
	closed := strings.Replace(mixed1SwapFixture, `      "--tools", "Bash",
    ]
`, `      "--tools", "Bash"]
`, 1)
	manifest := strings.Replace(closed, `    args = ["-m", "opencode/some-model"]
`, `    args = [
      "-m", "opencode/some-model",
    ]
`, 1)
	if closed == mixed1SwapFixture || manifest == closed {
		t.Fatal("one of the fixture's args arrays was not found")
	}
	mixed1SwapOrRefuse(t, manifest)
}

// TOML allows spaces inside a table header's brackets.
func TestMixed1SwapSpacedRuntimeHeader(t *testing.T) {
	t.Parallel()
	const header = "[team.role.runtime]\n    image = \"opencode\""
	manifest := strings.Replace(mixed1SwapFixture, header, "[ team.role.runtime ]\n    image = \"opencode\"", 1)
	if manifest == mixed1SwapFixture {
		t.Fatal("the fixture's second runtime header was not found")
	}
	mixed1SwapOrRefuse(t, manifest)
}
