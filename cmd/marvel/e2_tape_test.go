package main

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// The E2 tape (docs/media/e2.tape) shows a team kept running while its operator
// is away: a worker is killed and replaced, and a scribe's pane is read, typed
// into and read again. Its committed transcript (docs/media/e2.txt, written by
// scripts/e2-transcript.sh) holds the same marvel commands. These tests hold the
// two together, with e1_tape_test.go's readers.

const (
	e2Worker = "away/crew-worker-g1-0"
	e2Scribe = "away/crew-scribe-g1-0"
)

// e2Beats are the commands the E2 story is made of, in order.
var e2Beats = []string{
	"marvel work examples/e2.toml",
	"marvel get sessions",
	"marvel kill " + e2Worker,
	"marvel get sessions",
	"marvel capture " + e2Scribe,
	"marvel inject " + e2Scribe + " 'back from lunch' --key Enter",
	"marvel capture " + e2Scribe,
}

func TestE2TapeWritesOnlyIgnoredMedia(t *testing.T) {
	outputs := 0
	for _, line := range strings.Split(readE1File(t, "e2.tape"), "\n") {
		target, ok := strings.CutPrefix(strings.TrimSpace(line), "Output ")
		if !ok {
			continue
		}
		outputs++
		target = strings.Trim(strings.TrimSpace(target), "\"'`")
		if ext := path.Ext(target); ext == ".txt" || ext == ".ascii" {
			t.Errorf("e2.tape declares the text output %q; the transcript is written by scripts/e2-transcript.sh", target)
		}
		if !strings.HasPrefix(target, "out/") {
			t.Errorf("e2.tape writes %q; its media goes under out/", target)
		}
	}
	if outputs == 0 {
		t.Error("e2.tape declares no Output, so a render records nothing")
	}
}

// The marvel commands are all typed in view; the tape hides only the setup, the
// clears and the teardown.
func TestE2TapeShowsTheBeatsInOrder(t *testing.T) {
	shown := e1TapeCommands(readE1File(t, "e2.tape"))
	if !slices.Equal(shown, e2Beats) {
		t.Errorf("e2.tape shows %q, want %q", shown, e2Beats)
	}
}

func TestE2TranscriptShowsTheTapesCommandsInOrder(t *testing.T) {
	got := e1TranscriptCommands(readE1File(t, "e2.txt"))
	if !slices.Equal(got, e2Beats) {
		t.Errorf("e2.txt runs %q, want %q", got, e2Beats)
	}
}

func TestE2TranscriptIsPlainASCIIWithNoHostPath(t *testing.T) {
	for i, line := range strings.Split(readE1File(t, "e2.txt"), "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("e2.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, root := range []string{"/Users/", "/home/", "/private/tmp/", "/var/folders/", "/tmp/"} {
			if strings.Contains(line, root) {
				t.Errorf("e2.txt line %d holds a %s path from the recording host", i+1, root)
				break
			}
		}
	}
}

// e2Listings returns the session rows of each "$ marvel get sessions" listing in
// the transcript, as the agent names on the rows that read running.
func e2Listings(transcript string) [][]string {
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
		case line == "$ marvel get sessions":
			flush()
			in = true
		case strings.HasPrefix(line, "$ ") || strings.HasPrefix(line, "# "):
			flush()
		case in:
			f := strings.Fields(line)
			for i, w := range f {
				if strings.HasPrefix(w, "crew-") && slices.Contains(f[i:], "running") {
					cur = append(cur, w)
				}
			}
		}
	}
	flush()
	return out
}

// E2 shows a worker replaced, so the second listing must not hold the killed
// session, must hold a new worker, and must be as long as the first.
func TestE2TranscriptShowsTheKilledWorkerReplaced(t *testing.T) {
	lists := e2Listings(readE1File(t, "e2.txt"))
	if len(lists) != 2 {
		t.Fatalf("e2.txt holds %d session listings, want 2", len(lists))
	}
	before, after := lists[0], lists[1]
	if len(before) != 3 {
		t.Errorf("the first listing has %d running sessions, want 3: %q", len(before), before)
	}
	killed := strings.TrimPrefix(e2Worker, "away/")
	if !slices.Contains(before, killed) {
		t.Errorf("the first listing does not hold %s: %q", killed, before)
	}
	if slices.Contains(after, killed) {
		t.Errorf("the second listing still holds the killed %s: %q", killed, after)
	}
	if len(after) != len(before) {
		t.Errorf("the second listing has %d running sessions, want the same %d as the first: %q", len(after), len(before), after)
	}
	fresh := 0
	for _, n := range after {
		if !slices.Contains(before, n) {
			fresh++
		}
	}
	if fresh != 1 {
		t.Errorf("the second listing has %d sessions the first lacks, want the one replacement: %q", fresh, after)
	}
}

// The inject beat shows its effect: the scribe echoes what was typed, so the
// second capture holds the text and the first does not.
func TestE2TranscriptShowsTheInjectedTextInThePane(t *testing.T) {
	const typed = "back from lunch"
	var captures []string
	cur := -1
	for _, line := range strings.Split(readE1File(t, "e2.txt"), "\n") {
		switch {
		case line == "$ marvel capture "+e2Scribe:
			captures = append(captures, "")
			cur = len(captures) - 1
		case strings.HasPrefix(line, "$ ") || strings.HasPrefix(line, "# "):
			cur = -1
		case cur >= 0:
			captures[cur] += line + "\n"
		}
	}
	if len(captures) != 2 {
		t.Fatalf("e2.txt holds %d captures of the scribe, want 2", len(captures))
	}
	if strings.Contains(captures[0], typed) {
		t.Errorf("the first capture already holds %q", typed)
	}
	if !strings.Contains(captures[1], typed) {
		t.Errorf("the second capture does not hold %q: %q", typed, captures[1])
	}
}

func TestE2ManifestAsksForThreeSessionsAndAKeptScribe(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "e2.toml"))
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
			if role.RestartPolicy != "always" {
				t.Errorf("role %s restarts %q, and E2 needs a killed session replaced", role.Name, role.RestartPolicy)
			}
		}
	}
	if size != 3 {
		t.Errorf("examples/e2.toml asks for %d sessions, want 3 (two workers and a scribe)", size)
	}
}

// In both session listings the replacement keeps generation 1 and takes a new replica index, which is what
// the page says; a rolling shift would show g2.
func TestE2TranscriptListingsAreAllGenerationOne(t *testing.T) {
	rows := 0
	in := false
	for _, line := range strings.Split(readE1File(t, "e2.txt"), "\n") {
		switch {
		case line == "$ marvel get sessions":
			in = true
			continue
		case strings.HasPrefix(line, "$ ") || strings.HasPrefix(line, "# "):
			in = false
		}
		if !in {
			continue
		}
		f := strings.Fields(line)
		for i, w := range f {
			if strings.HasPrefix(w, "crew-") && i > 0 && slices.Contains(f[i:], "running") {
				rows++
				if f[i-1] != "1" {
					t.Errorf("row %q reads generation %q, want 1", line, f[i-1])
				}
			}
		}
	}
	if rows != 6 {
		t.Errorf("the listings of e2.txt hold %d session rows, want 6 (two listings of three)", rows)
	}
}

func TestE2ManifestSaysRestartAlwaysOnEveryRole(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "e2.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), `restart_policy = "always"`); got != 2 {
		t.Errorf("examples/e2.toml says restart_policy = \"always\" %d times, want once on each of its 2 roles", got)
	}
}
