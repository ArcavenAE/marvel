package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var mixed1TypeLine = regexp.MustCompile("^Type(?:@\\S+)? (?:\"(.*)\"|`(.*)`)(?: Enter)?$")

func mixed1Read(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
	if err != nil {
		t.Fatalf("the mixed1 reel needs %s: %v", filepath.Join(parts...), err)
	}
	return string(b)
}

// mixed1Shown returns the commands the tape types in view: the Type lines
// between a Show and the next Hide.
func mixed1Shown(t *testing.T) []string {
	t.Helper()
	var shown []string
	visible := false
	for _, line := range strings.Split(mixed1Read(t, "docs", "media", "mixed1.tape"), "\n") {
		switch line = strings.TrimSpace(line); line {
		case "Show":
			visible = true
		case "Hide":
			visible = false
		default:
			if m := mixed1TypeLine.FindStringSubmatch(line); visible && m != nil && m[1]+m[2] != "clear" {
				shown = append(shown, m[1]+m[2])
			}
		}
	}
	return shown
}

// A viewer must not take a simulated seat for a model.
func TestMixed1TapeSaysOnScreenThatTheHarnessesAreSimulated(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	if !strings.Contains(strings.Join(shown, "\n"), "SIMULATED") {
		t.Errorf("no command typed in view says SIMULATED; typed in view: %q", shown)
	}
}

// The reel shows one team, the same verbs reaching each seat, and marvel
// replacing a seat.
func TestMixed1TapeRunsTheBeatsInOrder(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	beats := []string{"marvel work ", "marvel get sessions", "marvel inject ", "marvel capture ", "marvel kill ", "marvel get sessions", "marvel inject ", "marvel capture "}
	next := 0
	for _, cmd := range shown {
		if next < len(beats) && strings.HasPrefix(cmd, beats[next]) {
			next++
		}
	}
	if next != len(beats) {
		t.Errorf("the tape does not run beat %d, %q, in order; typed in view: %q", next+1, beats[next], shown)
	}
}

func TestMixed1TapeRunsTheRealManifestThroughTheSwap(t *testing.T) {
	t.Parallel()
	tape := mixed1Read(t, "docs", "media", "mixed1.tape")
	if !regexp.MustCompile(`scripts/mixed1-swap\.sh .*examples/mixed-team\.toml`).MatchString(tape) {
		t.Error("the tape does not make its manifest with scripts/mixed1-swap.sh from examples/mixed-team.toml")
	}
}

// The committed transcript tells the tape's story: the Tapes workflow runs
// every TestMixed1Transcript test on a freshly written one.
func TestMixed1TranscriptHoldsTheShownCommandsAndTheSeatsReplies(t *testing.T) {
	t.Parallel()
	text := mixed1Read(t, "docs", "media", "mixed1.txt")
	for _, cmd := range mixed1Shown(t) {
		if !strings.Contains(text, "$ "+cmd+"\n") {
			t.Errorf("the transcript has no line %q", "$ "+cmd)
		}
	}
	if !strings.Contains(text, "SIMULATED") {
		t.Error("the transcript does not say the harnesses are SIMULATED")
	}
	if !strings.Contains(text, "received: ") {
		t.Error("the transcript shows no seat printing the line it received")
	}
}
