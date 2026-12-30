package main

import (
	"context"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/shorttmp"
)

// The M3 tape (docs/media/m3.tape) and its committed transcript
// (docs/media/m3.txt, written by scripts/m3-transcript.sh) show one story:
// read a running agent's pane with marvel capture, type into it with marvel
// inject, and do the same with tmux capture-pane and tmux send-keys. The agent
// is the simulator, which prints a line on each tick and never reads its input,
// so what the story shows is the pane and the typed line, and nothing the agent
// answers. These tests hold the tape and the transcript together, and hold both
// to what is true. They share no helper with E1, which stays as it is.

const (
	m3Prompt = "note to self, ThreeDoors is a scratch fixture"
	m3Key    = `default/run-[0-9]+`
	m3Tmux   = `tmux -L marvel-[0-9a-f]+`
	m3Pane   = `%[0-9]+`
	m3Quoted = `"[^"]+"`
	// m3Title is the ruled title of the story (director's ruling). It is
	// carried by the header of docs/media/m3.tape, which the page copies.
	m3Title = "Read and type into a running agent's pane"
)

// m3Started matches the simulator's first line. The simulator adapter passes
// --name <session>, so the name is the session's, not "simulator".
var m3Started = regexp.MustCompile(`^\[agent [^\]]+\] starting\b`)

// m3SimLine matches a line the simulator prints itself, by the verbs it prints
// (cmd/simulator/main.go and internal/simulator/engine.go). A line that only
// wears the "[agent <name>]" prefix, such as a reply, does not match.
var m3SimLine = regexp.MustCompile(`^\[agent [^\]]+\] (?:starting \||context: |compression complete: |context pressure |heartbeat error: |shutting down$|loaded script: |lua error: )`)

// m3Beat is one command of the story: how the tape types it, and how the
// transcript records it once the shell has filled in the key, server and pane.
type m3Beat struct {
	name       string
	tape       *regexp.Regexp
	transcript *regexp.Regexp
}

func m3Re(s string) *regexp.Regexp { return regexp.MustCompile("^" + s + "$") }

var m3Beats = []m3Beat{
	{"run", m3Re(`marvel run marvel-simulator`), m3Re(`marvel run marvel-simulator`)},
	{"list", m3Re(`marvel get sessions --columns name`), m3Re(`marvel get sessions --columns name`)},
	{"capture before", m3Re(`marvel capture \$key`), m3Re(`marvel capture ` + m3Key)},
	{"inject", m3Re(`marvel inject \$key "` + m3Prompt + `" --enter`), m3Re(`marvel inject ` + m3Key + ` "` + m3Prompt + `" --enter`)},
	{"capture after", m3Re(`marvel capture \$key`), m3Re(`marvel capture ` + m3Key)},
	{"tmux capture", m3Re(`tmux -L \$srv capture-pane -p -t \$pane`), m3Re(m3Tmux + ` capture-pane -p -t ` + m3Pane)},
	{"tmux send-keys", m3Re(`tmux -L \$srv send-keys -t \$pane -l ` + m3Quoted), m3Re(m3Tmux + ` send-keys -t ` + m3Pane + ` -l ` + m3Quoted)},
	{"tmux capture again", m3Re(`tmux -L \$srv capture-pane -p -t \$pane`), m3Re(m3Tmux + ` capture-pane -p -t ` + m3Pane)},
}

// m3Commands returns the marvel and tmux commands a tape shows (each Type of a
// line entered while the recording is not hidden), or the "$ " lines of a
// transcript when transcript is true.
func m3Commands(text string, transcript bool) []string {
	var out []string
	hidden := false
	for _, line := range strings.Split(text, "\n") {
		if transcript {
			if cmd, ok := strings.CutPrefix(line, "$ "); ok && (strings.HasPrefix(cmd, "marvel ") || strings.HasPrefix(cmd, "tmux ")) {
				out = append(out, strings.TrimRight(cmd, " "))
			}
			continue
		}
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
			if cmd := rest[1:end]; strings.HasPrefix(cmd, "marvel ") || strings.HasPrefix(cmd, "tmux ") {
				out = append(out, cmd)
			}
		}
	}
	return out
}

// m3Blocks splits a transcript into its commands and what each printed.
type m3Block struct {
	cmd string
	out []string
}

