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
// transcript that is a literal. A shown line is printed by one helper that also
// runs the same arguments, so the line and the call cannot differ. The text
// "$ marvel" therefore appears once in the script outside comments, followed by
// the helper's own arguments, whatever the spelling (echo, printf, a heredoc).
func heroShownLineProblems(text string) []string {
	var p []string
	var seen []string
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for range strings.Count(line, "$ marvel") {
			seen = append(seen, "script line "+strconv.Itoa(i+1)+": "+strings.TrimSpace(line))
		}
	}
	if len(seen) != 1 {
		p = append(p, "the text \"$ marvel\" appears "+strconv.Itoa(len(seen))+" times outside comments, want exactly once, in the helper that prints the argv it runs: "+strings.Join(seen, "; "))
	}
	for _, s := range seen {
		if !regexp.MustCompile(`\$ marvel \$[*@]`).MatchString(s) {
			p = append(p, "a shown line that is not the helper's own arguments: "+s)
		}
	}
	if !regexp.MustCompile(`(?s)\$ marvel \$[*@].{0,300}bounded`).MatchString(text) {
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
		{"a helper that prints $@", strings.Replace(good, "$*", "$@", 1), false},
		{"a literal echo of a shown line", good + "echo '$ marvel shift demo/crew'\n", true},
		{"a literal echo in double quotes", good + "echo \"\\$ marvel shift demo/crew\"\n", true},
		{"a literal printf with a format", good + "printf '%s\\n' '$ marvel shift demo/crew'\n", true},
		{"a literal heredoc", good + "cat <<EOF\n\\$ marvel shift demo/crew\nEOF\n", true},
		{"a literal heredoc with a plain dollar", good + "cat <<'EOF'\n$ marvel shift demo/crew\nEOF\n", true},
		{"a literal line in a comment is not a line", good + "# echo '$ marvel shift demo/crew'\n", false},
		{"a helper that prints something else", strings.Replace(good, "$*", "x", 1), true},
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
	// Both commands end themselves after 25 s. The stubborn one records its pid
	// and ignores TERM; the obedient one records that it was sent TERM.
	stubborn := `echo $$ >"$1"; trap '' TERM; i=0; while [ "$i" -lt 25 ]; do sleep 1; i=$((i+1)); done`
	obedient := `trap 'echo termed >"$1"; exit 0' TERM; i=0; while [ "$i" -lt 25 ]; do sleep 1; i=$((i+1)); done`
	pidfile := filepath.Join(dir, "stubborn.pid")
	marker := filepath.Join(dir, "termed")
	run := func(limit string, command ...string) (int, string, time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		args := append([]string{"-c", `. "$1"; shift; bounded "$@"`, "x", lib, limit}, command...)
		cmd := exec.CommandContext(ctx, "bash", args...)
		// A grandchild that outlives its shell holds the output pipe, so the
		// read is cut off a little after the process ends and cannot hold the
		// test to the command's own length.
		cmd.WaitDelay = 2 * time.Second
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
		code, _, took := run("1", "sh", "-c", obedient, "sh", marker)
		if code != 124 || took > 8*time.Second {
			t.Errorf("bounded-term: a command that obeys TERM is ended at its limit with 124, got %d after %v", code, took)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("bounded-term-first: the command never saw TERM, so bounded sent KILL first or only: %v", err)
		}
	})
	t.Run("a command that ignores TERM", func(t *testing.T) {
		code, out, took := run("1", "sh", "-c", stubborn, "sh", pidfile)
		if code == -2 {
			t.Fatalf("bounded-kill: bounded was still waiting for a command that ignores TERM after 20s; output %q", out)
		}
		if code != 124 {
			t.Errorf("bounded-status: want 124 for a miss, got %d: %q", code, out)
		}
		if took > 12*time.Second {
			t.Errorf("bounded-grace: want KILL within a few seconds of the limit, took %v", took)
		}
		raw, err := os.ReadFile(pidfile)
		if err != nil {
			t.Fatalf("the stubborn command never recorded its pid: %v", err)
		}
		pid := strings.TrimSpace(string(raw))
		if err := exec.Command("kill", "-0", pid).Run(); err == nil {
			t.Errorf("bounded-reaped: the command (pid %s) was still running after bounded returned, so it sent TERM and gave up without KILL", pid)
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

// heroFunction extracts a function the script defines, so a test runs the
// function the script runs and not a copy.
func heroFunction(t *testing.T, text, name string) string {
	t.Helper()
	start := strings.Index(text, "\n"+name+"() {")
	if start < 0 {
		t.Fatalf("the script has no %s function", name)
	}
	rest := text[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatalf("the script's %s function has no closing brace", name)
	}
	return rest[:end+3]
}

// A tmux call that bounded ends must end the tmux client itself. t is a
// function, so a TERM or KILL sent to the pid bounded holds reaches tmux only
// when t replaces its shell with the command, as m does. The stand-in tmux
// ignores TERM and records its pid, and ends itself after 25 s.
func TestHeroBoundedEndsTheTmuxClientAndNotOnlyItsShell(t *testing.T) {
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "bounded")+"\n"+heroFunction(t, text, "t")), 0o644); err != nil {
		t.Fatal(err)
	}
	pidfile := filepath.Join(dir, "pid")
	stub := filepath.Join(dir, "tmux")
	// The stand-in lets go of the test's output pipe at once, so a client left
	// running does not hold CombinedOutput open and the test reaches the pid
	// check, whose message names t, and not the 20 s limit.
	body := "#!/bin/sh\nexec >/dev/null 2>&1\ntrap '' TERM\necho $$ >" + pidfile + "\ni=0\nwhile [ \"$i\" -lt 25 ]; do sleep 1; i=$((i+1)); done\n"
	if err := os.WriteFile(stub, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", `. "$1"; clean_env=(env); tmux_bin=$2; bounded 1 t -L x list-sessions; echo "rc=$?"`, "x", lib, stub)
	out, _ := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("bounded was still waiting after 20s: %s", out)
	}
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatalf("the stand-in tmux never ran: %v\n%s", err, out)
	}
	pid := strings.TrimSpace(string(raw))
	time.Sleep(500 * time.Millisecond)
	if err := exec.Command("kill", "-0", pid).Run(); err == nil {
		t.Errorf("the tmux client (pid %s) was still running after bounded returned: t does not exec, so bounded ended its shell and not tmux; output %s", pid, out)
	}
}
