package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Round 3 of the hero transcript script (review of marvel#1809): a timed-out
// tmux check must not read as a clean teardown, the script's header must say
// which lines of the transcript are captured, and the wait loops must not
// outlast their deadline by the length of one call.

// runCleanup runs the script's own cleanup function with stand-in bounded,
// daemon_alive and tmux calls, and reports its exit status, its output and the
// tmux calls it made. listRC is the status the stand-in gives the list-sessions
// call: 0 is a server with sessions, 1 is no server, 124 is bounded's timeout.
func runCleanup(t *testing.T, listRC string) (code int, out string, calls string) {
	t.Helper()
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	callsFile := filepath.Join(dir, "calls")
	script := `scratch=$1; calls=$2; tmux_server=hero-x; daemon_pid=""
daemon_alive() { return 1; }
bounded() { shift; echo "$*" >>"$calls"; if [[ "$*" == *list-sessions* ]]; then return "$LIST_RC"; fi; return 0; }
. "$3"
(exit 0)
cleanup`
	cmd := exec.Command("bash", "-c", script, "x", dir, callsFile, lib)
	cmd.Env = append(os.Environ(), "LIST_RC="+listRC)
	cmd.WaitDelay = 2 * time.Second
	b, err := cmd.CombinedOutput()
	code = 0
	if err != nil {
		code = -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	raw, _ := os.ReadFile(callsFile)
	return code, string(b), string(raw)
}

func TestHeroCleanupDoesNotCallATimedOutTmuxCheckClean(t *testing.T) {
	t.Run("control: no tmux server is left", func(t *testing.T) {
		code, out, calls := runCleanup(t, "1")
		if code != 0 || !strings.Contains(out, "clean teardown") || strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-none: want exit 0, a clean teardown and no kill-server, got %d, %q, calls %q", code, out, calls)
		}
	})
	t.Run("control: a tmux server with sessions is ended and the run fails", func(t *testing.T) {
		code, out, calls := runCleanup(t, "0")
		if code == 0 || !strings.Contains(calls, "kill-server") || strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-left: want a non-zero exit, kill-server and no clean teardown, got %d, %q, calls %q", code, out, calls)
		}
	})
	t.Run("a tmux check that times out", func(t *testing.T) {
		code, out, calls := runCleanup(t, "124")
		if !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-timeout-kill: a list-sessions that timed out may hide a server, so cleanup must still end it; calls %q", calls)
		}
		if code == 0 {
			t.Errorf("cleanup-timeout-status: a tmux check that timed out must fail the run, got exit 0; output %q", out)
		}
		if strings.Contains(out, "clean teardown") || !strings.Contains(out, "timed out") {
			t.Errorf("cleanup-timeout-message: want a message that says the teardown timed out and no clean teardown; output %q", out)
		}
	})
}

// heroHeaderProblems reads the script's header comment, which says what the
// transcript holds. The step headings and blank lines are labels the script
// writes itself; everything else comes from a marvel call.
func heroHeaderProblems(text string) []string {
	header := text
	if i := strings.Index(text, "\nset -euo pipefail"); i >= 0 {
		header = text[:i]
	}
	// Join the comment lines into one text, so a claim wrapped over two lines
	// reads as it does to a person.
	header = regexp.MustCompile(`\n#\s?`).ReplaceAllString(header, " ")
	var p []string
	if regexp.MustCompile(`(?s)Every\s+line\s+of\s+the\s+transcript\s+is\s+the\s+output`).MatchString(header) {
		p = append(p, "the header says every line of the transcript is a marvel call's output, and the headings and blank lines are not")
	}
	if !regexp.MustCompile(`(?is)heading.{0,80}label|label.{0,80}heading`).MatchString(header) {
		p = append(p, "the header does not say that the step headings and blank lines are labels")
	}
	return p
}

func TestHeroScriptHeaderSaysWhichLinesAreLabels(t *testing.T) {
	for _, p := range heroHeaderProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroHeaderReaderReadsWhatItClaims(t *testing.T) {
	cases := []struct {
		name string
		text string
		bad  bool
	}{
		{"a header that names the labels", "# Every other line of the transcript is the output of a call.\n# The step headings and the blank lines are labels.\nset -euo pipefail\n", false},
		{"a header that claims every line", "# Every line of the transcript is the output of a bounded marvel call.\nset -euo pipefail\n", true},
		{"a header with the claim wrapped over two lines", "# Every line of the\n# transcript is the output of a call; the headings are labels.\nset -euo pipefail\n", true},
		{"a header that says nothing about labels", "# The transcript holds what marvel printed.\nset -euo pipefail\n", true},
	}
	for _, c := range cases {
		got := heroHeaderProblems(c.text)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}

// heroWaitLoopProblems lists the calls in the script's wait loops that carry a
// literal limit. A loop checks its deadline after each call, so a call with a
// fixed limit can run past the deadline by that limit; the call takes what is
// left of the loop's time.
func heroWaitLoopProblems(text string) []string {
	var p []string
	literal := regexp.MustCompile(`bounded\s+[0-9]+\s+m\s+(reap|get sessions)`)
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if literal.MatchString(line) {
			p = append(p, "script line "+strconv.Itoa(i+1)+" calls a wait loop's marvel command with a literal limit: "+strings.TrimSpace(line))
		}
	}
	return p
}

func TestHeroWaitLoopsTakeTheTimeThatIsLeft(t *testing.T) {
	for _, p := range heroWaitLoopProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroWaitLoopReaderReadsWhatItClaims(t *testing.T) {
	cases := []struct {
		name string
		text string
		bad  bool
	}{
		{"calls that take the time left", "until bounded \"$left\" m reap >/dev/null; do :; done\ntext=$(bounded \"$left\" m get sessions --columns x)\n", false},
		{"a literal limit on the daemon wait", "until bounded 5 m reap >/dev/null 2>&1; do :; done\n", true},
		{"a literal limit on the listing wait", "text=$(bounded 5 m get sessions --columns x)\n", true},
		{"a call outside a wait loop", "tmux_server=$(bounded 10 m config tmux-server)\n", false},
		{"a comment", "# bounded 5 m reap\n", false},
	}
	for _, c := range cases {
		got := heroWaitLoopProblems(c.text)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}

// The shown helper's printed line is compared with the argv it forwards: the
// script's own function runs with a stand-in bounded that records the call it
// is given, and the line the viewer would see must be that call's arguments.
func TestHeroShownPrintsTheArgvItForwards(t *testing.T) {
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "shown.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "shown")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"work", "examples/tour.toml"},
		{"get", "sessions", "--columns", "role,generation,name,state,health,context,age"},
		{"kill", "demo/crew-worker-g1-1"},
		{"shift", "demo/crew"},
	} {
		cmd := exec.Command("bash", append([]string{"-c", `bounded() { shift; echo "RAN $*" >&2; }; . "$1"; shift; shown 30 "$@"`, "x", lib}, args...)...)
		cmd.WaitDelay = 2 * time.Second
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("shown %v: %v\n%s", args, err, stderr.String())
		}
		want := strings.Join(args, " ")
		if got := strings.TrimSpace(stdout.String()); got != "$ marvel "+want {
			t.Errorf("shown-print: shown %v printed %q, want %q", args, got, "$ marvel "+want)
		}
		if got := strings.TrimSpace(stderr.String()); got != "RAN m "+want {
			t.Errorf("shown-ran: shown %v ran %q, want %q", args, got, "RAN m "+want)
		}
	}
}