func m3Blocks(transcript string) []m3Block {
	var blocks []m3Block
	for _, line := range strings.Split(transcript, "\n") {
		switch {
		case strings.HasPrefix(line, "$ "):
			blocks = append(blocks, m3Block{cmd: strings.TrimPrefix(line, "$ ")})
		case strings.HasPrefix(line, "# "), len(blocks) == 0:
		default:
			blocks[len(blocks)-1].out = append(blocks[len(blocks)-1].out, line)
		}
	}
	return blocks
}

// m3Code is a file's lines without its comments, whole-line and trailing, so a
// rule about what the tape does neither fires on a comment that names the thing
// it avoids nor is met by a comment that names the thing it wants. A trailing
// comment starts at a "#" that follows white space outside quotes.
func m3Code(text string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		out = append(out, m3StripTrailingComment(line))
	}
	return strings.Join(out, "\n")
}

func m3StripTrailingComment(line string) string {
	var quote rune
	for i, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' || r == '`':
			quote = r
		case r == '#' && i > 0 && (line[i-1] == ' ' || line[i-1] == '\t'):
			return strings.TrimRight(line[:i], " \t")
		}
	}
	return line
}

// m3Exec is m3Code without the lines that only print text: an echo or printf
// that names "env -i" is not an env -i.
func m3Exec(text string) string {
	var out []string
	for _, line := range strings.Split(m3Code(text), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "echo ") || strings.HasPrefix(t, "printf ") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// m3Typed reports whether a pane line shows the typed text: the line is the
// text, or the text with a line the simulator printed written after it on the same line
// (send-keys -l sends no Enter, so a tick can land behind it).
func m3Typed(line, typed string) bool {
	rest, ok := strings.CutPrefix(strings.TrimRight(line, " "), typed)
	return ok && (rest == "" || m3SimLine.MatchString(rest))
}

func m3HasTyped(lines []string, typed string) bool {
	for _, l := range lines {
		if m3Typed(l, typed) {
			return true
		}
	}
	return false
}

// m3OnlyAgentLines returns the lines of a capture that are neither blank, nor
// one of the typed lines, nor one the simulator printed itself. A reply from the
// agent would be one of these.
func m3OnlyAgentLines(lines []string, typed ...string) []string {
	var other []string
lines:
	for _, l := range lines {
		l = strings.TrimRight(l, " ")
		if l == "" || m3SimLine.MatchString(l) {
			continue
		}
		for _, text := range typed {
			if m3Typed(l, text) {
				continue lines
			}
		}
		other = append(other, l)
	}
	return other
}

func TestM3TapeWritesOnlyIgnoredMedia(t *testing.T) {
	outputs := 0
	for _, line := range strings.Split(readM3File(t, "m3.tape"), "\n") {
		target, ok := strings.CutPrefix(strings.TrimSpace(line), "Output ")
		if !ok {
			continue
		}
		outputs++
		target = strings.Trim(strings.TrimSpace(target), "\"'`")
		if ext := path.Ext(target); ext == ".txt" || ext == ".ascii" {
			t.Errorf("m3.tape declares the text output %q; the transcript is written by scripts/m3-transcript.sh", target)
		}
		if !strings.HasPrefix(target, "out/") {
			t.Errorf("m3.tape writes %q; its media goes under out/", target)
		}
	}
	if outputs == 0 {
		t.Error("m3.tape declares no Output, so a render records nothing")
	}
}

func TestM3TapeShowsTheBeatsInOrder(t *testing.T) {
	shown := m3Commands(readM3File(t, "m3.tape"), false)
	next := 0
	for _, cmd := range shown {
		if next < len(m3Beats) && m3Beats[next].tape.MatchString(cmd) {
			next++
		}
	}
	if next != len(m3Beats) {
		t.Errorf("m3.tape does not show the %q beat (%s) after the beats before it; shown commands: %q", m3Beats[next].name, m3Beats[next].tape, shown)
	}
}

func TestM3TranscriptShowsTheTapesCommandsInOrder(t *testing.T) {
	tape := m3Commands(readM3File(t, "m3.tape"), false)
	got := m3Commands(readM3File(t, "m3.txt"), true)
	if len(tape) != len(m3Beats) {
		t.Fatalf("m3.tape shows %d marvel and tmux commands, want the %d beats: %q", len(tape), len(m3Beats), tape)
	}
	if len(got) != len(m3Beats) {
		t.Fatalf("m3.txt runs %d marvel and tmux commands, want the %d beats: %q", len(got), len(m3Beats), got)
	}
	for i, beat := range m3Beats {
		if !beat.transcript.MatchString(got[i]) {
			t.Errorf("command %d (%s): m3.txt has %q, want a line matching %s", i+1, beat.name, got[i], beat.transcript)
		}
	}
}

