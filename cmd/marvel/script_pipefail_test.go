package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/shorttmp"
)

// A shell script that sets pipefail and tests a pipeline with `grep -q` can fail
// open. grep -q leaves at its first match; if the writer upstream is still
// writing, it takes SIGPIPE, pipefail turns the pipeline's status into 141, and
// an `if` or `while` reads the match as no match. On main, the C3 transcript
// script printed "this recording needs macOS" instead of its MARVEL_ refusal
// (main CI run 46326383499, c3_tape_test.go:691), because `env | grep -q
// '^MARVEL_'` lost that race. The same line is in the E1 and M3 scripts, and
// the C3 script waits on `m get sessions | grep -q ...`, where the same loss ends
// the wait early.
//
// Two tests hold this. One reads every script under scripts/ and refuses a quiet
// grep at the end of a pipe in any that sets pipefail. The other runs each
// transcript script's MARVEL_ guard with the variable first in a large
// environment, many times, and wants a refusal every time.

// pipefailQuietGrep matches a grep that is quiet (-q, a short-option cluster
// holding q, --quiet or --silent) and sits at the end of a pipe, with the
// command named bare or by path.
// Residuals: forms the matcher does not read, none present in a pipefail script
// today, and left out on purpose.
//   - fgrep -q at the end of a pipe
//   - a quiet grep behind an assignment or wrapper (LC_ALL=C grep -q, command grep -q, xargs grep -q, { grep -q; })
//   - -e PATTERN placed before -q (grep -e x -q)
//   - set -o errexit -o pipefail on one line
//   - other early-exit readers (awk exit, head, grep -m1): outside this ruling's scope
var pipefailQuietGrep = regexp.MustCompile(`\|&?\s*(?:\S*/)?e?grep\s+(?:-\S+\s+)*?(?:-[A-Za-z]*q[A-Za-z]*|--quiet|--silent)(?:\s|$)`)

var pipefailSet = regexp.MustCompile(`^\s*set\s+(?:-\S+\s+)*-[A-Za-z]*o\s+pipefail\b|^\s*set\s+-[A-Za-z]*\s+pipefail\b`)

// pipefailLogicalLines joins a line that ends in a pipe or a backslash with the
// line after it, drops whole-line comments, and returns each logical line with
// the number of the line it starts on.
func pipefailLogicalLines(text string) (lines []string, at []int) {
	cur, start := "", 0
	for i, raw := range strings.Split(text, "\n") {
		if cur == "" && strings.HasPrefix(strings.TrimSpace(raw), "#") {
			continue
		}
		if cur == "" {
			start = i + 1
		}
		trimmed := strings.TrimRight(raw, " \t")
		switch {
		case strings.HasSuffix(trimmed, "\\"):
			cur += strings.TrimSuffix(trimmed, "\\") + " "
		case strings.HasSuffix(trimmed, "|") && !strings.HasSuffix(trimmed, "||"):
			cur += trimmed + " "
		default:
			cur += raw
			lines = append(lines, cur)
			at = append(at, start)
			cur = ""
		}
	}
	if cur != "" {
		lines = append(lines, cur)
		at = append(at, start)
	}
	return lines, at
}

// pipefailFindings returns "line N: text" for each quiet grep at the end of a
// pipe, or nil when the script does not set pipefail.
func pipefailFindings(text string) []string {
	lines, at := pipefailLogicalLines(text)
	sets := false
	for _, l := range lines {
		if pipefailSet.MatchString(l) {
			sets = true
			break
		}
	}
	if !sets {
		return nil
	}
	var out []string
	for i, l := range lines {
		if pipefailQuietGrep.MatchString(l) {
			out = append(out, fmt.Sprintf("line %d: %s", at[i], strings.TrimSpace(l)))
		}
	}
	return out
}

// The matcher finds what it claims and leaves alone what it does not. Each row
// is a whole script, so the pipefail line is part of what the matcher reads.
func TestPipefailQuietGrepMatcherReadsWhatItClaims(t *testing.T) {
	for _, c := range []struct {
		name   string
		script string
		bad    bool
	}{
		{"short flag", "set -euo pipefail\nif env | grep -q '^X'; then :; fi\n", true},
		{"cluster with i", "set -euo pipefail\nm events | grep -qi x\n", true},
		{"cluster with E", "set -uo pipefail\nm events | grep -qE 'a|b'\n", true},
		{"flag after another", "set -euo pipefail\nm events | grep -i -q x\n", true},
		{"long flag", "set -euo pipefail\nm events | grep --quiet x\n", true},
		{"silent flag", "set -euo pipefail\nm events | grep --silent x\n", true},
		{"egrep", "set -euo pipefail\nm events | egrep -q x\n", true},
		{"by path", "set -euo pipefail\nm events | /usr/bin/grep -q x\n", true},
		{"in a while", "set -euo pipefail\nwhile m get sessions | grep -q 'a'; do :; done\n", true},
		{"pipe at the end of the line", "set -euo pipefail\nm events |\n  grep -q x\n", true},
		{"set pipefail on its own", "set -o pipefail\nm events | grep -q x\n", true},
		{"here-string, no pipe", "set -euo pipefail\ngrep -q x <<<\"$y\"\n", false},
		{"file argument, no pipe", "set -euo pipefail\ngrep -q x \"$f\"\n", false},
		{"loud grep at the end of a pipe", "set -euo pipefail\nm events | grep x\n", false},
		{"redirect to null, no -q", "set -euo pipefail\nif m events | grep x >/dev/null; then :; fi\n", false},
		{"grep -m1 is not quiet", "set -euo pipefail\nm events | grep -m1 x\n", false},
		{"comment names the form", "set -euo pipefail\n# m events | grep -q x\n", false},
		{"no pipefail", "set -eu\nm events | grep -q x\n", false},
		{"a quiet grep that starts the pipe", "set -euo pipefail\ngrep -q x f | cat\n", false},
	} {
		got := len(pipefailFindings(c.script)) > 0
		if got != c.bad {
			t.Errorf("%s: pipefailFindings reports a hit = %v, want %v, for %q", c.name, got, c.bad, c.script)
		}
	}
}

