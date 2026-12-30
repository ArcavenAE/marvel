package main

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The C1 tape (docs/media/c1.tape) shows two agents on a scratch localhost bus:
// one sends a question through the director-mcp shim, the other reads it and
// answers, and the first reads the answer. Its committed transcript
// (docs/media/c1.txt, written by scripts/c1-transcript.sh) holds the same
// commands. scripts/c1-setup.sh fetches the pinned tools. These tests hold the
// three together, with e1_tape_test.go's file reader.

const (
	c1Question = "Deploy to staging now, or wait for the freeze to lift?"
	c1Answer   = "Wait. The freeze lifts at 14:00."

	c1ShimTag     = "director-mcp-alpha-20261128-212850-79f537e"
	c1ShimSHA     = "43355d25089f87312b1ff132dbe094e16136627515815ba74a7fc5a6246cd077"
	c1BusCommit   = "4fb0391b36c17f17b38de1dd7ea33d43fb20b065"
	c1BusScript   = "17424cf260be7e6f0cb775ff212efdb2a76d0f56a06b14ed873f858847e8f807"
	c1NatsServer  = "v2.15.3"
	c1NatsCLI     = "v0.5.2"
	c1SetupScript = "scripts/c1-setup.sh"
	c1MCPScript   = "scripts/c1-mcp.sh"
)

// c1Beats are the commands the C1 story is made of, in order.
var c1Beats = []string{
	`mcp alice send_message '{"to":"agent://demo/bob","workspace":"demo","cold":true,"performative":"REQUEST","text":"` + c1Question + `"}'`,
	`mcp bob inbox_summary '{}' summary`,
	`mcp bob wait_for_message '{"max":1}'`,
	`mcp bob send_message '{"to":"agent://demo/alice","workspace":"demo","cold":true,"performative":"INFORM","text":"` + c1Answer + `"}'`,
	`mcp alice wait_for_message '{"max":1}'`,
}

func readC1Repo(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("%s cannot be read, and C1 needs it committed: %v", rel, err)
	}
	return string(data)
}

// c1TapeCommands returns the mcp commands the tape shows: each Type of a line
// starting "mcp " that is entered while the recording is not hidden.
func c1TapeCommands(tape string) []string {
	var out []string
	hidden := false
	for _, line := range strings.Split(tape, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "Hide":
			hidden = true
		case line == "Show":
			hidden = false
		case !hidden && strings.HasPrefix(line, "Type"):
			_, rest, ok := strings.Cut(line, " ")
			rest = strings.TrimSpace(rest)
			if !ok || rest == "" || !strings.ContainsRune("\"'`", rune(rest[0])) {
				continue
			}
			end := strings.LastIndexByte(rest, rest[0])
			if end <= 0 || !strings.Contains(rest[end+1:], "Enter") {
				continue
			}
			if cmd := rest[1:end]; strings.HasPrefix(cmd, "mcp ") {
				out = append(out, cmd)
			}
		}
	}
	return out
}

// c1Output returns what the transcript printed after the n-th "$ mcp" command
// (0-based) and before the next "$ " or "# " line, or "" when there is no such
// command.
func c1Output(transcript string, n int) string {
	seen := -1
	var b strings.Builder
	for _, line := range strings.Split(transcript, "\n") {
		if strings.HasPrefix(line, "$ ") || strings.HasPrefix(line, "# ") {
			if seen == n {
				return b.String()
			}
			if strings.HasPrefix(line, "$ mcp ") {
				seen++
			}
			continue
		}
		if seen == n {
			b.WriteString(line + "\n")
		}
	}
	if seen == n {
		return b.String()
	}
	return ""
}

func TestC1TapeWritesOnlyIgnoredMedia(t *testing.T) {
	outputs := 0
	for _, line := range strings.Split(readE1File(t, "c1.tape"), "\n") {
		target, ok := strings.CutPrefix(strings.TrimSpace(line), "Output ")
		if !ok {
			continue
		}
		outputs++
		target = strings.Trim(strings.TrimSpace(target), "\"'`")
		if ext := path.Ext(target); ext == ".txt" || ext == ".ascii" {
			t.Errorf("c1.tape declares the text output %q; the transcript is written by scripts/c1-transcript.sh", target)
		}
		if !strings.HasPrefix(target, "out/") {
			t.Errorf("c1.tape writes %q; its media goes under out/", target)
		}
	}
	if outputs == 0 {
		t.Error("c1.tape declares no Output, so a render records nothing")
	}
}