func TestM3TranscriptIsPlainASCIIWithNoHostPath(t *testing.T) {
	transcript := readM3File(t, "m3.txt")
	// An empty file has no byte that could fail the scan below, so the scan
	// would pass it; the transcript must hold its commands first.
	if got := len(m3Commands(transcript, true)); got != len(m3Beats) {
		t.Fatalf("m3.txt holds %d marvel and tmux command lines, want the %d beats, so there is nothing to scan", got, len(m3Beats))
	}
	for i, line := range strings.Split(transcript, "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("m3.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, root := range []string{"/Users/", "/home/", "/private/tmp/", "/var/folders/", "/tmp/"} {
			if strings.Contains(line, root) {
				t.Errorf("m3.txt line %d holds a %s path from the recording host", i+1, root)
				break
			}
		}
	}
}

// The story is that a capture reads the pane and typed text shows up in it, so
// the transcript must hold both halves: the line absent before the inject and
// present after it, for marvel and for tmux.
func TestM3TranscriptShowsTheTypedLineAppearInThePane(t *testing.T) {
	blocks := m3Blocks(readM3File(t, "m3.txt"))
	if len(blocks) != len(m3Beats) {
		t.Fatalf("m3.txt has %d command blocks, want the %d beats", len(blocks), len(m3Beats))
	}
	if len(blocks[1].out) == 0 {
		t.Error("the listing of the session names printed nothing")
	}
	runRow := false
	for _, l := range blocks[1].out {
		if strings.HasPrefix(strings.TrimSpace(l), "run-") {
			runRow = true
		}
	}
	if !runRow {
		t.Errorf("the session listing has no run- row for the session just started: %q", blocks[1].out)
	}
	before, after := blocks[2].out, blocks[4].out
	if first := firstNonEmpty(before); !m3Started.MatchString(first) {
		t.Errorf("the first capture should open with the simulator's start line (%s), got %q", m3Started, first)
	}
	if m3HasTyped(before, m3Prompt) {
		t.Errorf("the capture before the inject already holds %q", m3Prompt)
	}
	if !m3HasTyped(after, m3Prompt) {
		t.Errorf("the capture after the inject does not hold the typed line %q:\n%s", m3Prompt, strings.Join(after, "\n"))
	}
	quoted := regexp.MustCompile(m3Quoted).FindString(blocks[6].cmd)
	if quoted == "" {
		t.Fatalf("the tmux send-keys command %q carries no quoted text", blocks[6].cmd)
	}
	typed := strings.Trim(quoted, `"`)
	if m3HasTyped(blocks[5].out, typed) {
		t.Errorf("the tmux capture before send-keys already holds %q", typed)
	}
	if !m3HasTyped(blocks[7].out, typed) {
		t.Errorf("the tmux capture after send-keys does not hold %q (alone on its line, or with a simulator line after it):\n%s", typed, strings.Join(blocks[7].out, "\n"))
	}
}

// The simulator never reads its input, so no capture may show anything but its
// own lines and the typed text: a line from anything else would be a reply.
func TestM3CapturesHoldOnlyTheSimulatorLinesAndTheTypedText(t *testing.T) {
	blocks := m3Blocks(readM3File(t, "m3.txt"))
	if len(blocks) != len(m3Beats) {
		t.Fatalf("m3.txt has %d command blocks, want the %d beats", len(blocks), len(m3Beats))
	}
	typed := strings.Trim(regexp.MustCompile(m3Quoted).FindString(blocks[6].cmd), `"`)
	if typed == "" {
		t.Fatalf("the tmux send-keys command %q carries no quoted text", blocks[6].cmd)
	}
	// Every capture reads the one pane. The marvel captures (blocks 2 and 4) are
	// read against the inject text, which the first lacks and the second holds.
	// The tmux captures (blocks 5 and 7) come after the inject, so they hold the
	// inject text too, and block 7 also holds the send-keys text.
	for i, texts := range map[int][]string{2: {m3Prompt}, 4: {m3Prompt}, 5: {m3Prompt, typed}, 7: {m3Prompt, typed}} {
		if len(blocks[i].out) == 0 {
			t.Errorf("the %q capture printed nothing", m3Beats[i].name)
		}
		for _, l := range m3OnlyAgentLines(blocks[i].out, texts...) {
			t.Errorf("the %q capture holds %q, which is neither a simulator line nor the typed text; the agent does not answer", m3Beats[i].name, l)
		}
	}
}

