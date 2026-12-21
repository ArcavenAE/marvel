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

// The hero tape (docs/media/hero.tape) is the README's recording: a team of
// simulator sessions in a watch view, one session killed and replaced, then the
// team shifted to a new generation. It renders and publishes like the other
// tapes, so these tests hold what they hold: media under out/, the commands
// shown in order, a committed transcript written by scripts/hero-transcript.sh
// that runs the same commands, and a place in the Tapes workflow's lists. The
// readers are e1_tape_test.go's.

const (
	heroKilled = "demo/crew-worker-g1-1"
	heroTeam   = "demo/crew"
)

// heroBeats are the marvel commands the viewer sees typed, in order. The
// daemon, the watch view's own command and the clears are typed hidden.
var heroBeats = []string{
	"marvel work examples/tour.toml",
	"marvel kill " + heroKilled,
	"marvel shift " + heroTeam,
}

// heroSnapshot is the command the transcript uses to show the watch view at a
// moment: the same listing and columns as the tape's watch pane.
const heroSnapshot = "marvel get sessions --columns role,generation,name,state,health,context,age"

func TestHeroTapeWritesOnlyIgnoredMedia(t *testing.T) {
	outputs := 0
	var mp4, gif bool
	for _, line := range strings.Split(readE1File(t, "hero.tape"), "\n") {
		target, ok := strings.CutPrefix(strings.TrimSpace(line), "Output ")
		if !ok {
			continue
		}
		outputs++
		target = strings.Trim(strings.TrimSpace(target), "\"'`")
		if ext := path.Ext(target); ext == ".txt" || ext == ".ascii" {
			t.Errorf("hero.tape declares the text output %q; the transcript is written by scripts/hero-transcript.sh", target)
		}
		if !strings.HasPrefix(target, "out/") {
			t.Errorf("hero.tape writes %q; its media goes under out/", target)
		}
		mp4 = mp4 || target == "out/hero.mp4"
		gif = gif || target == "out/hero.gif"
	}
	if outputs == 0 {
		t.Error("hero.tape declares no Output, so a render records nothing")
	}
	if !mp4 || !gif {
		t.Errorf("hero.tape must write out/hero.mp4 (the workflow cuts its first frames from it) and out/hero.gif; mp4=%v gif=%v", mp4, gif)
	}
}

func TestHeroTapeShowsTheBeatsInOrder(t *testing.T) {
	shown := e1TapeCommands(readE1File(t, "hero.tape"))
	if !slices.Equal(shown, heroBeats) {
		t.Errorf("hero.tape shows %q, want %q", shown, heroBeats)
	}
}

// heroTypes splits the tape's Type lines into those typed behind Hide
// and those typed in view, each with its index among the tape's command lines,
// and returns the index of the first Show.
func heroTypes(tape string) (hidden, shown []heroType, firstShow int) {
	firstShow = -1
	hide := false
	i := 0
	for _, raw := range strings.Split(tape, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch {
		case line == "Hide":
			hide = true
		case line == "Show":
			hide = false
			if firstShow < 0 {
				firstShow = i
			}
		case strings.HasPrefix(line, "Type"):
			if hide {
				hidden = append(hidden, heroType{i, line})
			} else {
				shown = append(shown, heroType{i, line})
			}
		}
		i++
	}
	return hidden, shown, firstShow
}

type heroType struct {
	at   int
	line string
}

