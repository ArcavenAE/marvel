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

// The daemon's start is typed behind Hide, so no frame shows it, and it runs
// under a scratch HOME and a scratch tmux directory with no MARVEL_ variable.
func TestHeroTapeStartsItsDaemonHiddenUnderAScratchHome(t *testing.T) {
	tape := readE1File(t, "hero.tape")
	hidden := false
	var setup []string
	for _, line := range strings.Split(tape, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "Hide":
			hidden = true
		case line == "Show":
			hidden = false
		case hidden && strings.HasPrefix(line, "Type"):
			setup = append(setup, line)
		}
	}
	joined := strings.Join(setup, "\n")
	for _, want := range []string{"marvel daemon", "mktemp", "HOME=", "TMUX_TMPDIR=", "MARVEL"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the hidden setup of hero.tape never mentions %q; it must refuse a MARVEL_ variable, start the daemon, and use a fresh HOME and TMUX_TMPDIR", want)
		}
	}
	for _, line := range strings.Split(tape, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Type") && strings.Contains(line, "marvel daemon") && !slices.Contains(setup, strings.TrimSpace(line)) {
			t.Errorf("hero.tape types the daemon start in view: %s", strings.TrimSpace(line))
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