func firstNonEmpty(lines []string) string {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

// m3Claim matches wording that says the agent reacted to what was typed.
var m3Claim = regexp.MustCompile(`(?i)\b(answer\w*|repl(?:y|ies|ied|ying)|respon\w*|react\w*|says?|said|understand\w*|understood|talks? back|writes? back|acknowledg\w*|picks? up|agent (?:reads|hears|lists|processes|handles))\b`)

// m3Negated matches the end of the text before a claim word when the sentence
// denies it ("does not answer", "never replies"), the one form the ruled
// caveat needs. The negator must stand directly before the claim word: a word
// between them ("not only answers", "never stops replying", "never fails
// responding", "no sooner says") or a negator of its own ("can't not respond")
// leaves the claim standing.
var m3Negated = regexp.MustCompile(`(?i)\b(?:does not|doesn't|do not|don't|never|cannot|can't)\s+$`)

// m3Claims returns the claims a line makes that its wording does not deny.
func m3Claims(line string) []string {
	var out []string
	for _, loc := range m3Claim.FindAllStringIndex(line, -1) {
		if !m3Negated.MatchString(line[:loc[0]]) {
			out = append(out, line[loc[0]:loc[1]])
		}
	}
	return out
}

// A helper test, outside the RED count: it checks the wording checker above,
// reads no m3 file, and so passes at a Red Gate. The behavior tests are the
// ones that must all be red. It pins the checker that TestM3FilesClaimNoAnswer
// relies on, including the negation tricks a reviewer found.
func TestM3ClaimCheckRefusesAClaimAndAllowsTheDenial(t *testing.T) {
	for _, c := range []struct {
		line string
		bad  bool
	}{
		{"the agent says hello", true},
		{"the agent is answering", true},
		{"it replies with the stories", true},
		{"the agent writes back", true},
		{"a response appears", true},
		{"the agent reacted", true},
		{"the agent lists the stories", true},
		{"it acknowledges the line", true},
		{"The demo agent is the marvel simulator, which does not read input, so the agent does not answer it", false},
		{"the agent never replies", false},
		{"the agent does not respond", false},
		{"the agent does not fail to answer", true},
		{"the agent does not only answer", true},
		{"it not only answers", true},
		{"the agent never stops replying", true},
		{"the agent never fails responding", true},
		{"the agent can't not respond", true},
		{"the agent no sooner says hello", true},
		{"the agent is not answering", true},
		{"[agent run-1] tick", false},
		{"marvel capture reads the pane", false},
	} {
		if got := len(m3Claims(c.line)) > 0; got != c.bad {
			t.Errorf("m3Claims(%q) reports a claim = %v, want %v", c.line, got, c.bad)
		}
	}
}

func readM3Script(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "m3-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/m3-transcript.sh cannot be read, and M3 needs it committed: %v", err)
	}
	return string(data)
}

// The simulator never reads its input, so nothing in the tape, the script or
// the transcript may say the agent reacted. The three files are read whole,
// comments and printed lines included, and each must hold its story first so an
// empty file cannot pass.
func TestM3FilesClaimNoAnswer(t *testing.T) {
	tape, script, transcript := readM3File(t, "m3.tape"), readM3Script(t), readM3File(t, "m3.txt")
	if got := len(m3Commands(tape, false)); got != len(m3Beats) {
		t.Fatalf("m3.tape shows %d marvel and tmux commands, want the %d beats, so there is nothing to scan", got, len(m3Beats))
	}
	if got := len(m3Commands(transcript, true)); got != len(m3Beats) {
		t.Fatalf("m3.txt holds %d marvel and tmux command lines, want the %d beats, so there is nothing to scan", got, len(m3Beats))
	}
	if !strings.Contains(m3Exec(script), "m3.txt") {
		t.Fatal("scripts/m3-transcript.sh does not write m3.txt, so there is nothing to scan")
	}
	for name, text := range map[string]string{"m3.tape": tape, "m3-transcript.sh": script, "m3.txt": transcript} {
		for i, line := range strings.Split(text, "\n") {
			if c := m3Claims(line); len(c) > 0 {
				t.Errorf("%s line %d claims the agent reacted (%q): %q", name, i+1, c, line)
			}
		}
	}
}

