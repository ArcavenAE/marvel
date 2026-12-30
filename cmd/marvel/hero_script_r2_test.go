package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	p = append(p, heroShownHelperProblems(text)...)
	return p
}

// heroShownHelperProblems reads the helper that prints a shown line: its body
// must print "$ marvel $*" and run bounded on exactly the arguments it was
// given, "$@" after the limit and m, and nothing else. A bounded call that
// names other arguments, or adds some, would make the line differ from the call.
func heroShownHelperProblems(text string) []string {
	text = "\n" + text
	start := strings.Index(text, "\nshown() {")
	if start < 0 {
		return []string{`no helper prints "$ marvel $*" and then runs bounded with the same arguments`}
	}
	rest := text[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		return []string{"the shown helper has no closing brace"}
	}
	body := rest[:end]
	var p []string
	if !regexp.MustCompile(`(?m)^\s*echo "\\\$ marvel \$[*@]"\s*$`).MatchString(body) {
		p = append(p, `the shown helper does not print exactly "$ marvel $*"`)
	}
	calls := regexp.MustCompile(`(?m)^\s*bounded\s.*$`).FindAllString(body, -1)
	if len(calls) != 1 || !regexp.MustCompile(`^\s*bounded\s+"\$limit"\s+m\s+"\$@"\s*$`).MatchString(calls[0]) {
		p = append(p, `the shown helper must run exactly one call, bounded "$limit" m "$@", and it runs: `+strings.Join(calls, "; "))
	}
	// The body may not rewrite the positional parameters: "set -- "$*"" before
	// the call would join them into one argument, and the printed line and the
	// bounded call above would still read as the same.
	for _, line := range strings.Split(body, "\n") {
		if regexp.MustCompile(`^\s*((builtin|command)\s+)?set(\s|$)`).MatchString(line) {
			p = append(p, "the shown helper rewrites its arguments with set: "+strings.TrimSpace(line))
		}
	}
	if n := len(regexp.MustCompile(`(?m)^\s*shift\b`).FindAllString(body, -1)); n != 1 {
		p = append(p, "the shown helper must shift once, to take its limit, and it shifts "+strconv.Itoa(n)+" times")
	}
	return p
}

