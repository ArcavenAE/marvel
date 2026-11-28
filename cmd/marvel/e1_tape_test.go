package main

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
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
// the machine that recorded it: neither a home directory nor a scratch one.
func TestE1TranscriptIsPlainASCIIWithNoHostPath(t *testing.T) {
	for i, line := range strings.Split(readE1File(t, "e1.txt"), "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("e1.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, root := range []string{"/Users/", "/home/", "/private/tmp/", "/var/folders/", "/tmp/"} {
			if strings.Contains(line, root) {
				t.Errorf("e1.txt line %d holds a %s path from the recording host", i+1, root)
				break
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

// e1TourSize is the number of sessions the tour manifest asks for.
func e1TourSize(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "tour.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := api.ParseManifestBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	size := 0
	for _, team := range m.Teams {
		for _, role := range team.Roles {
			size += role.Replicas
		}
	}
	if size == 0 {
		t.Fatal("examples/tour.toml asks for no sessions, so there is nothing to hold e1.txt to")
	}
	return size
}

var (
	e1HiddenColumns = regexp.MustCompile(`^\d+ columns? hidden`)
	e1Totals        = regexp.MustCompile(`^totals\s+(\d+) sessions?\b`)
)

// e1IsRow reports whether a line under a table header is still a row of it.
func e1IsRow(line string) bool {
	return strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "$ ") &&
		!strings.HasPrefix(line, "# ") && !e1HiddenColumns.MatchString(line)
}

// e1Cell is the word that starts a row's cell at a header's column.
func e1Cell(line string, column int) string {
	if column >= len(line) {
		return ""
	}
	words := strings.Fields(line[column:])
	if len(words) == 0 {
		return ""
	}
	return words[0]
}

// E1 shows a fleet that is up. A transcript recorded while sessions were dying
// runs the right commands and shows the wrong thing, so each listing that has a
// STATE column must hold one row for every tour session, each running and
// healthy or alive, and the watch frame must count the same number.
func TestE1TranscriptShowsTheTourUp(t *testing.T) {
	want := e1TourSize(t)
	lines := strings.Split(readE1File(t, "e1.txt"), "\n")
	command := ""
	listed := map[string]bool{}
	counted := false
	for i := 0; i < len(lines); i++ {
		if c, ok := strings.CutPrefix(lines[i], "$ "); ok {
			command = c
			continue
		}
		if m := e1Totals.FindStringSubmatch(lines[i]); m != nil && command == "marvel get sessions -w" {
			counted = true
			if m[1] != strconv.Itoa(want) {
				t.Errorf("e1.txt line %d counts %s sessions, and the tour has %d", i+1, m[1], want)
			}
		}
		state, health := strings.Index(lines[i], " STATE "), strings.Index(lines[i], " HEALTH ")
		if state < 0 || health < state {
			continue
		}
		listed[command] = true
		header, rows := i+1, 0
		for i+1 < len(lines) && e1IsRow(lines[i+1]) {
			i++
			rows++
			if got := e1Cell(lines[i], state+1); got != "running" {
				t.Errorf("e1.txt line %d reads state %q, want running: %q", i+1, got, lines[i])
			}
			if got := e1Cell(lines[i], health+1); got != "healthy" && got != "alive" {
				t.Errorf("e1.txt line %d reads health %q, want healthy or alive: %q", i+1, got, lines[i])
			}
		}
		if rows != want {
			t.Errorf("the listing headed at e1.txt line %d has %d rows, and the tour has %d sessions", header, rows, want)
		}
	}
	for _, c := range []string{"marvel get sessions", "marvel get sessions -w"} {
		if !listed[c] {
			t.Errorf("e1.txt shows no listing with STATE and HEALTH under %q", c)
		}
	}
	if !counted {
		t.Error("e1.txt shows no totals line in the watch frame")
	}
}