// The ruled title and caveat sit in the header of docs/media/m3.tape, which
// the page copies. Director's ruling: the title is exactly m3Title, and one line
// says the demo agent is the marvel simulator, which does not read input, so the
// typed line shows in the pane and the agent does not answer it.
func TestM3TapeHeaderCarriesTheRuledTitleAndTheSimulatorCaveat(t *testing.T) {
	var header []string
	for _, line := range strings.Split(readM3File(t, "m3.tape"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Output ") {
			break
		}
		if text, ok := strings.CutPrefix(strings.TrimSpace(line), "#"); ok {
			header = append(header, strings.TrimSpace(text))
		}
	}
	title := false
	for _, l := range header {
		if l == m3Title {
			title = true
		}
	}
	if !title {
		t.Errorf("the header of m3.tape (the comment lines before its first Output) has no line that is exactly the ruled title %q:\n%s", m3Title, strings.Join(header, "\n"))
	}
	caveat := regexp.MustCompile(`(?i)marvel simulator\b.*\bdoes not read (?:its )?input\b`)
	found := false
	for _, l := range header {
		if caveat.MatchString(l) {
			found = true
		}
	}
	if !found {
		t.Errorf("no one header line of m3.tape says the demo agent is the marvel simulator, which does not read input:\n%s", strings.Join(header, "\n"))
	}
}

// ThreeDoors is a scratch directory the recording makes, never the checkout
// under ~/work and never a clone fetched from inside the tape.
func TestM3ThreeDoorsIsAScratchFixture(t *testing.T) {
	tape := readM3File(t, "m3.tape")
	for name, text := range map[string]string{"m3.tape": tape, "m3-transcript.sh": readM3Script(t)} {
		code := m3Code(text)
		for _, banned := range []string{"git clone", "git fetch", "curl ", "wget ", "http://", "https://", "/work/", "~/work", "$HOME/work", "gh repo"} {
			if strings.Contains(code, banned) {
				t.Errorf("%s holds %q, and ThreeDoors must be a fixture made in scratch, not fetched or the real checkout", name, banned)
			}
		}
		exec := m3Exec(text)
		if !regexp.MustCompile(`mkdir[^\n]*ThreeDoors`).MatchString(exec) {
			t.Errorf("%s does not make a ThreeDoors fixture directory", name)
		}
		if !regexp.MustCompile(`cd [^\n]*ThreeDoors`).MatchString(exec) {
			t.Errorf("%s does not work from the ThreeDoors fixture directory", name)
		}
	}
}

// m3Hidden returns the commands a tape types while the recording is hidden.
func m3Hidden(tape string) []string {
	var out []string
	hidden := false
	for _, line := range strings.Split(tape, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "Hide":
			hidden = true
		case line == "Show":
			hidden = false
		case hidden && strings.HasPrefix(line, "Type "):
			rest := strings.TrimSpace(strings.TrimPrefix(line, "Type "))
			if rest == "" || !strings.ContainsRune("\"'`", rune(rest[0])) {
				continue
			}
			if end := strings.LastIndexByte(rest, rest[0]); end > 0 && strings.Contains(rest[end+1:], "Enter") {
				out = append(out, rest[1:end])
			}
		}
	}
	return out
}