// The daemon's start is typed behind Hide, so no frame shows it. It refuses a
// MARVEL_ variable that is set, and runs under a HOME and a TMUX_TMPDIR that
// are each a fresh mktemp directory, as e2.tape does.
func TestHeroTapeStartsItsDaemonHiddenUnderAScratchHome(t *testing.T) {
	tape := readE1File(t, "hero.tape")
	hidden, shown, _ := heroTypes(tape)
	var setup []string
	for _, h := range hidden {
		setup = append(setup, h.line)
	}
	joined := strings.Join(setup, "\n")
	if !strings.Contains(joined, "marvel daemon") {
		t.Errorf("the hidden setup of hero.tape never starts the daemon")
	}
	for _, c := range []struct{ name, re string }{
		{"refuses a set MARVEL_ variable (grep for ^MARVEL_ and exit)", `grep[^\n]*\^MARVEL[^\n]*exit 1`},
		{"sets HOME to a fresh mktemp directory", `HOME="?\$\(mktemp -d [^)]*\)"?`},
		{"sets TMUX_TMPDIR to a fresh mktemp directory", `TMUX_TMPDIR="?\$\(mktemp -d [^)]*\)"?`},
	} {
		if !regexp.MustCompile(c.re).MatchString(joined) {
			t.Errorf("the hidden setup of hero.tape does not hold the line that %s", c.name)
		}
	}
	if regexp.MustCompile(`HOME="?\$HOME`).MatchString(joined) {
		t.Errorf("the hidden setup of hero.tape sets HOME to the caller's HOME")
	}
	for _, s := range shown {
		if strings.Contains(s.line, "marvel daemon") {
			t.Errorf("hero.tape types the daemon start in view: %s", s.line)
		}
	}
}

// The watch view is the tape's centre: a split pane that runs
// "marvel get sessions -w" with these columns, opened in view after the first
// Show. Opened before it, an attached split could never match the settle wait
// and its border would be ink in the first frames, which the workflow's
// first-frames check refuses. No exemption from that rule is given.
const heroWatchColumns = "--columns role,generation,name,state,health,context,age"

func TestHeroTapeOpensItsWatchViewAfterTheFirstShow(t *testing.T) {
	hidden, shown, firstShow := heroTypes(readE1File(t, "hero.tape"))
	if firstShow < 0 {
		t.Fatal("hero.tape has no Show")
	}
	found := false
	for _, s := range shown {
		if strings.Contains(s.line, "marvel get sessions -w") && strings.Contains(s.line, heroWatchColumns) {
			found = true
			if s.at < firstShow {
				t.Errorf("the watch view is typed before the first Show: %s", s.line)
			}
		}
	}
	if !found {
		t.Errorf("hero.tape types no watch view in view: a Type line holding \"marvel get sessions -w\" and %q", heroWatchColumns)
	}
	for _, h := range hidden {
		if h.at > firstShow {
			continue
		}
		for _, bad := range []string{"attach", "split-window", "new-session", "marvel get sessions -w"} {
			if strings.Contains(h.line, bad) {
				t.Errorf("hero.tape types %q behind Hide before its first Show, which leaves a screen the settle wait never matches: %s", bad, h.line)
			}
		}
	}
}

