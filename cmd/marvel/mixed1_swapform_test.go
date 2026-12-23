package main

import (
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
	script := filepath.Join("..", "..", "scripts", "mixed1-swap.sh")
	if _, err := exec.Command("/bin/bash", script, in, out).CombinedOutput(); err != nil {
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
