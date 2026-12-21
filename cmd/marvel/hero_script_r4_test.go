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

// Round 4 of the hero transcript script (review of marvel#1809): any status
// from the tmux check other than "no server" must end the server and fail the
// run, kill-server's own status counts, the shown helper's test compares
// argument boundaries, an escaped spelling of a shown line is refused, and the
// comment on time_left states the overrun the helper allows.

// runCleanupK runs the script's cleanup function like runCleanup does, with the
// status of the kill-server call set as well.
func runCleanupK(t *testing.T, listRC, killRC string) (code int, out string, calls string) {
	t.Helper()
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "t"), 0o755); err != nil {
		t.Fatal(err)
	}
	callsFile := filepath.Join(dir, "calls")
	script := `scratch=$1; calls=$2; tmux_server=hero-x; daemon_pid=""
daemon_alive() { return 1; }
bounded() { shift; echo "$*" >>"$calls"; if [[ "$*" == *list-sessions* ]]; then
  n=$(cat "$scratch/count" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$scratch/count"
  if ((n > 1)) || [[ "$LIST_RC" == 1 ]]; then echo "no server running on $(cd -P "$scratch/t" && pwd -P)/tmux-$(id -u)/hero-x" >&2; fi
  if ((n > 1)); then return 1; fi
  return "$LIST_RC"
fi; if [[ "$*" == *kill-server* ]]; then return "$KILL_RC"; fi; return 0; }
. "$3"
(exit 0)
cleanup`
	cmd := exec.Command("bash", "-c", script, "x", dir, callsFile, lib)
	cmd.Env = append(os.Environ(), "LIST_RC="+listRC, "KILL_RC="+killRC)
	cmd.WaitDelay = 2 * time.Second
	b, err := cmd.CombinedOutput()
	if err != nil {
		code = -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	raw, _ := os.ReadFile(callsFile)
	// The scratch directory is named after the subtest, so a match on the
	// output must not read it.
	return code, strings.ReplaceAll(string(b), dir, "<scratch>"), string(raw)
}

func TestHeroCleanupEndsTheServerOnAnyStatusButNoServer(t *testing.T) {
	t.Run("control: status 1 is no server and a clean teardown", func(t *testing.T) {
		code, out, calls := runCleanupK(t, "1", "0")
		if code != 0 || !strings.Contains(out, "clean teardown") || !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-none: want exit 0, a clean teardown and a kill-server (a status of 1 does not prove the server is gone), got %d, %q, calls %q", code, out, calls)
		}
	})
	for _, rc := range []string{"2", "126", "127", "134", "137", "143"} {
		t.Run("list-sessions status "+rc, func(t *testing.T) {
			code, out, calls := runCleanupK(t, rc, "0")
			if !strings.Contains(calls, "kill-server") {
				t.Errorf("cleanup-status-%s-kill: a list-sessions that ended with status %s did not say the server is gone, so cleanup must still end it; calls %q", rc, rc, calls)
			}
			if code == 0 {
				t.Errorf("cleanup-status-%s-exit: a tmux check that ended with status %s must fail the run, got exit 0; output %q", rc, rc, out)
			}
			if strings.Contains(out, "clean teardown") {
				t.Errorf("cleanup-status-%s-message: status %s must not read as a clean teardown; output %q", rc, rc, out)
			}
		})
	}
	t.Run("a kill-server that fails", func(t *testing.T) {
		code, out, _ := runCleanupK(t, "0", "1")
		if code == 0 || strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-kill-status: want a non-zero exit and no clean teardown, got %d, %q", code, out)
		}
		if !regexp.MustCompile(`(?i)kill-server.*(failed|did not)|(failed|did not).*kill-server`).MatchString(out) {
			t.Errorf("cleanup-kill-message: want a line that says kill-server failed, so the log names the cause; output %q", out)
		}
	})
	t.Run("control: a kill-server that succeeds says nothing about a failure", func(t *testing.T) {
		_, out, calls := runCleanupK(t, "0", "0")
		if !strings.Contains(calls, "kill-server") {
			t.Fatalf("cleanup-kill-control-call: want a kill-server call for a server with sessions, calls %q", calls)
		}
		if regexp.MustCompile(`(?i)kill-server.*(failed|did not)|(failed|did not).*kill-server`).MatchString(out) {
			t.Errorf("cleanup-kill-control-message: a kill-server that succeeded must not print a failure line; output %q", out)
		}
	})
	t.Run("a kill-server that times out after a timed-out check", func(t *testing.T) {
		code, out, _ := runCleanupK(t, "124", "124")
		if code == 0 || strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-kill-timeout: want a non-zero exit and no clean teardown, got %d, %q", code, out)
		}
		if !regexp.MustCompile(`(?i)kill-server.*(failed|did not)|(failed|did not).*kill-server`).MatchString(out) {
			t.Errorf("cleanup-kill-timeout-message: want a line that says kill-server failed; output %q", out)
		}
	})
}