func TestHeroTranscriptShowsTheTapesCommandsInOrder(t *testing.T) {
	var got []string
	for _, c := range e1TranscriptCommands(readE1File(t, "hero.txt")) {
		if c != heroSnapshot {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, heroBeats) {
		t.Errorf("hero.txt runs %q besides its listings, want %q", got, heroBeats)
	}
}

func TestHeroTranscriptIsPlainASCIIWithNoHostPath(t *testing.T) {
	for i, line := range strings.Split(readE1File(t, "hero.txt"), "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("hero.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, root := range []string{"/Users/", "/home/", "/private/tmp/", "/var/folders/", "/tmp/"} {
			if strings.Contains(line, root) {
				t.Errorf("hero.txt line %d holds a %s path from the recording host", i+1, root)
				break
			}
		}
	}
}

// heroListings returns, for each listing in the transcript, the generation and
// name of every running session, as "<gen> <name>".
func heroListings(transcript string) [][]string {
	var out [][]string
	var cur []string
	in := false
	flush := func() {
		if in {
			out = append(out, cur)
		}
		in, cur = false, nil
	}
	for _, line := range strings.Split(transcript, "\n") {
		switch {
		case line == "$ "+heroSnapshot:
			flush()
			in = true
		case strings.HasPrefix(line, "$ ") || strings.HasPrefix(line, "# "):
			flush()
		case in:
			f := strings.Fields(line)
			for i, w := range f {
				if i > 0 && strings.HasPrefix(w, "crew-") && slices.Contains(f[i:], "running") {
					cur = append(cur, f[i-1]+" "+w)
				}
			}
		}
	}
	flush()
	return out
}

// The story: four sessions, one killed and replaced, then every session
// replaced by a generation-2 one.
func TestHeroTranscriptShowsTheKillAndTheShift(t *testing.T) {
	lists := heroListings(readE1File(t, "hero.txt"))
	if len(lists) != 3 {
		t.Fatalf("hero.txt holds %d session listings, want 3 (up, after the kill, after the shift)", len(lists))
	}
	up, killed, shifted := lists[0], lists[1], lists[2]
	if len(up) != 4 {
		t.Errorf("the first listing has %d running sessions, want 4 (three workers and a supervisor): %q", len(up), up)
	}
	name := strings.TrimPrefix(heroKilled, "demo/")
	if !slices.Contains(up, "1 "+name) {
		t.Errorf("the first listing does not hold %s: %q", name, up)
	}
	if slices.Contains(killed, "1 "+name) {
		t.Errorf("the second listing still holds the killed %s: %q", name, killed)
	}
	if len(killed) != 4 {
		t.Errorf("the second listing has %d running sessions, want 4 (the killed one replaced): %q", len(killed), killed)
	}
	if len(shifted) != 4 {
		t.Errorf("the third listing has %d running sessions, want 4: %q", len(shifted), shifted)
	}
	for _, s := range shifted {
		if !strings.HasPrefix(s, "2 ") {
			t.Errorf("the third listing holds %q, want every session at generation 2 after the shift", s)
		}
	}
}

func TestHeroTranscriptScriptExistsAndRuns(t *testing.T) {
	info, err := os.Stat(filepath.Join("..", "..", "scripts", "hero-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/hero-transcript.sh is missing, and the workflow's drift job runs it: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("scripts/hero-transcript.sh is not executable (mode %v)", info.Mode())
	}
}

// The Tapes workflow renders the tape and reports its drift on ubuntu, and
// leaves the macOS lists to the tape that needs them.
func TestTapesWorkflowListsHeroOnUbuntuOnly(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tapes.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var lists [][]string
	re := regexp.MustCompile(`(?m)^\s+tape: \[([^\]]*)\]\s*$`)
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		var names []string
		for _, n := range strings.Split(m[1], ",") {
			names = append(names, strings.TrimSpace(n))
		}
		lists = append(lists, names)
	}
	if len(lists) != 4 {
		t.Fatalf("tapes.yml holds %d tape matrix lists, want 4 (render, drift, render-macos, drift-macos): %q", len(lists), lists)
	}
	for i, which := range []string{"render", "drift"} {
		if !slices.Contains(lists[i], "hero") {
			t.Errorf("the %s matrix of tapes.yml is %q, and it must list hero", which, lists[i])
		}
	}
	for i, which := range []string{"render-macos", "drift-macos"} {
		if !slices.Equal(lists[i+2], []string{"c3"}) {
			t.Errorf("the %s matrix of tapes.yml is %q, and it must stay [c3]", which, lists[i+2])
		}
	}
}

// The drift step must be able to see a transcript script that writes nothing.
// A committed hero.txt is copied aside and the script rewrites it, so a script
// that does nothing leaves the committed copy in place and the report reads
// "matches". The step must empty the docs copy before the script runs, and it
// must run the tape's own transcript tests on the fresh file and report the
// result. Whether that result fails the step is the marvel owner's to decide
// and is not pinned.
func TestTapesDriftStepEmptiesTheTranscriptAndChecksTheFreshOne(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tapes.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, "\n  drift:\n")
	end := strings.Index(text, "\n  render-macos:\n")
	if start < 0 || end < start {
		t.Fatalf("tapes.yml has no drift job before render-macos (drift at %d, render-macos at %d)", start, end)
	}
	job := text[start:end]
	at := func(re string) int {
		loc := regexp.MustCompile(re).FindStringIndex(job)
		if loc == nil {
			return -1
		}
		return loc[0]
	}
	cp := at(`(?m)^\s*cp "docs/media/\$\{TAPE\}\.txt" "\$\{RUNNER_TEMP\}/\$\{TAPE\}\.txt"`)
	empty := at(`(?m)^\s*(:\s*>|truncate -s 0|>)\s*"?docs/media/\$\{TAPE\}\.txt"?\s*$`)
	script := at(`(?m)^\s*"scripts/\$\{TAPE\}-transcript\.sh"`)
	test := at(`(?m)^\s*go test \./cmd/marvel -run [^\n]*Transcript[^\n]*-count=1`)
	if cp < 0 || script < 0 {
		t.Fatalf("the drift job no longer copies the committed transcript aside (%d) and runs the script (%d); this test reads those two lines", cp, script)
	}
	if empty < 0 || empty < cp || empty > script {
		t.Errorf("the drift step must empty docs/media/${TAPE}.txt after the copy-aside and before the script, so a script that writes nothing shows as drift; empty line at %d, copy at %d, script at %d", empty, cp, script)
	}
	if test < 0 || test < script {
		t.Errorf("the drift step must run the tape's transcript tests (go test ./cmd/marvel -run ...Transcript... -count=1) after the script, on the fresh file; test line at %d, script at %d", test, script)
	}
	if line := regexp.MustCompile(`(?m)^\s*go test \./cmd/marvel -run [^\n]*Transcript[^\n]*$`).FindString(job); line != "" && !strings.Contains(line, "GITHUB_STEP_SUMMARY") && !strings.Contains(line, "tee") {
		t.Errorf("the transcript tests of the drift step must be reported in the run summary: %s", strings.TrimSpace(line))
	}
}

