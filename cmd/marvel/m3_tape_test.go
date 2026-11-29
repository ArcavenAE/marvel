package main

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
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
	m3Prompt  = "list the open stories in ThreeDoors"
	m3Key     = `default/run-[0-9]+`
	m3Tmux    = `tmux -L marvel-[0-9a-f]+`
	m3Pane    = `%[0-9]+`
	m3Quoted  = `"[^"]+"`
	m3Started = "[agent simulator] starting"
)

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

// m3Code is a file's lines without its comments, so a rule about what the tape
// does does not fire on a comment that names the thing it avoids.
func m3Code(text string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func m3HasLine(lines []string, want string) bool {
	for _, l := range lines {
		if strings.TrimRight(l, " ") == want {
			return true
		}
	}
	return false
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
	for i, line := range strings.Split(readM3File(t, "m3.txt"), "\n") {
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
	if !m3HasLine(blocks[1].out, "") && len(blocks[1].out) == 0 {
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
	if !strings.HasPrefix(firstNonEmpty(before), m3Started) {
		t.Errorf("the first capture should open with the simulator's start line %q, got %q", m3Started, firstNonEmpty(before))
	}
	if m3HasLine(before, m3Prompt) {
		t.Errorf("the capture before the inject already holds %q", m3Prompt)
	}
	if !m3HasLine(after, m3Prompt) {
		t.Errorf("the capture after the inject does not hold the typed line %q:\n%s", m3Prompt, strings.Join(after, "\n"))
	}
	quoted := regexp.MustCompile(m3Quoted).FindString(blocks[6].cmd)
	if quoted == "" {
		t.Fatalf("the tmux send-keys command %q carries no quoted text", blocks[6].cmd)
	}
	typed := strings.Trim(quoted, `"`)
	if m3HasLine(blocks[5].out, typed) {
		t.Errorf("the tmux capture before send-keys already holds %q", typed)
	}
	if !m3HasLine(blocks[7].out, typed) {
		t.Errorf("the tmux capture after send-keys does not hold %q:\n%s", typed, strings.Join(blocks[7].out, "\n"))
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

// The simulator never reads its input, so nothing in the tape may say the agent
// answered, and the typed text is not a question the story expects a reply to.
func TestM3TapeAndScriptClaimNoAnswer(t *testing.T) {
	claims := regexp.MustCompile(`(?i)\b(answer|answers|answered|reply|replies|replied|respond|responds|responded|reacts?|understands?)\b`)
	for _, name := range []string{"m3.tape", "m3-transcript.sh"} {
		var text string
		if name == "m3.tape" {
			text = readM3File(t, name)
		} else {
			data, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
			if err != nil {
				t.Fatalf("scripts/%s cannot be read, and M3 needs it committed: %v", name, err)
			}
			text = string(data)
		}
		for i, line := range strings.Split(text, "\n") {
			if claims.MatchString(line) {
				t.Errorf("%s line %d claims the agent answered: %q", name, i+1, line)
			}
		}
	}
}

// ThreeDoors is a scratch directory the recording makes, never the checkout
// under ~/work and never a clone fetched from inside the tape.
func TestM3ThreeDoorsIsAScratchFixture(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "m3-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/m3-transcript.sh cannot be read, and M3 needs it committed: %v", err)
	}
	tape := readM3File(t, "m3.tape")
	for name, text := range map[string]string{"m3.tape": tape, "m3-transcript.sh": string(script)} {
		code := m3Code(text)
		for _, banned := range []string{"git clone", "git fetch", "curl ", "wget ", "http://", "https://", "/work/", "~/work", "$HOME/work", "gh repo"} {
			if strings.Contains(code, banned) {
				t.Errorf("%s holds %q, and ThreeDoors must be a fixture made in scratch, not fetched or the real checkout", name, banned)
			}
		}
		if !regexp.MustCompile(`mkdir[^\n]*ThreeDoors`).MatchString(code) {
			t.Errorf("%s does not make a ThreeDoors fixture directory", name)
		}
		if !regexp.MustCompile(`cd [^\n]*ThreeDoors`).MatchString(code) {
			t.Errorf("%s does not work from the ThreeDoors fixture directory", name)
		}
	}
}

// The tape and the script reach no other daemon and no other tmux server, as
// the E1 pair do.
func TestM3RecordingStaysInScratch(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "m3-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/m3-transcript.sh cannot be read, and M3 needs it committed: %v", err)
	}
	info, err := os.Stat(filepath.Join("..", "..", "scripts", "m3-transcript.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Error("scripts/m3-transcript.sh is not executable, and the drift job runs it by name")
	}
	s := string(script)
	for _, want := range []string{"env -i", "grep -q '^MARVEL_'", "--socket", "stop --teardown", "TMUX_TMPDIR", "set -euo pipefail"} {
		if !strings.Contains(s, want) {
			t.Errorf("scripts/m3-transcript.sh does not hold %q, which keeps the run away from a live daemon", want)
		}
	}
	tape := readM3File(t, "m3.tape")
	for _, want := range []string{`grep -q '^MARVEL_'`, `HOME="$(mktemp`, `TMUX_TMPDIR="$(mktemp`, "marvel stop --teardown"} {
		if !strings.Contains(tape, want) {
			t.Errorf("m3.tape does not hold %q, which keeps the recording away from a live daemon", want)
		}
	}
	// The tmux commands name the scratch server marvel config reports, never the
	// default socket of whoever records.
	for _, cmd := range m3Commands(tape, false) {
		if strings.HasPrefix(cmd, "tmux ") && !strings.HasPrefix(cmd, `tmux -L $srv `) {
			t.Errorf("m3.tape shows %q, and every tmux command must name the scratch server with -L $srv", cmd)
		}
	}
	if !strings.Contains(tape, "marvel config tmux-server") {
		t.Error("m3.tape never reads the scratch tmux server name with marvel config tmux-server")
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