// shownRun runs a shown helper (the text of the function) with a stand-in
// bounded that writes each argument it receives on a line of its own, and
// returns what shown printed and the arguments bounded got after the limit.
func shownRun(t *testing.T, fn string, args []string) (printed string, argv []string) {
	t.Helper()
	dir := t.TempDir()
	lib := filepath.Join(dir, "shown.sh")
	if err := os.WriteFile(lib, []byte(fn), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{"-c", `bounded() { shift; printf '%s\n' "$@" >&2; }; . "$1"; shift; shown 30 "$@"`, "x", lib}, args...)...)
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("shown %q: %v\n%s", args, err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
}

// shownProblems compares the printed line and the argument list, one argument
// per line, so a helper that joins "$@" into one word is seen.
func shownProblems(t *testing.T, fn string, args []string) []string {
	t.Helper()
	var p []string
	printed, argv := shownRun(t, fn, args)
	if want := "$ marvel " + strings.Join(args, " "); printed != want {
		p = append(p, "printed "+strconv.Quote(printed)+", want "+strconv.Quote(want))
	}
	want := append([]string{"m"}, args...)
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		p = append(p, "ran arguments "+strconv.Quote(strings.Join(argv, "|"))+", want "+strconv.Quote(strings.Join(want, "|")))
	}
	return p
}

var shownArgCases = [][]string{
	{"work", "examples/tour.toml"},
	{"get", "sessions", "--columns", "role,generation,name,state,health,context,age"},
	{"kill", "demo/crew-worker-g1-1"},
	{"shift", "demo/crew"},
	{"kill", "an argument with spaces"},
}

func TestHeroShownPassesEachArgumentOnItsOwn(t *testing.T) {
	fn := heroFunction(t, heroScriptText(t), "shown")
	for _, args := range shownArgCases {
		for _, p := range shownProblems(t, fn, args) {
			t.Errorf("shown-argv: shown %q: %s", args, p)
		}
	}
}

func TestHeroShownReaderSeesAJoinedArgument(t *testing.T) {
	joined := "shown() {\n  local limit=$1\n  shift\n  echo \"\\$ marvel $*\"\n  bounded \"$limit\" m \"$*\"\n}\n"
	good := strings.Replace(joined, `m "$*"`, `m "$@"`, 1)
	// The form the review named: the call still reads bounded "$limit" m "$@".
	viaSet := strings.Replace(good, "  bounded", "  set -- \"$*\"\n  bounded", 1)
	args := []string{"get", "sessions", "--columns", "role,name"}
	if p := shownProblems(t, good, args); len(p) != 0 {
		t.Errorf("shown-reader-control: a helper that passes \"$@\" reads as wrong: %q", p)
	}
	for name, fn := range map[string]string{"joined in the call": joined, "joined by set --": viaSet} {
		if p := shownProblems(t, fn, args); len(p) == 0 {
			t.Errorf("shown-reader-%s: a helper that joins \"$@\" into one argument reads as right", name)
		}
	}
}