func TestC1TapeShowsTheBeatsInOrder(t *testing.T) {
	shown := c1TapeCommands(readE1File(t, "c1.tape"))
	if !slices.Equal(shown, c1Beats) {
		t.Errorf("c1.tape shows %q, want %q", shown, c1Beats)
	}
}

// The tools are pinned by tag or version and by sha256, in one script that the
// tape and the transcript script both call.
func TestC1SetupPinsEveryToolByVersionAndChecksum(t *testing.T) {
	s := readC1Repo(t, c1SetupScript)
	for _, want := range []string{c1ShimTag, c1ShimSHA, c1BusCommit, c1BusScript, c1NatsServer, c1NatsCLI} {
		if !strings.Contains(s, want) {
			t.Errorf("%s does not name %s", c1SetupScript, want)
		}
	}
	if !strings.Contains(s, "set -euo pipefail") {
		t.Errorf("%s does not set -euo pipefail", c1SetupScript)
	}
	if !strings.Contains(s, "sha256sum") {
		t.Errorf("%s does not verify a checksum with sha256sum", c1SetupScript)
	}
	if pipe := regexp.MustCompile(`\|\s*(sh|bash)\b`); pipe.MatchString(s) {
		t.Errorf("%s pipes into a shell", c1SetupScript)
	}
	for _, bad := range []string{"latest", "npm ", "pip ", "uv ", "uvx"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s holds %q, which the fleet rules and the pins rule out", c1SetupScript, bad)
		}
	}
}

func TestC1TapeAndTranscriptScriptUseTheSetupScript(t *testing.T) {
	if !strings.Contains(readE1File(t, "c1.tape"), c1SetupScript) {
		t.Errorf("c1.tape does not run %s in its hidden setup", c1SetupScript)
	}
	if !strings.Contains(readC1Repo(t, "scripts/c1-transcript.sh"), "c1-setup.sh") {
		t.Error("scripts/c1-transcript.sh does not call c1-setup.sh")
	}
}

// The tape and the transcript script run one helper for every shim launch, so a
// recording and its transcript cannot differ in how a command runs.
func TestC1TapeAndTranscriptScriptShareOneShimHelper(t *testing.T) {
	if !strings.Contains(readE1File(t, "c1.tape"), c1MCPScript) {
		t.Errorf("c1.tape does not run %s", c1MCPScript)
	}
	if !strings.Contains(readC1Repo(t, "scripts/c1-transcript.sh"), "c1-mcp.sh") {
		t.Error("scripts/c1-transcript.sh does not call c1-mcp.sh")
	}
	if strings.Contains(readE1File(t, "c1.tape"), "director-mcp 2>") {
		t.Error("c1.tape launches director-mcp itself instead of through c1-mcp.sh")
	}
}

// Each shown beat waits for its own "shim exit" line, so a beat that runs long
// is waited for and one that fails stops the render, and the tape keeps no fixed
// per-beat sleep. The wait is Wait+Screen, which in vhs v0.12.1 matches rows 0 to
// term.rows-1 of the terminal's buffer (testing.go, Buffer; term.rows comes from
// term.fit, vhs.go). A beat whose output is taller than the screen pushes the
// exit line out of those rows (Tapes render-only run 46640915643, beat 2, a
// 57-line reply), so every beat must print fewer lines than that; the transcript
// test holds each beat to c1MaxBeatLines. The tape also gives the scratch its own
// TMPDIR, as the transcript script does.
func TestC1TapeWaitsForEachBeatsExitLineAndSetsATmpdir(t *testing.T) {
	tape := readE1File(t, "c1.tape")
	waits := regexp.MustCompile(`(?m)^Wait\+Screen@\d+s /shim exit: \\d\+/$`).FindAllString(tape, -1)
	if len(waits) != len(c1Beats) {
		t.Errorf("c1.tape waits for the exit line %d times, want once per beat (%d)", len(waits), len(c1Beats))
	}
	if regexp.MustCompile(`(?m)^Wait\+Line`).MatchString(tape) {
		t.Error("c1.tape waits on the cursor line, which does not stop a render when a beat fails")
	}
	// After each exit-line wait the tape holds the finished reply on screen long
	// enough to read before the hidden clear: 4 seconds for the short beats, 6 for
	// beats 3 and 5, whose replies are about 35 lines. The only other whole-second
	// Sleep is the hidden teardown's 3 seconds.
	holds := []string{"Sleep 4s", "Sleep 4s", "Sleep 6s", "Sleep 4s", "Sleep 6s"}
	lines := strings.Split(tape, "\n")
	seen, skip := 0, -1
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if i == skip {
			continue // the hold just checked
		}
		if regexp.MustCompile(`^Wait\+Screen@\d+s /shim exit`).MatchString(line) {
			if seen < len(holds) && (i+1 >= len(lines) || strings.TrimSpace(lines[i+1]) != holds[seen]) {
				t.Errorf("beat %d: the line after its exit-line wait is %q, want %q", seen+1, strings.TrimSpace(lines[min(i+1, len(lines)-1)]), holds[seen])
			}
			seen++
			skip = i + 1
			continue
		}
		if regexp.MustCompile(`^Sleep [0-9]+s$`).MatchString(line) && line != "Sleep 3s" {
			t.Errorf("c1.tape has %q, a fixed sleep outside the reading holds and the teardown", line)
		}
	}
	if !strings.Contains(tape, `export TMPDIR="$C1/tmp"`) {
		t.Error("c1.tape does not set TMPDIR to a directory under its scratch")
	}
}