// The drift step is a structural check: the committed transcript must be what
// the tape's script produces, and must pass the tape's own transcript tests
// (aae-orc rule diagnostic-not-gate.md: schema checks, linters, compilers and
// test suites may gate). So a mismatch fails the job: the go test line runs
// under the step's `set -euo pipefail`, and nothing turns its status into a
// pass. The byte-for-byte diff against the committed copy stays a report.
func TestTapesDriftStepFailsTheJobOnATranscriptMismatch(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tapes.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, "\n  drift:\n")
	end := strings.Index(text, "\n  render-macos:\n")
	if start < 0 || end < start {
		t.Fatalf("tapes.yml has no drift job before render-macos (drift at %d, render-macos at %d)", start, end)
	}
	job := text[start:end]
	line := regexp.MustCompile(`(?m)^\s*go test \./cmd/marvel -run [^\n]*Transcript[^\n]*$`).FindString(job)
	if line == "" {
		t.Fatal("the drift job runs no go test of the tape's transcript tests, so a faked transcript passes the job")
	}
	for _, bad := range []string{"|| true", "|| :", "||true"} {
		if strings.Contains(line, bad) {
			t.Errorf("the transcript tests of the drift step cannot fail the job: %s", strings.TrimSpace(line))
		}
	}
	if strings.Contains(job, "continue-on-error") {
		t.Error("the drift job sets continue-on-error, so a failed transcript test does not fail the job")
	}
	if !strings.Contains(job, "set -euo pipefail") {
		t.Error("the drift step does not run under set -euo pipefail, so a failed go test line does not stop it")
	}
	// The tests read the committed docs/media/<tape>.txt, which the script has
	// just rewritten, and they must run in the same step as the script.
	script := strings.Index(job, `"scripts/${TAPE}-transcript.sh"`)
	run := strings.Index(job, strings.TrimSpace(line))
	if script < 0 || run < script {
		t.Errorf("the transcript tests must run after the script in the same step; script at %d, tests at %d", script, run)
	}
}