// heroEscapedShownProblems lists the lines outside comments that could print a
// shown line without the helper by a spelling the literal "$ marvel" reader
// cannot see: an octal, hex or unicode escape of the dollar sign, or an
// ANSI-C quoted string. The helper's own body is the one place a dollar sign is
// printed.
func heroEscapedShownProblems(text string) []string {
	var p []string
	escape := regexp.MustCompile(`\\0{0,2}44|\\x24|\\u0*24|\\U0*24|\$'`)
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if escape.MatchString(line) {
			p = append(p, "script line "+strconv.Itoa(i+1)+" spells a dollar sign by an escape or an ANSI-C string: "+strings.TrimSpace(line))
		}
	}
	return p
}

func TestHeroScriptSpellsNoShownLineByAnEscape(t *testing.T) {
	for _, p := range heroEscapedShownProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroEscapedShownReaderReadsWhatItClaims(t *testing.T) {
	cases := []struct {
		name string
		text string
		bad  bool
	}{
		{"the helper and ordinary lines", "echo \"\\$ marvel $*\"\nbounded 5 m reap\n", false},
		{"an octal escape in printf", "printf '\\044 marvel shift demo/crew\\n'\n", true},
		{"a padded octal escape", "printf '\\0044 marvel shift\\n'\n", true},
		{"a hex escape", "printf '\\x24 marvel shift\\n'\n", true},
		{"a unicode escape", "printf '\\u0024 marvel shift\\n'\n", true},
		{"an ANSI-C string", "echo $'\\x24 marvel shift'\n", true},
		{"an escape in a comment", "# printf '\\044 marvel'\n", false},
	}
	for _, c := range cases {
		got := heroEscapedShownProblems(c.text)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}

// The comment on time_left names the overrun a call can have. The helper gives
// a call at least 1 s, and bounded then allows 3 s after the limit before it
// kills, so a call started at the deadline can end 4 s after it.
func heroOverrunCommentProblems(text string) []string {
	i := strings.Index(text, "\ntime_left() {")
	if i < 0 {
		return []string{"the script has no time_left helper"}
	}
	var comment []string
	for _, line := range strings.Split(text[:i], "\n") {
		if strings.HasPrefix(line, "#") {
			comment = append(comment, strings.TrimSpace(strings.TrimPrefix(line, "#")))
		} else {
			comment = nil
		}
	}
	c := strings.Join(comment, " ")
	var p []string
	if !regexp.MustCompile(`\b4 s after`).MatchString(c) {
		p = append(p, "the comment on time_left does not say a call can end 4 s after the deadline: "+strconv.Quote(c))
	}
	if regexp.MustCompile(`\b3 s after the deadline`).MatchString(c) {
		p = append(p, "the comment on time_left says a call ends up to 3 s after the deadline, which is the grace and not the overrun: "+strconv.Quote(c))
	}
	return p
}

func TestHeroTimeLeftCommentStatesTheOverrun(t *testing.T) {
	for _, p := range heroOverrunCommentProblems(heroScriptText(t)) {
		t.Error(p)
	}
}

func TestHeroOverrunReaderReadsWhatItClaims(t *testing.T) {
	cases := []struct {
		name string
		text string
		bad  bool
	}{
		{"a comment that says 4 s", "# time_left prints the seconds left. A call started with less than 4 s\n# left can end up to 4 s after the deadline.\ntime_left() {\n", false},
		{"a comment that says 3 s", "# time_left prints the seconds left. A call can end up to 3 s after the deadline.\ntime_left() {\n", true},
		{"no helper", "echo hi\n", true},
	}
	for _, c := range cases {
		got := heroOverrunCommentProblems("\n" + c.text)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}
