package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The tests here read docs/media/c1.txt, the transcript the Tapes workflow's
// transcript dispatch writes from scripts/c1-transcript.sh. They were added in the
// commit that holds the transcript of dispatch run 46647100857.

// c1MaxBeatLines is the most lines a beat may print, command line and exit line
// included. A Wait+Screen in vhs v0.12.1 reads rows 0 to term.rows-1 of the
// buffer, so a beat taller than the screen hides its exit line from the wait.
// term.rows for Height 900, FontSize 14 and Padding 16 comes from the browser's
// term.fit (vhs.go) and has not been measured. Render-only run 46647121922
// matched all five waits with the largest beat at 35 lines, so the screen holds
// at least that; the repo's own model of the screen is 50 rows
// (tape_hidden_test.go). Forty is a ceiling a beat has not been shown to fit,
// kept above today's largest beat, and a beat past 35 needs a render to confirm.
const c1MaxBeatLines = 40

func c1TranscriptCommands(transcript string) []string {
	var out []string
	for _, line := range strings.Split(transcript, "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok && strings.HasPrefix(cmd, "mcp ") {
			out = append(out, strings.TrimRight(cmd, " "))
		}
	}
	return out
}

func TestC1TranscriptShowsTheTapesCommandsInOrder(t *testing.T) {
	got := c1TranscriptCommands(readE1File(t, "c1.txt"))
	if !slices.Equal(got, c1Beats) {
		t.Errorf("c1.txt runs %q, want %q", got, c1Beats)
	}
}

func TestC1TranscriptIsPlainASCIIWithNoHostPath(t *testing.T) {
	for i, line := range strings.Split(readE1File(t, "c1.txt"), "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("c1.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, root := range []string{"/Users/", "/home/", "/private/tmp/", "/var/folders/", "/tmp/"} {
			if strings.Contains(line, root) {
				t.Errorf("c1.txt line %d holds a %s path from the recording host", i+1, root)
				break
			}
		}
	}
}

// The asker's question reaches the second agent, and only after it was sent:
// the first wait of bob prints the question, and alice's wait prints the answer.
func TestC1TranscriptCarriesTheQuestionAndItsAnswer(t *testing.T) {
	tr := readE1File(t, "c1.txt")
	if got := c1Output(tr, 2); !strings.Contains(got, c1Question) {
		t.Errorf("bob's wait does not print the question %q: %q", c1Question, got)
	} else if !strings.Contains(got, "REQUEST") {
		t.Errorf("bob's wait does not show the question as a REQUEST: %q", got)
	}
	if got := c1Output(tr, 4); !strings.Contains(got, c1Answer) {
		t.Errorf("alice's wait does not print the answer %q: %q", c1Answer, got)
	} else if !strings.Contains(got, "INFORM") {
		t.Errorf("alice's wait does not show the answer as an INFORM: %q", got)
	}
	// A send that the bus took says so; empty output or a refusal is not that.
	for _, i := range []int{0, 3} {
		if got := c1Output(tr, i); !strings.Contains(got, "accepted for delivery") {
			t.Errorf("the output of beat %d (%s) does not read \"accepted for delivery\": %q", i+1, c1Beats[i], got)
		}
	}
}

// Nothing is lost while the receiver is away: before bob reads, his inbox
// summary already counts the waiting question.
func TestC1TranscriptShowsTheQuestionWaitingBeforeItIsRead(t *testing.T) {
	got := c1Output(readE1File(t, "c1.txt"), 1)
	if !strings.Contains(got, c1Question[:20]) && !strings.Contains(got, `"total": 1`) && !strings.Contains(got, `"total":1`) {
		t.Errorf("bob's inbox summary shows no waiting question: %q", got)
	}
}

// Each shim ends cleanly when its stdin ends, and the transcript shows the
// status: the last line printed after every mcp command reads "shim exit: 0".
// The line comes from scripts/c1-mcp.sh, which closes the shim's stdin once the
// reply is written. If the shim has not ended 30 seconds after it started, the
// helper sends it TERM, and the status then printed is not 0; a "shim exit: 0"
// means the shim ended on its own.
func TestC1TranscriptShowsEachShimEndingCleanlyOnEOF(t *testing.T) {
	tr := readE1File(t, "c1.txt")
	for i := range c1Beats {
		var last string
		for _, line := range strings.Split(strings.TrimRight(c1Output(tr, i), "\n"), "\n") {
			if strings.TrimSpace(line) != "" {
				last = strings.TrimSpace(line)
			}
		}
		if last != "shim exit: 0" {
			t.Errorf("the output of beat %d (%s) ends with %q, want \"shim exit: 0\"", i+1, c1Beats[i], last)
		}
	}
}

func TestC1TranscriptBeatsFitTheScreen(t *testing.T) {
	tr := readE1File(t, "c1.txt")
	for i := range c1Beats {
		out := strings.TrimRight(c1Output(tr, i), "\n")
		n := len(strings.Split(out, "\n")) + 1 // the beat's own "$ command" line
		if n > c1MaxBeatLines {
			t.Errorf("beat %d (%s) prints %d lines, want at most %d so its exit line stays on the screen", i+1, c1Beats[i], n, c1MaxBeatLines)
		}
	}
}

// Beat 2 shows one named field of bob's inbox summary, typed in the command, so
// what a viewer sees typed is what produced the output: the summary block, which
// holds the waiting question, and none of the cue or lane blocks around it.
func TestC1TranscriptBeatTwoShowsOnlyTheSummaryField(t *testing.T) {
	out := c1Output(readE1File(t, "c1.txt"), 1)
	if !strings.HasPrefix(strings.TrimLeft(out, "\n"), `  "summary": {`) {
		t.Errorf("beat 2 does not start at the summary field: %q", out[:min(len(out), 60)])
	}
	if !strings.Contains(out, c1Question) {
		t.Error("beat 2 does not show the waiting question")
	}
	for _, other := range []string{`"cue"`, `"lane"`, `"cue_counts"`} {
		if regexp.MustCompile(other).MatchString(out) {
			t.Errorf("beat 2 shows %s, a field it did not select", other)
		}
	}
}
