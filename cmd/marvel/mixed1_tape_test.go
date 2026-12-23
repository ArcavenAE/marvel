package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// mixed1TypeLine is a Type line whose text is entered.
var mixed1TypeLine = regexp.MustCompile("^Type(?:@\\S+)? (?:\"(.*)\"|`(.*)`) Enter$")

const (
	mixed1Sup  = "mixed/crew-supervisor-g1-0"
	mixed1Seat = "mixed/crew-opencode-g1-0"
)

// mixed1Read returns a repo file, or "" after marking the test failed, so each
// check that follows fails with its own message.
func mixed1Read(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
	if err != nil {
		t.Errorf("the mixed1 reel needs %s: %v", filepath.Join(parts...), err)
	}
	return string(b)
}

// mixed1Shown returns the commands the tape types and enters in view: the Type
// lines between a Show and the next Hide. A Type line in view that cannot be
// read this way fails the test.
func mixed1Shown(t *testing.T) []string {
	t.Helper()
	var shown []string
	visible := false
	for i, line := range strings.Split(mixed1Read(t, "docs", "media", "mixed1.tape"), "\n") {
		switch line = strings.TrimSpace(line); {
		case line == "Show":
			visible = true
		case line == "Hide":
			visible = false
		case visible && strings.HasPrefix(line, "Type"):
			m := mixed1TypeLine.FindStringSubmatch(line)
			if m == nil {
				t.Errorf("mixed1.tape line %d is typed in view and is not `Type \"...\" Enter`: %s", i+1, line)
			} else if m[1]+m[2] != "clear" {
				shown = append(shown, m[1]+m[2])
			}
		}
	}
	return shown
}

// mixed1Index returns the first index of a shown command with the prefix, or -1.
func mixed1Index(shown []string, prefix string) int {
	return slices.IndexFunc(shown, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// A viewer must not take a simulated seat for a model.
func TestMixed1TapeSaysOnScreenThatTheHarnessesAreSimulated(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	said := slices.IndexFunc(shown, func(c string) bool { return strings.Contains(c, "SIMULATED") })
	if said < 0 || said > mixed1Index(shown, "marvel work ") {
		t.Errorf("no command before the first marvel work says SIMULATED; typed in view: %q", shown)
	}
}

// The reel shows one team, the same verbs reaching each seat, and marvel
// replacing a seat.
func TestMixed1TapeRunsTheBeatsInOrder(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	beats := []string{
		"marvel work ",
		"marvel get sessions",
		"marvel inject " + mixed1Sup + " ",
		"marvel capture " + mixed1Sup,
		"marvel inject " + mixed1Seat + " ",
		"marvel capture " + mixed1Seat,
		"marvel kill " + mixed1Seat,
		"marvel get sessions",
		"marvel inject " + mixed1Seat + " ",
		"marvel capture " + mixed1Seat,
	}
	next := 0
	for _, cmd := range shown {
		if next < len(beats) && strings.HasPrefix(cmd, beats[next]) {
			next++
		}
		if strings.HasPrefix(cmd, "marvel kill ") && cmd != "marvel kill "+mixed1Seat {
			t.Errorf("the tape runs %q; only %s is replaced", cmd, mixed1Seat)
		}
	}
	if next != len(beats) {
		t.Errorf("the tape does not run beat %d, %q, in order; typed in view: %q", next+1, beats[next], shown)
	}
}

func TestMixed1TapeRunsTheRealManifestThroughTheSwap(t *testing.T) {
	t.Parallel()
	mixed1Read(t, "examples", "mixed-team.toml")
	swap := regexp.MustCompile(`scripts/mixed1-swap\.sh +[^ ]*examples/mixed-team\.toml"? +([^ ;&|]+)`)
	out := ""
	for _, line := range strings.Split(mixed1Read(t, "docs", "media", "mixed1.tape"), "\n") {
		if m := swap.FindStringSubmatch(line); m != nil && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			out = strings.Trim(m[1], "\"'`")
		}
	}
	if out == "" {
		t.Error("the tape does not make its manifest with scripts/mixed1-swap.sh from examples/mixed-team.toml")
		return
	}
	shown := mixed1Shown(t)
	i := mixed1Index(shown, "marvel work ")
	if i < 0 || strings.Trim(strings.TrimPrefix(shown[i], "marvel work "), `"'`) != out {
		t.Errorf("marvel work does not use the swapped manifest %s; typed in view: %q", out, shown)
	}
}

// The reel runs on hosts that also run a live fleet.
func TestMixed1TapeGuardsAndTearsDown(t *testing.T) {
	t.Parallel()
	tape := mixed1Read(t, "docs", "media", "mixed1.tape")
	for _, want := range []string{"grep -q '^MARVEL_'", "mktemp -d", "TMUX_TMPDIR", "marvel stop --teardown", "kill-server"} {
		if !strings.Contains(tape, want) {
			t.Errorf("mixed1.tape does not hold %q (the guard, the scratch directories and the teardown of the tape conventions)", want)
		}
	}
	i, j := strings.Index(tape, "marvel stop --teardown"), strings.LastIndex(tape, "kill-server")
	if i < 0 || j < 0 || i > j {
		t.Error("mixed1.tape must run marvel stop --teardown and then kill the scratch tmux server with kill-server")
	}
}

// The committed transcript tells the tape's story: the Tapes workflow runs
// every TestMixed1Transcript test on a freshly written one. Its "$ " lines are
// the tape's commands, and each inject is followed by that seat printing it.
func TestMixed1TranscriptHoldsTheShownCommandsAndTheSeatsReplies(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	// blocks[i] is the output under the i-th "$ " line.
	var commands, blocks []string
	for _, line := range strings.Split(mixed1Read(t, "docs", "media", "mixed1.txt"), "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok {
			commands = append(commands, strings.TrimRight(cmd, " "))
			blocks = append(blocks, "")
		} else if len(blocks) > 0 {
			blocks[len(blocks)-1] += line + "\n"
		}
	}
	if len(shown) == 0 {
		t.Error("the tape types no command in view, so the transcript has nothing to match")
	}
	if !slices.Equal(commands, shown) {
		t.Errorf("the transcript shows the commands %q, want the tape's %q", commands, shown)
	}
	inject := regexp.MustCompile(`^marvel inject (\S+) (?:"([^"]*)"|'([^']*)')`)
	injects := 0
	for i, cmd := range commands {
		m := inject.FindStringSubmatch(cmd)
		if m == nil {
			continue
		}
		injects++
		_, name, _ := strings.Cut(m[1], "/")
		want := "[agent " + name + "] received: " + m[2] + m[3]
		j := i + 1
		for j < len(commands) && commands[j] != "marvel capture "+m[1] {
			j++
		}
		if j == len(commands) || !strings.Contains(blocks[j], want) {
			t.Errorf("after %q the next capture of %s does not show %q", cmd, m[1], want)
		}
	}
	if injects == 0 {
		t.Error("the transcript injects into no seat")
	}
}

// Plan section 6: the example is findable.
func TestMixed1ExampleIsNamedInTheReadmeAndTheDemoPage(t *testing.T) {
	t.Parallel()
	if !strings.Contains(mixed1Read(t, "examples", "README.md"), "`mixed-team`") {
		t.Error("examples/README.md has no row for `mixed-team`")
	}
	if !strings.Contains(mixed1Read(t, "docs", "demo.md"), "examples/mixed-team.toml") {
		t.Error("docs/demo.md does not name examples/mixed-team.toml")
	}
}