// No script under scripts/ that sets pipefail ends a pipe in a quiet grep.
func TestScriptsWithPipefailEndNoPipeInAQuietGrep(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "scripts", "*.sh"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no scripts under scripts/ (err %v), so there is nothing to read", err)
	}
	sort.Strings(paths)
	setters := 0
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		lines, _ := pipefailLogicalLines(string(data))
		for _, l := range lines {
			if pipefailSet.MatchString(l) {
				setters++
				break
			}
		}
		for _, f := range pipefailFindings(string(data)) {
			t.Errorf("scripts/%s, %s: a quiet grep at the end of a pipe loses to SIGPIPE under pipefail and reads a match as none; use grep without -q and send its output to /dev/null, or test the text with a shell pattern", filepath.Base(p), f)
		}
	}
	if setters < 3 {
		t.Errorf("only %d scripts under scripts/ set pipefail, want the C3, E1 and M3 transcript scripts at least, so the reader is not finding the scripts it is meant to check", setters)
	}
}

// The typed tape lines run in the shell VHS starts, which does not set pipefail,
// so the same pipe there cannot lose this race. Held here so the day a tape sets
// it, the tape lines are read too.
func TestTapesDoNotSetPipefail(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "docs", "media", "*.tape"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no tapes under docs/media (err %v)", err)
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "pipefail") {
			t.Errorf("%s mentions pipefail, so its typed `| grep -q` lines need the same reading as the scripts", p)
		}
	}
}

// Each transcript script refuses a host that has a MARVEL_ variable, whatever the
// size of the environment or where in it the variable sits. The variable goes
// first, so env has most of the environment still to write when grep -q leaves,
// which is the case that lost the race on main. Run many times, because the loss
// is a race and one pass proves nothing.
func TestTranscriptScriptsRefuseAMarvelVariableFirstInALargeEnvironment(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	pad := strings.Repeat("x", 200)
	big := make([]string, 0, 2000)
	for i := 0; i < 2000; i++ {
		big = append(big, fmt.Sprintf("PAD_%04d=%s", i, pad))
	}
	const runs = 25
	// The stimulus control: a fixed script with the old guard shape, in the same
	// environment. If it never loses the race on this host, a pass below proves
	// nothing, so the test skips instead of passing without a stimulus.
	stim := filepath.Join(shorttmp.Dir(t), "stimulus.sh")
	if err := os.WriteFile(stim, []byte("set -o pipefail\nif env | grep -q '^MARVEL_'; then echo refused; else echo skipped; fi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	lost := 0
	for i := 0; i < 50; i++ {
		cmd := exec.Command(bash, stim)
		cmd.Env = append([]string{"MARVEL_X=1", "PATH=/usr/bin:/bin"}, big...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the stimulus script failed: %v", err)
		}
		if strings.TrimSpace(string(out)) == "skipped" {
			lost++
		}
	}
	if lost == 0 {
		t.Skip("this host does not reproduce the race: the old guard shape never lost it in 50 runs, so a pass here would prove nothing")
	}
	for _, name := range []string{"c1", "c3", "e1", "e2", "m3"} {
		t.Run(name, func(t *testing.T) {
			root := shorttmp.Dir(t)
			for _, d := range []string{"scripts", "h"} {
				if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			src, err := os.ReadFile(filepath.Join("..", "..", "scripts", name+"-transcript.sh"))
			if err != nil {
				t.Fatalf("scripts/%s-transcript.sh cannot be read: %v", name, err)
			}
			script := filepath.Join(root, "scripts", name+"-transcript.sh")
			if err := os.WriteFile(script, src, 0o755); err != nil {
				t.Fatal(err)
			}
			run := func(first ...string) (string, int) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, bash, script)
				env := append([]string{}, first...)
				env = append(env, "HOME="+filepath.Join(root, "h"), "TMPDIR="+root, "PATH=/usr/bin:/bin")
				cmd.Env = append(env, big...)
				out, err := cmd.CombinedOutput()
				code := 0
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
				return string(out), code
			}
			// The control: the same large environment with no MARVEL_ variable
			// gets past the guard and stops at a later check (no build here), so
			// a refusal below is the guard's and not a script that refuses all.
			out, code := run()
			if code == 0 || strings.Contains(out, "MARVEL_") {
				t.Fatalf("control: with no MARVEL_ variable the script exited %d and printed %q, want a nonzero exit that does not name MARVEL_", code, out)
			}
			missed := 0
			var last string
			for i := 0; i < runs; i++ {
				out, code := run("MARVEL_X=1")
				if code == 0 || !strings.Contains(out, "MARVEL_") {
					missed++
					last = fmt.Sprintf("exit %d, printed %q", code, out)
				}
			}
			if missed > 0 {
				t.Errorf("with MARVEL_X=1 first in a large environment, %d of %d runs did not refuse and name MARVEL_; the last: %s", missed, runs, last)
			}
		})
	}
}