// The recording runs on a bus of its own and never on the live one.
func TestC1KeepsAwayFromTheLiveBus(t *testing.T) {
	tape := readE1File(t, "c1.tape")
	script := readC1Repo(t, "scripts/c1-transcript.sh")
	for name, text := range map[string]string{"c1.tape": tape, "scripts/c1-transcript.sh": script} {
		if !strings.Contains(text, "director-tape-bus start") {
			t.Errorf("%s does not start a scratch bus with director-tape-bus start", name)
		}
		if strings.Contains(text, "127.0.0.1:4222") || strings.Contains(text, "nats-global") {
			t.Errorf("%s names a live bus", name)
		}
	}
	if !strings.Contains(tape, "DIRECTOR_") || !strings.Contains(tape, "MARVEL_") {
		t.Error("c1.tape does not guard against inherited DIRECTOR_ and MARVEL_ variables")
	}
	for _, v := range []string{"DIRECTOR_", "NATS_", "MARVEL_"} {
		if !strings.Contains(script, v) {
			t.Errorf("scripts/c1-transcript.sh never mentions %s, so it cannot refuse or clear it", v)
		}
	}
}

func TestC1HelperPrintsTheShimExitStatusAfterEOF(t *testing.T) {
	helper := readC1Repo(t, c1MCPScript)
	if !strings.Contains(helper, "shim exit: ") {
		t.Errorf("%s does not print \"shim exit: \" with the shim's status", c1MCPScript)
	}
	for _, name := range []string{c1MCPScript, "scripts/c1-transcript.sh"} {
		if m := regexp.MustCompile(`kill\s+(-9|-KILL|-s\s*KILL)|pkill|\btimeout\b`).FindString(readC1Repo(t, name)); m != "" {
			t.Errorf("%s uses %q, so an exit status would not be the shim's own", name, m)
		}
	}
}

// The transcript script refuses inherited fleet variables before it fetches or
// starts anything, so a run never reaches a live bus or daemon.
func TestC1TranscriptScriptRefusesFleetVariablesBeforeItFetches(t *testing.T) {
	s := readC1Repo(t, "scripts/c1-transcript.sh")
	guard := strings.Index(s, "MARVEL_")
	fetch := strings.Index(s, "c1-setup.sh")
	if guard < 0 || fetch < 0 || guard > fetch {
		t.Errorf("scripts/c1-transcript.sh checks MARVEL_ at byte %d and calls c1-setup.sh at byte %d, want the check first", guard, fetch)
	}
}

// The reader the transcript tests rely on returns the right slice for every
// beat, the first, a middle one and the last; it passes now and must keep passing.
func TestC1OutputReadsEachBeatsOwnLines(t *testing.T) {
	tr := "# one\n$ mcp a x '{}'\nA1\nA2\n$ mcp b y '{}'\nB1\n# two\n$ mcp c z '{}'\nC1"
	for n, want := range []string{"A1\nA2\n", "B1\n", "C1\n"} {
		if got := c1Output(tr, n); got != want {
			t.Errorf("c1Output(%d) = %q, want %q", n, got, want)
		}
	}
	if got := c1Output(tr, 3); got != "" {
		t.Errorf("c1Output(3) = %q, want nothing for a beat that is not there", got)
	}
}
