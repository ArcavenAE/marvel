package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Round 2 of the hero transcript script (review of marvel#1809). Every line of
// docs/media/hero.txt must come from a marvel call the script ran, so a shown
// command line cannot be a literal that differs from the argv that ran; and no
// step of the script may be able to hang: bounded must end a command that
// ignores TERM, and the tmux calls of the cleanup go through it.

func heroScriptText(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "hero-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/hero-transcript.sh is missing: %v", err)
	}
	return string(data)
}

// heroShownLineProblems reads the script for a command line shown in the
// transcript that is a literal. A shown line is printed by a helper that also
// runs the same arguments, so the line and the call cannot differ.
func heroShownLineProblems(text string) []string {
	var p []string
	literal := regexp.MustCompile(`(echo|printf)\s+(-[a-z]+\s+)?['"]\$ marvel`)
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if literal.MatchString(line) {
			p = append(p, "script line "+strconv.Itoa(i+1)+" prints a shown marvel command as a literal, so it can differ from the argv that runs: "+strings.TrimSpace(line))
		}
	}
	helper := regexp.MustCompile(`(?s)\$ marvel \$[*@].{0,300}bounded`)
	if !helper.MatchString(text) {
		p = append(p, `no helper prints "$ marvel $*" and then runs bounded with the same arguments`)
	}
	return p
}

func TestHeroTranscriptShowsTheArgvThatRan(t *testing.T) {
	for _, p := range heroShownLineProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroShownLineReaderReadsWhatItClaims(t *testing.T) {
	good := "shown() {\n  echo \"\\$ marvel $*\"\n  bounded 30 m \"$@\"\n}\nshown kill demo/crew-worker-g1-1\n"
	cases := []struct {
		name string
		text string
		bad  bool
	}{
		{"a helper that prints the argv it runs", good, false},
		{"a literal echo of a shown line", good + "echo '$ marvel shift demo/crew'\n", true},
		{"a literal printf of a shown line", good + "printf '%s\\n' x\nprintf \"$ marvel work x\"\n", true},
		{"a literal echo in a comment is not a line", good + "# echo '$ marvel shift demo/crew'\n", false},
		{"no helper", "bounded 30 m kill x\n", true},
	}
	for _, c := range cases {
		got := heroShownLineProblems(c.text)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}

// heroBounded extracts the script's bounded function, so the test runs the
// function the script runs and not a copy of it.
func heroBounded(t *testing.T, text string) string {
	t.Helper()
	start := strings.Index(text, "\nbounded() {")
	if start < 0 {
		t.Fatal("the script has no bounded function")
	}
	rest := text[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatal("the script's bounded function has no closing brace")
	}
	return rest[:end+3]
}

// bounded must end a command that ignores TERM: TERM first, then KILL after a
// grace period, and report the miss with status 124. The command ends itself
// after 25 s, so a bounded that waits for it forever fails here by the test's
// own limit and leaves no loop behind.
func TestHeroBoundedEndsACommandThatIgnoresTerm(t *testing.T) {
	fn := heroBounded(t, heroScriptText(t))
	dir := t.TempDir()
	lib := filepath.Join(dir, "bounded.sh")
	if err := os.WriteFile(lib, []byte(fn), 0o644); err != nil {
		t.Fatal(err)
	}
	stubborn := `trap '' TERM; i=0; while [ "$i" -lt 25 ]; do sleep 1; i=$((i+1)); done`
	run := func(limit string, command ...string) (int, string, time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		args := append([]string{"-c", `. "$1"; shift; bounded "$@"`, "x", lib, limit}, command...)
		cmd := exec.CommandContext(ctx, "bash", args...)
		began := time.Now()
		out, err := cmd.CombinedOutput()
		took := time.Since(began)
		code := 0
		if err != nil {
			code = -1
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			}
		}
		if ctx.Err() != nil {
			code = -2
		}
		return code, string(out), took
	}
	t.Run("control: a command that finishes inside its limit", func(t *testing.T) {
		code, out, _ := run("5", "sh", "-c", "echo done")
		if code != 0 || !strings.Contains(out, "done") {
			t.Errorf("bounded-control: want exit 0 and the command's output, got %d: %q", code, out)
		}
	})
	t.Run("control: a command that obeys TERM", func(t *testing.T) {
		code, _, took := run("1", "sh", "-c", "sleep 20")
		if code != 124 || took > 8*time.Second {
			t.Errorf("bounded-term: a command that obeys TERM is ended at its limit with 124, got %d after %v", code, took)
		}
	})
	t.Run("a command that ignores TERM", func(t *testing.T) {
		code, out, took := run("1", "sh", "-c", stubborn)
		if code == -2 {
			t.Fatalf("bounded-kill: bounded was still waiting for a command that ignores TERM after 20s; output %q", out)
		}
		if code != 124 {
			t.Errorf("bounded-status: want 124 for a miss, got %d: %q", code, out)
		}
		if took > 12*time.Second {
			t.Errorf("bounded-grace: want KILL within a few seconds of the limit, took %v", took)
		}
	})
}

// heroUnboundedTmuxProblems lists the script's tmux calls that do not go
// through bounded. The cleanup runs after a failure, so a tmux call that
// hangs there holds the CI job until its own timeout.
func heroUnboundedTmuxProblems(text string) []string {
	var p []string
	call := regexp.MustCompile(`(^|[^A-Za-z0-9_])t -L `)
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") || !call.MatchString(line) {
			continue
		}
		if !regexp.MustCompile(`bounded\s+[0-9]+\s+t -L `).MatchString(line) {
			p = append(p, "script line "+strconv.Itoa(i+1)+" calls tmux outside bounded: "+strings.TrimSpace(line))
		}
	}
	return p
}

func TestHeroScriptBoundsItsTmuxCalls(t *testing.T) {
	for _, p := range heroUnboundedTmuxProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroTmuxReaderReadsWhatItClaims(t *testing.T) {
	cases := []struct {
		name string
		text string
		bad  bool
	}{
		{"a bounded list and kill", "if bounded 10 t -L \"$s\" list-sessions; then\n  bounded 10 t -L \"$s\" kill-server\nfi\n", false},
		{"an unbounded list", "if t -L \"$s\" list-sessions; then :; fi\n", true},
		{"an unbounded kill", "  t -L \"$s\" kill-server\n", true},
		{"a bounded call with a bounded one beside an unbounded one", "x && bounded 10 t -L a list-sessions\nt -L b kill-server\n", true},
		{"a comment", "# t -L x kill-server\n", false},
	}
	for _, c := range cases {
		got := heroUnboundedTmuxProblems(c.text)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}