// The tape and the script reach no other daemon and no other tmux server, as
// the E1 pair do. Each safeguard is matched in its working form on a line that
// runs, never on a comment or a printed line.
func TestM3RecordingStaysInScratch(t *testing.T) {
	info, err := os.Stat(filepath.Join("..", "..", "scripts", "m3-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/m3-transcript.sh cannot be read, and M3 needs it committed: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Error("scripts/m3-transcript.sh is not executable, and the drift job runs it by name")
	}
	exec := m3Exec(readM3Script(t))
	for name, re := range map[string]string{
		"set -euo pipefail": `(?m)^set -euo pipefail$`,
		"the MARVEL_ guard": `(?m)^\s*if env \| grep '\^MARVEL_' >/dev/null; then\s*$`,
	} {
		if !regexp.MustCompile(re).MatchString(exec) {
			t.Errorf("scripts/m3-transcript.sh has no line that runs %s (%s), which keeps the run away from a live daemon", name, re)
		}
	}
	tape := readM3File(t, "m3.tape")
	hidden := strings.Join(m3Hidden(tape), "\n")
	for name, re := range map[string]string{
		"the MARVEL_ guard":       `(?m)^if env \| grep -q '\^MARVEL_'; then .*\bexit 1; fi$`,
		"a scratch HOME":          `(?m)^export .*\bHOME="\$\(mktemp -d [^)]+\)"`,
		"a scratch TMUX_TMPDIR":   `(?m)^export .*\bTMUX_TMPDIR="\$\(mktemp -d [^)]+\)"`,
		"the scratch server name": `(?m)^.*\bmarvel config tmux-server\b`,
		"the teardown":            `(?m)^marvel stop --teardown$`,
	} {
		if !regexp.MustCompile(re).MatchString(hidden) {
			t.Errorf("m3.tape types no hidden line for %s (%s), which keeps the recording away from a live daemon:\n%s", name, re, hidden)
		}
	}
	// The tmux commands name the scratch server marvel config reports, never the
	// default socket of whoever records.
	shown := m3Commands(tape, false)
	if len(shown) == 0 {
		t.Fatal("m3.tape shows no marvel or tmux command")
	}
	for _, cmd := range shown {
		if strings.HasPrefix(cmd, "tmux ") && !strings.HasPrefix(cmd, `tmux -L $srv `) {
			t.Errorf("m3.tape shows %q, and every tmux command must name the scratch server with -L $srv", cmd)
		}
	}
}

// A source guard, outside the RED count: it reads the script for four
// safeguards a run needs and cannot show that they work, since a heredoc body
// that starts a line with one of them would pass. It fails now only because the
// script is absent. TestM3ScriptRefusesAHostWithAMarvelVariable holds the
// MARVEL_ guard by running it, and the drift job runs the script for the rest.
// A comment, a printed line or a line that starts with ":" never counts.
func TestM3ScriptSourceGuards(t *testing.T) {
	exec := m3Exec(readM3Script(t))
	for name, re := range map[string]string{
		"env -i":                      `(?m)^\s*(?:exec\s+|\w+=\()?env -i(?:\s|$)`,
		"an explicit --socket":        `(?m)^\s*[^:\s#][^\n]*\s--socket[ =]\S`,
		"a scratch TMUX_TMPDIR":       `(?m)^\s*(?:export\s+)?(?:\w+=\()?"?TMUX_TMPDIR=\S`,
		"a teardown of what it began": `(?m)^\s*[^:\s#][^\n]*\bstop --teardown\b`,
	} {
		if !regexp.MustCompile(re).MatchString(exec) {
			t.Errorf("scripts/m3-transcript.sh has no line that runs %s (%s), which keeps the run away from a live daemon", name, re)
		}
	}
}

// The guard is run, not only read: a copy of the script in a layout with no
// build, started with one MARVEL_ variable set, stops at the guard and names the
// variable family; the same copy without it stops at something else. The copy
// has no bin/, so a script that got past its guard would die before it started
// anything.
func TestM3ScriptRefusesAHostWithAMarvelVariable(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	root := shorttmp.Dir(t)
	for _, d := range []string{"scripts", "h"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(root, "scripts", "m3-transcript.sh")
	if err := os.WriteFile(script, []byte(readM3Script(t)), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) (string, int) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bash, script)
		cmd.Env = append([]string{"HOME=" + filepath.Join(root, "h"), "TMPDIR=" + root, "PATH=/usr/bin:/bin"}, extra...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	out, code := run("MARVEL_X=1")
	if code == 0 || !strings.Contains(out, "MARVEL_") {
		t.Errorf("with MARVEL_X=1 the script exited %d and printed %q, want a nonzero exit and a refusal that names MARVEL_", code, out)
	}
	out, code = run()
	if code == 0 || strings.Contains(out, "MARVEL_") {
		t.Errorf("with no MARVEL_ variable the script exited %d and printed %q, want a nonzero exit (no build here) that does not name MARVEL_", code, out)
	}
}

func readM3File(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "media", name))
	if err != nil {
		t.Fatalf("docs/media/%s cannot be read, and M3 needs it committed: %v", name, err)
	}
	return string(data)
}
