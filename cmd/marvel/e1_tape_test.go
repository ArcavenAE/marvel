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

// The E1 tape (docs/media/e1.tape) and its committed transcript
// (docs/media/e1.txt, written by scripts/e1-transcript.sh) show the same
// marvel commands. These tests hold the two together: a missing transcript, or
// a command added to one and not the other, fails here.

// e1Beats are the commands the E1 story is made of, in order. The last takes a
// desk number the daemon chooses, so only its prefix is fixed.
var e1Beats = []string{
	"marvel get sessions",
	"marvel get sessions -w",
	"marvel run marvel-simulator",
	"marvel get sessions --columns name,desk",
	e1AttachPrefix,
}

const e1AttachPrefix = "marvel attach --print "

var e1Attach = regexp.MustCompile(`^marvel attach --print [0-9]+$`)

func readE1File(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "media", name))
	if err != nil {
		t.Fatalf("docs/media/%s cannot be read, and E1 needs it committed: %v", name, err)
	}
	return string(data)
}

// e1TapeCommands returns the marvel commands the tape shows: each Type of a
// line starting "marvel " that is entered while the recording is not hidden.
func e1TapeCommands(tape string) []string {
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
			if cmd := rest[1:end]; strings.HasPrefix(cmd, "marvel ") {
				out = append(out, cmd)
			}
		}
	}
	return out
}

// e1TranscriptCommands returns the marvel commands of the transcript: the
// lines written as "$ marvel ...".
func e1TranscriptCommands(transcript string) []string {
	var out []string
	for _, line := range strings.Split(transcript, "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok && strings.HasPrefix(cmd, "marvel ") {
			out = append(out, strings.TrimRight(cmd, " "))
		}
	}
	return out
}

// The transcript comes from the script, so the tape declares no text output
// that nothing would commit, and its media goes under out/, which git ignores.
func TestE1TapeWritesOnlyIgnoredMedia(t *testing.T) {
	outputs := 0
	for _, line := range strings.Split(readE1File(t, "e1.tape"), "\n") {
		target, ok := strings.CutPrefix(strings.TrimSpace(line), "Output ")
		if !ok {
			continue
		}
		outputs++
		target = strings.Trim(strings.TrimSpace(target), "\"'`")
		if ext := path.Ext(target); ext == ".txt" || ext == ".ascii" {
			t.Errorf("e1.tape declares the text output %q; the transcript is written by scripts/e1-transcript.sh", target)
		}
		if !strings.HasPrefix(target, "out/") {
			t.Errorf("e1.tape writes %q; its media goes under out/", target)
		}
	}
	if outputs == 0 {
		t.Error("e1.tape declares no Output, so a render records nothing")
	}
	ignore, err := os.ReadFile(filepath.Join("..", "..", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(string(ignore), "\n"), "/out/") {
		t.Error(".gitignore does not list /out/, so rendered media could be committed")
	}
}

// The four beats are five commands: the attach beat lists the desks before it
// prints the command for one.
func TestE1TapeShowsTheFourBeatsInOrder(t *testing.T) {
	shown := e1TapeCommands(readE1File(t, "e1.tape"))
	next := 0
	for _, cmd := range shown {
		if next == len(e1Beats) {
			break
		}
		want := e1Beats[next]
		if cmd == want || (want == e1AttachPrefix && strings.HasPrefix(cmd, want)) {
			next++
		}
	}
	if next != len(e1Beats) {
		t.Errorf("e1.tape does not show %q after the beats before it; shown commands: %q", e1Beats[next], shown)
	}
}

// The committed transcript is plain text a page can read, with no path from
// the machine that recorded it.
func TestE1TranscriptIsPlainASCIIWithNoHomePath(t *testing.T) {
	for i, line := range strings.Split(readE1File(t, "e1.txt"), "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("e1.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, home := range []string{"/Users/", "/home/"} {
			if strings.Contains(line, home) {
				t.Errorf("e1.txt line %d holds a %s path from the recording host", i+1, home)
			}
		}
	}
}

func TestE1TranscriptShowsTheTapesCommandsInOrder(t *testing.T) {
	want := e1TapeCommands(readE1File(t, "e1.tape"))
	got := e1TranscriptCommands(readE1File(t, "e1.txt"))
	if len(want) == 0 {
		t.Fatal("e1.tape shows no marvel command, so the transcript has nothing to match")
	}
	if len(got) != len(want) {
		t.Fatalf("e1.txt runs %d marvel commands and e1.tape shows %d:\n e1.txt:  %q\n e1.tape: %q", len(got), len(want), got, want)
	}
	for i, w := range want {
		// The tape works out the desk number in the shell; the transcript
		// records the number the daemon gave.
		if strings.HasPrefix(w, e1AttachPrefix) {
			if !e1Attach.MatchString(got[i]) {
				t.Errorf("command %d: e1.txt has %q, want %s<desk number>", i+1, got[i], e1AttachPrefix)
			}
			continue
		}
		if got[i] != w {
			t.Errorf("command %d: e1.txt has %q, e1.tape shows %q", i+1, got[i], w)
		}
	}
}

// E1 shows a fleet that is up. A transcript recorded while sessions were
// dying runs the right commands and shows the wrong thing.
func TestE1TranscriptShowsNoCrashedSession(t *testing.T) {
	for i, line := range strings.Split(readE1File(t, "e1.txt"), "\n") {
		if strings.Contains(line, "crashed") || strings.Contains(line, "crashloop-backoff") {
			t.Errorf("e1.txt line %d shows a session that is down: %q", i+1, line)
		}
	}
}