func TestHeroTranscriptShowsTheArgvThatRan(t *testing.T) {
	for _, p := range heroShownLineProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroShownLineReaderReadsWhatItClaims(t *testing.T) {
	good := "shown() {\n  local limit=$1\n  shift\n  echo \"\\$ marvel $*\"\n  bounded \"$limit\" m \"$@\"\n}\nshown 30 kill demo/crew-worker-g1-1\n"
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
		{"a helper that runs other arguments than it prints", strings.Replace(good, `m "$@"`, "m get sessions", 1), true},
		{"a helper that adds an argument", strings.Replace(good, `m "$@"`, `m "$@" extra`, 1), true},
		{"a helper that runs only the tail of its arguments", strings.Replace(good, `m "$@"`, `m "${@:2}"`, 1), true},
		{"a helper that runs a second call", strings.Replace(good, "\n}\n", "\n  bounded 5 m reap\n}\n", 1), true},
		{"a helper that joins its arguments with set --", strings.Replace(good, "  bounded", "  set -- \"$*\"\n  bounded", 1), true},
		{"a helper that joins its arguments with set --, spaced", strings.Replace(good, "  bounded", "  set   --   \"$*\"\n  bounded", 1), true},
		{"a helper that joins its arguments with builtin set", strings.Replace(good, "  bounded", "  builtin set -- \"$*\"\n  bounded", 1), true},
		{"a helper that joins its arguments with command set", strings.Replace(good, "  bounded", "  command set -- \"$*\"\n  bounded", 1), true},
		{"a helper that shifts twice", strings.Replace(good, "  bounded", "  shift\n  bounded", 1), true},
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
		code, _, took := run("3", "sh", "-c", obedient, "sh", marker)
		if code != 124 || took > 10*time.Second {
			t.Errorf("bounded-term: a command that obeys TERM is ended at its limit with 124, got %d after %v", code, took)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("bounded-term-first: the command never saw TERM, so bounded sent KILL first or only: %v", err)
		}
	})
	t.Run("a command that ignores TERM", func(t *testing.T) {
		code, out, took := run("3", "sh", "-c", stubborn, "sh", pidfile)
		if code == -2 {
			t.Fatalf("bounded-kill: bounded was still waiting for a command that ignores TERM after 20s; output %q", out)
		}
		if code != 124 {
			t.Errorf("bounded-status: want 124 for a miss, got %d: %q", code, out)
		}
		if took > 14*time.Second {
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
	cmd := exec.CommandContext(ctx, "bash", "-c", `. "$1"; clean_env=(env); tmux_bin=$2; bounded 4 t -L x list-sessions; echo "rc=$?"`, "x", lib, stub)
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

// The transcript's headings are labels and are not captured from marvel, so
// they must not drift from what the tape does. The tape's beats name the
// steps; the script heads each step with the beat's own words, and heads the
// listing after each step with "the watch view, ...". The transcript carries
// the same headings in the same order.
func heroHeadingProblems(tape, script, transcript string) []string {
	var p []string
	var beats []string
	beat := regexp.MustCompile(`(?m)^# Beat [1-9]: (.*?)\.?$`)
	for _, m := range beat.FindAllStringSubmatch(tape, -1) {
		b := m[1]
		beats = append(beats, strings.ToLower(b[:1])+b[1:])
	}
	if len(beats) != 3 {
		p = append(p, "the tape has "+strconv.Itoa(len(beats))+" numbered beats after the first, want 3")
	}
	var heads []string
	head := regexp.MustCompile(`^\s*echo "# (.*)"\s*$`)
	for _, line := range strings.Split(script, "\n") {
		if m := head.FindStringSubmatch(line); m != nil {
			heads = append(heads, m[1])
		}
	}
	var seen []string
	for _, line := range strings.Split(transcript, "\n") {
		if strings.HasPrefix(line, "# ") {
			seen = append(seen, strings.TrimPrefix(line, "# "))
		}
	}
	if strings.Join(heads, "\n") != strings.Join(seen, "\n") {
		p = append(p, "the script's headings "+strings.Join(heads, " | ")+" differ from the transcript's "+strings.Join(seen, " | "))
	}
	// Each listing is headed by what the viewer sees in the watch view then:
	// the team up, the worker replaced, and the team after the shift.
	watch := []string{"the watch view, team up", "the watch view, worker replaced", "the watch view, after the shift"}
	var want []string
	for i, b := range beats {
		want = append(want, b)
		if i < len(watch) {
			want = append(want, watch[i])
		}
	}
	if len(heads) != len(want) {
		p = append(p, "the script has "+strconv.Itoa(len(heads))+" headings, want "+strconv.Itoa(len(want))+": a beat and then a watch view for each of the tape's beats")
		return p
	}
	for i, w := range want {
		if i%2 == 0 && heads[i] != w {
			p = append(p, "heading "+strconv.Itoa(i+1)+" is "+strconv.Quote(heads[i])+", want the tape's beat "+strconv.Quote(w))
		}
		if i%2 == 1 && heads[i] != w {
			p = append(p, "heading "+strconv.Itoa(i+1)+" is "+strconv.Quote(heads[i])+", want the watch view heading "+strconv.Quote(w))
		}
	}
	return p
}

func TestHeroTranscriptHeadingsMatchTheTapesBeats(t *testing.T) {
	tape, err := os.ReadFile(filepath.Join("..", "..", "docs", "media", "hero.tape"))
	if err != nil {
		t.Fatal(err)
	}
	transcript, err := os.ReadFile(filepath.Join("..", "..", "docs", "media", "hero.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range heroHeadingProblems(string(tape), heroScriptText(t), string(transcript)) {
		t.Error(p)
	}
}

func TestHeroHeadingReaderReadsWhatItClaims(t *testing.T) {
	tape := "# Beat 0: open the watch view above the prompt.\n# Beat 1: declare the team and bring it up.\n# Beat 2: a worker dies, and the team replaces it.\n# Beat 3: the team shifts to a fresh generation.\n"
	heads := []string{"declare the team and bring it up", "the watch view, team up", "a worker dies, and the team replaces it", "the watch view, worker replaced", "the team shifts to a fresh generation", "the watch view, after the shift"}
	script := func(h []string) string {
		var b strings.Builder
		for _, x := range h {
			b.WriteString("  echo \"# " + x + "\"\n")
		}
		return b.String()
	}
	transcript := func(h []string) string {
		var b strings.Builder
		for _, x := range h {
			b.WriteString("# " + x + "\n$ marvel x\n\n")
		}
		return b.String()
	}
	renamed := slices.Clone(heads)
	renamed[2] = "kill a worker"
	short := heads[:4]
	swapped := slices.Clone(heads)
	swapped[1], swapped[5] = swapped[5], swapped[1]
	repeated := slices.Clone(heads)
	repeated[3] = repeated[1]
	cases := []struct {
		name                string
		tape, script, trans string
		bad                 bool
	}{
		{"headings that are the tape's beats", tape, script(heads), transcript(heads), false},
		{"a beat heading that is not the tape's words", tape, script(renamed), transcript(renamed), true},
		{"a transcript that differs from the script", tape, script(heads), transcript(renamed), true},
		{"watch view suffixes that are swapped", tape, script(swapped), transcript(swapped), true},
		{"a watch view suffix that is repeated", tape, script(repeated), transcript(repeated), true},
		{"a missing step", tape, script(short), transcript(short), true},
		{"a tape with a different beat", strings.Replace(tape, "a worker dies", "a worker is stopped", 1), script(heads), transcript(heads), true},
	}
	for _, c := range cases {
		got := heroHeadingProblems(c.tape, c.script, c.trans)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}
