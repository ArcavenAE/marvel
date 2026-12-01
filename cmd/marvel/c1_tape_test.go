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
	`mcp bob inbox_summary '{}'`,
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

func c1TranscriptCommands(transcript string) []string {
	var out []string
	for _, line := range strings.Split(transcript, "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok && strings.HasPrefix(cmd, "mcp ") {
			out = append(out, strings.TrimRight(cmd, " "))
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

// Each shown beat waits for the shell prompt to come back on the cursor's own
// line (Wait+Line), so a beat that runs long is waited for, and the tape keeps no
// fixed per-beat sleep. It is not Wait+Screen: in vhs v0.12.1 Screen matches rows
// 0 to term.rows-1 of the terminal's whole buffer (testing.go, Buffer), so a
// reply taller than the screen pushes its last lines out of what a Screen wait
// reads, and a wait for "shim exit" never matched (Tapes render-only run
// 46640915643, beat 2). Line matches the line under the cursor
// (cursorY+viewportY, CurrentLine in the same file), which stays at the bottom.
// The tape also gives the scratch its own TMPDIR, as the transcript script does.
func TestC1TapeWaitsForEachBeatsPromptAndSetsATmpdir(t *testing.T) {
	tape := readE1File(t, "c1.tape")
	waits := regexp.MustCompile(`(?m)^Wait\+Line@\d+s /\\A\\\$\\z/$`).FindAllString(tape, -1)
	if len(waits) != len(c1Beats) {
		t.Errorf("c1.tape waits for the prompt %d times, want once per beat (%d)", len(waits), len(c1Beats))
	}
	if strings.Contains(tape, "shim exit") && regexp.MustCompile(`(?m)^Wait\+Screen@\d+s /shim`).MatchString(tape) {
		t.Error("c1.tape waits for a line on the whole screen, which a tall reply pushes out of the rows the wait reads")
	}
	for _, line := range strings.Split(tape, "\n") {
		if regexp.MustCompile(`^Sleep [0-9]+s$`).MatchString(strings.TrimSpace(line)) && strings.TrimSpace(line) != "Sleep 1s" && strings.TrimSpace(line) != "Sleep 3s" {
			t.Errorf("c1.tape has %q, a fixed sleep where a wait on the beat's output belongs", line)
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
