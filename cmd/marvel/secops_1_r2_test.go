package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Round 2 of reel 1 (review of marvel#1811). The teardown of the transcript
// script and of the tape follows the rule marvel#1809 settled in its round 6:
// tmux's client returns 1 for "no server running" and for every other failure
// to connect, and it leaves a stale socket file behind, so neither the status
// alone nor the socket file shows the server is gone. After kill-server a
// bounded list-sessions keeps its stderr, and the server is gone only on status
// 1 with exactly "no server running on <P>" or "error connecting to <P> (No
// such file or directory)", where <P> is the physical path of this run's socket
// (tmux 3.5a resolves TMUX_TMPDIR with realpath(), tmux.c expand_paths). The
// daemon goes TERM, a bounded wait, KILL, and a check that it is gone. The tape
// has a trap, every exit path ends in the cleanup, and every wait has a bound.

// secops1Function returns the text of a shell function of a script, from its
// first line to its closing brace.
func secops1Function(t *testing.T, text, name string) string {
	t.Helper()
	start := strings.Index("\n"+text, "\n"+name+"() {")
	if start < 0 {
		t.Fatalf("the script has no %s function", name)
	}
	rest := ("\n" + text)[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatalf("the script's %s function has no closing brace", name)
	}
	return rest[:end+3]
}

// runSecops1Cleanup runs the transcript script's cleanup function with
// stand-ins for its tmux calls. The first list-sessions returns listRC. The
// kill-server call leaves the socket file where it is or moves it aside. The
// list-sessions after kill-server returns finalRC and prints finalMsg to its
// stderr, which the script must capture and read. "<sock>" in finalMsg stands
// for this run's socket path as tmux prints it: the physical one, under a
// scratch directory that the script holds through a link.
func runSecops1Cleanup(t *testing.T, listRC string, present, killMoves bool, finalRC, finalMsg string) (code int, out, calls string) {
	t.Helper()
	text := secops1Read(t, "scripts", "secops1-transcript.sh")
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(secops1Function(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(filepath.Join(real, "t", "tmux-"+strconv.Itoa(os.Getuid())), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(real, "t", "tmux-"+strconv.Itoa(os.Getuid()), "s1-x")
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(sock)); err == nil {
		sock = filepath.Join(resolved, "s1-x")
	}
	if present {
		if err := os.WriteFile(sock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	finalMsg = strings.ReplaceAll(finalMsg, "<sock>", sock)
	callsFile := filepath.Join(dir, "calls")
	script := `scratch=$1; calls=$2; sock=$4; cnt=$2.count; tmux_server=s1-x; daemon_pid=""
daemon_alive() { return 1; }
bounded() { limit=$1; shift; echo "$limit $*" >>"$calls"
  if [[ "$*" == *list-sessions* ]]; then
    n=$(cat "$cnt" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$cnt"
    if ((n == 1)); then
      if [[ "$LIST_RC" == 1 ]]; then echo "no server running on $sock" >&2; fi
      return "$LIST_RC"
    fi
    if [[ -n "$FINAL_MSG" ]]; then echo "$FINAL_MSG" >&2; fi
    return "$FINAL_RC"
  fi
  if [[ "$*" == *kill-server* && "$KILL_MOVES" == 1 ]]; then mv "$sock" "$sock.gone"; fi
  return 0; }
. "$3"
(exit 0)
cleanup`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", link, callsFile, lib, sock)
	cmd.Env = append(os.Environ(), "LIST_RC="+listRC, "KILL_MOVES="+map[bool]string{true: "1", false: "0"}[killMoves], "FINAL_RC="+finalRC, "FINAL_MSG="+finalMsg)
	cmd.WaitDelay = 2 * time.Second
	b, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Errorf("cleanup-timeout: cleanup did not end within the test's 20 s deadline; output %q", string(b))
	}
	if err != nil {
		code = -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	raw, _ := os.ReadFile(callsFile)
	return code, strings.ReplaceAll(string(b), dir, "<scratch>"), string(raw)
}

func TestSecops1CleanupProvesTheTmuxServerIsGone(t *testing.T) {
	t.Parallel()
	const gone = "no server running on <sock>"
	t.Run("a stale socket file and the no-server answer on this run's path is clean", func(t *testing.T) {
		t.Parallel()
		code, out, calls := runSecops1Cleanup(t, "1", true, false, "1", gone)
		if code != 0 || !strings.Contains(out, "clean teardown") || !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-final-gone: want exit 0, a clean teardown and a kill-server, got %d, %q, calls %q", code, out, calls)
		}
	})
	t.Run("no socket file and the missing-file answer on this run's path is clean", func(t *testing.T) {
		t.Parallel()
		code, out, calls := runSecops1Cleanup(t, "1", false, false, "1", "error connecting to <sock> (No such file or directory)")
		if code != 0 || !strings.Contains(out, "clean teardown") || strings.Count(calls, "list-sessions") != 2 || !strings.Contains(calls, "kill-server") {
			t.Errorf("cleanup-final-enoent: tmux prints this when the socket file is absent, which proves the server is gone; want exit 0, a clean teardown, a kill-server and two list-sessions, got %d, %q, calls %q", code, out, calls)
		}
	})
	for _, c := range []struct {
		name, rc, msg, want string
	}{
		{"the no-server answer on a different path", "1", "no server running on /somewhere/else/tmux-0/other", "/somewhere/else"},
		{"an error connecting", "1", "error connecting to <sock> (Permission denied)", "Permission denied"},
		{"the no-server answer for the same server name under another directory", "1", "no server running on /somewhere/else/tmux-0/s1-x", "/somewhere/else"},
		{"the missing-file answer for the same server name under another directory", "1", "error connecting to /somewhere/else/tmux-0/s1-x (No such file or directory)", "/somewhere/else"},
		{"the missing-file answer on a different path", "1", "error connecting to /somewhere/else/tmux-0/other (No such file or directory)", "/somewhere/else"},
		{"a status of 0, a server still answering", "0", "", ""},
		{"a check that times out", "124", "", ""},
		{"a status of 1 with no message", "1", "", ""},
		{"another status", "126", "", ""},
	} {
		t.Run("the final check says "+c.name+" and the run fails", func(t *testing.T) {
			t.Parallel()
			code, out, calls := runSecops1Cleanup(t, "1", true, true, c.rc, c.msg)
			if code == 0 || strings.Contains(out, "clean teardown") {
				t.Errorf("cleanup-final-%s: want a non-zero exit and no clean teardown, got %d, %q", c.rc, code, out)
			}
			if !strings.Contains(calls, "kill-server") {
				t.Errorf("cleanup-final-kill: want a kill-server call; calls %q", calls)
			}
			if c.want != "" && !strings.Contains(out, c.want) {
				t.Errorf("cleanup-final-stderr: the failure must print the stderr it read (%q); output %q", c.want, out)
			}
		})
	}
	t.Run("a server found by the first check fails the run even when the final answer is no server", func(t *testing.T) {
		t.Parallel()
		code, out, calls := runSecops1Cleanup(t, "0", true, true, "1", gone)
		if code == 0 || strings.Contains(out, "clean teardown") {
			t.Errorf("cleanup-found: a server with sessions fails the run even when kill-server ends it, got %d, %q", code, out)
		}
		if strings.Count(calls, "list-sessions") != 2 {
			t.Errorf("cleanup-found-final: the final check still runs after a server was found; calls %q", calls)
		}
	})
}

// The check after kill-server is bounded like the first one: a tmux client that
// hangs there must not hang the cleanup.
func TestSecops1FinalTmuxCheckIsBounded(t *testing.T) {
	t.Parallel()
	_, _, calls := runSecops1Cleanup(t, "1", true, false, "1", "no server running on <sock>")
	var checks []string
	for _, l := range strings.Split(calls, "\n") {
		if strings.Contains(l, "list-sessions") {
			checks = append(checks, l)
		}
	}
	if len(checks) < 2 {
		t.Fatalf("cleanup-final-bound: want a list-sessions after kill-server, calls %q", calls)
	}
	f := strings.Fields(checks[len(checks)-1])
	limit, err := strconv.Atoi(f[0])
	if err != nil || limit < 1 || limit > 10 {
		t.Errorf("cleanup-final-limit: the list-sessions after kill-server runs with limit %q, want 1 to 10 s: %q", f[0], checks[len(checks)-1])
	}
}

// secops1TmuxCommentProblems reads the comment above the tmux check. A reachable
// server with no sessions returns 0 (tmux 3.5a), and 1 is every failure to
// connect, so the comment may not say that 1 means "no sessions".
func secops1TmuxCommentProblems(text string) []string {
	i := strings.Index(text, `list-sessions >/dev/null 2>&1 || tmux_rc=$?`)
	if i < 0 {
		return []string{"the script has no tmux check that sets tmux_rc"}
	}
	i = strings.LastIndex(text[:i], "\n") + 1
	lines := strings.Split(strings.TrimRight(text[:i], "\n"), "\n")
	var comment []string
	for j := len(lines) - 1; j >= 0; j-- {
		l := strings.TrimSpace(lines[j])
		if !strings.HasPrefix(l, "#") {
			break
		}
		comment = append([]string{strings.TrimSpace(strings.TrimPrefix(l, "#"))}, comment...)
	}
	c := strings.Join(comment, " ")
	var p []string
	if regexp.MustCompile(`(?i)\b1\b[^.]*no sessions`).MatchString(c) {
		p = append(p, "the comment on the tmux check says a status of 1 means the server has no sessions: "+strconv.Quote(c))
	}
	if !regexp.MustCompile(`(?i)no sessions[^.]*\b0\b|\b0\b[^.]*no sessions`).MatchString(c) {
		p = append(p, "the comment on the tmux check does not say that a reachable server with no sessions returns 0: "+strconv.Quote(c))
	}
	if !regexp.MustCompile(`(?i)\b1\b[^.]*(fail|connect|any other)`).MatchString(c) {
		p = append(p, "the comment on the tmux check does not say that 1 is any failure to connect, which does not prove the server is gone: "+strconv.Quote(c))
	}
	return p
}

func TestSecops1TmuxCheckCommentSaysWhatTheStatusMeans(t *testing.T) {
	t.Parallel()
	for _, p := range secops1TmuxCommentProblems(secops1Read(t, "scripts", "secops1-transcript.sh")) {
		t.Error(p)
	}
}

func TestSecops1TmuxCommentReaderReadsWhatItClaims(t *testing.T) {
	t.Parallel()
	check := "bounded 10 t -L x list-sessions >/dev/null 2>&1 || tmux_rc=$?\n"
	for _, c := range []struct {
		name string
		text string
		bad  bool
	}{
		{"a comment that names 0 and 1", "# A reachable server with no sessions returns 0; 1 is any failure to connect,\n# so it does not prove the server is gone.\n" + check, false},
		{"the old comment", "# 1: the server has no sessions or is gone, and nothing more is done.\n" + check, true},
		{"no comment", check, true},
		{"no check", "echo hi\n", true},
	} {
		if got := secops1TmuxCommentProblems(c.text); (len(got) > 0) != c.bad {
			t.Errorf("%s: problems %q, bad = %v", c.name, got, c.bad)
		}
	}
}

// When the daemon does not stop on `marvel stop --teardown`, cleanup sends TERM,
// waits with a bound, sends KILL, and confirms the daemon is gone. The stand-in
// daemon records the TERM it gets and ignores it, so only KILL ends it. It
// lives for 55 s, well past the 30 s the cleanup may take (its 15 s wait for
// marvel stop plus a short bounded wait after TERM), so a cleanup that waits for
// the daemon with no bound and never sends KILL runs out the clock and fails.
func TestSecops1CleanupEndsADaemonThatIgnoresTerm(t *testing.T) {
	t.Parallel()
	text := secops1Read(t, "scripts", "secops1-transcript.sh")
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	body := secops1Function(t, text, "cleanup") + "\n" + secops1Function(t, text, "daemon_alive")
	if err := os.WriteFile(lib, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	pidfile, termlog := filepath.Join(dir, "pid"), filepath.Join(dir, "term")
	script := `scratch=$1; daemon_pid=""; tmux_server=""
report() { :; }
bounded() { return 0; }
. "$2"
bash -c 'trap "echo term >>\"$TERMLOG\"" TERM; end=$((SECONDS + 55)); while ((SECONDS < end)); do sleep 1 & wait $!; done; : >"$RANOUT"' >/dev/null 2>&1 &
daemon_pid=$!
echo "$daemon_pid" >"$PIDFILE"
(exit 0)
cleanup`
	// This limit only ends a stuck run. What says the wait was bounded is that
	// cleanup returned while the daemon still had life left; load would have to
	// hold cleanup for most of the daemon's 55 s to blur that.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ranOut := filepath.Join(dir, "ranout")
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", dir, lib)
	cmd.Env = append(os.Environ(), "PIDFILE="+pidfile, "TERMLOG="+termlog, "RANOUT="+ranOut)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if _, statErr := os.Stat(ranOut); statErr == nil {
		t.Errorf("cleanup-daemon-bound: cleanup waited until a daemon that ignores TERM ended by itself: it wants a bounded wait after TERM and then KILL; output %q", out)
	}
	if err == nil {
		t.Errorf("cleanup-daemon-exit: a daemon that did not stop on its own fails the run; output %q", out)
	}
	raw, _ := os.ReadFile(pidfile)
	pid, perr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if perr != nil {
		t.Fatalf("the stand-in daemon wrote no pid: %v", perr)
	}
	if _, err := os.Stat(termlog); err != nil {
		t.Errorf("cleanup-daemon-term: cleanup sent no TERM first (the stand-in records the TERM it gets); output %q", out)
	}
	gone := false
	for i := 0; i < 20 && !gone; i++ {
		if syscall.Kill(pid, 0) != nil {
			gone = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !gone {
		t.Errorf("cleanup-daemon-kill: the daemon (pid %d) ignores TERM and is still running after cleanup, which must follow TERM and a bounded wait with KILL; output %q", pid, out)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// shown_driver prints its line from the arguments it runs, like shown, and is
// read by the same checks: the line is "$ scripts/secops-reel.sh <arguments>",
// the call is `bounded "$limit" driver "$@"` with one argument per word, and
// the text "$ scripts/secops-reel.sh" appears once outside comments. The call
// of shown_driver in the script gives the reel number the tape types.
func secops1DriverShownProblems(text string) []string {
	var p []string
	var seen []string
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for range strings.Count(line, "$ scripts/secops-reel.sh") {
			seen = append(seen, "script line "+strconv.Itoa(i+1)+": "+strings.TrimSpace(line))
		}
		if regexp.MustCompile(`\beval\b|\bprintf\b`).MatchString(line) && !strings.Contains(line, "printf '%s\\n'") {
			p = append(p, "script line "+strconv.Itoa(i+1)+" uses eval or printf, which can print a line no call ran: "+strings.TrimSpace(line))
		}
	}
	if len(seen) != 1 {
		p = append(p, "the text \"$ scripts/secops-reel.sh\" appears "+strconv.Itoa(len(seen))+" times outside comments, want once, in shown_driver: "+strings.Join(seen, "; "))
	}
	start := strings.Index("\n"+text, "\nshown_driver() {")
	if start < 0 {
		return append(p, "the script has no shown_driver helper")
	}
	rest := ("\n" + text)[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		return append(p, "the shown_driver helper has no closing brace")
	}
	body := rest[:end]
	if !regexp.MustCompile(`(?m)^\s*echo "\\\$ scripts/secops-reel\.sh \$[*@]"\s*$`).MatchString(body) {
		p = append(p, `shown_driver does not print exactly "$ scripts/secops-reel.sh $*"`)
	}
	calls := regexp.MustCompile(`(?m)^\s*bounded\s.*$`).FindAllString(body, -1)
	if len(calls) != 1 || !regexp.MustCompile(`^\s*bounded\s+"\$limit"\s+driver\s+"\$@"\s*$`).MatchString(calls[0]) {
		p = append(p, `shown_driver must run exactly one call, bounded "$limit" driver "$@", and it runs: `+strings.Join(calls, "; "))
	}
	if regexp.MustCompile(`(?m)^\s*((builtin|command)\s+)?set(\s|$)`).MatchString(body) {
		p = append(p, "shown_driver rewrites its arguments with set")
	}
	if n := len(regexp.MustCompile(`(?m)^\s*shift\b`).FindAllString(body, -1)); n != 1 {
		p = append(p, "shown_driver must shift once, to take its limit, and it shifts "+strconv.Itoa(n)+" times")
	}
	return p
}

func TestSecops1ScriptShowsTheDriverArgvThatRan(t *testing.T) {
	t.Parallel()
	text := secops1Read(t, "scripts", "secops1-transcript.sh")
	for _, p := range secops1DriverShownProblems(text) {
		t.Error(p)
	}
	// The reel the script runs is the reel the tape types.
	m := regexp.MustCompile(`(?m)^\s*shown_driver\s+\d+\s+(\S+)`).FindStringSubmatch(text)
	if m == nil {
		t.Error("the script never calls shown_driver, so the transcript cannot show the driver")
		return
	}
	if want := strings.TrimPrefix(secops1Typed[1], "scripts/secops-reel.sh "); m[1] != want {
		t.Errorf("the script runs the driver with %q, and the tape types the reel %q", m[1], want)
	}
}

// The shown_driver helper runs with a stand-in bounded, so each argument and the
// printed line are compared and not only the text.
func TestSecops1ShownDriverPassesEachArgumentOnItsOwn(t *testing.T) {
	t.Parallel()
	fn := secops1Function(t, secops1Read(t, "scripts", "secops1-transcript.sh"), "shown_driver")
	dir := t.TempDir()
	lib := filepath.Join(dir, "shown.sh")
	if err := os.WriteFile(lib, []byte(fn), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"1"}, {"2", "an argument with spaces"}} {
		cmd := exec.Command("bash", append([]string{"-c", `bounded() { shift; printf '%s\n' "$@" >&2; }; . "$1"; shift; shown_driver 30 "$@"`, "x", lib}, args...)...)
		cmd.WaitDelay = 2 * time.Second
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("shown_driver %q: %v\n%s", args, err, stderr.String())
		}
		if got, want := strings.TrimSpace(stdout.String()), "$ scripts/secops-reel.sh "+strings.Join(args, " "); got != want {
			t.Errorf("shown_driver %q printed %q, want %q", args, got, want)
		}
		if got, want := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n"), append([]string{"driver"}, args...); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("shown_driver %q ran %q, want %q", args, got, want)
		}
	}
}

func TestSecops1DriverShownReaderReadsWhatItClaims(t *testing.T) {
	t.Parallel()
	good := "shown_driver() {\n  local limit=$1\n  shift\n  echo \"\\$ scripts/secops-reel.sh $*\"\n  bounded \"$limit\" driver \"$@\"\n}\nshown_driver 120 1\n"
	for _, c := range []struct {
		name string
		text string
		bad  bool
	}{
		{"a helper that prints the argv it runs", good, false},
		{"a forged driver line", good + "echo '$ scripts/secops-reel.sh 2'\n", true},
		{"a printf of a driver line", good + "printf '%s\\n' \"$(echo x)\"; printf '$ scripts/secops-reel.sh 2\\n'\n", true},
		{"an eval", good + "eval \"$line\"\n", true},
		{"a helper that rewrites its arguments", strings.Replace(good, "  bounded", "  set -- 2\n  bounded", 1), true},
		{"a helper that shifts twice", strings.Replace(good, "  shift\n", "  shift\n  shift\n", 1), true},
		{"a helper that shifts after the echo", strings.Replace(good, "\n  bounded", "\n  shift\n  bounded", 1), true},
		{"a helper that runs another command", strings.Replace(good, "driver \"$@\"", "driver 2", 1), true},
		{"no helper", "bounded 120 driver 1\n", true},
	} {
		if got := secops1DriverShownProblems(c.text); (len(got) > 0) != c.bad {
			t.Errorf("%s: problems %q, bad = %v", c.name, got, c.bad)
		}
	}
}

// secops1AllTyped returns every line the tape types, hidden or shown, in order.
func secops1AllTyped(tape string) []string {
	var out []string
	re := regexp.MustCompile("^Type(?:@\\S+)? (?:`(.*)`|\"(.*)\") Enter$")
	for _, line := range strings.Split(tape, "\n") {
		if m := re.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			out = append(out, m[1]+m[2])
		}
	}
	return out
}

// secops1TapeCleanup returns the name and the definition line of the shell
// function the tape's hidden setup defines for its cleanup.
func secops1TapeCleanup(t *testing.T) (name, def string, typed []string) {
	t.Helper()
	typed = secops1AllTyped(secops1Read(t, "docs", "media", "secops1.tape"))
	re := regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\(\) \{.*\}$`)
	for _, l := range typed {
		if m := re.FindStringSubmatch(l); m != nil {
			return m[1], l, typed
		}
	}
	t.Fatal("secops1.tape types no one-line shell function for its cleanup, so a failed setup leaves the daemon running")
	return "", "", nil
}

func secops1IndexOf(lines []string, sub string) int {
	for i, l := range lines {
		if strings.Contains(l, sub) {
			return i
		}
	}
	return -1
}

// The cleanup is installed as an EXIT trap before the first line that starts the
// daemon, so the exit 1 after a daemon that never answers still ends it. The
// shell that holds the trap must survive until the end: `exec tmux` replaces it.
func TestSecops1TapeInstallsItsCleanupBeforeTheDaemonStarts(t *testing.T) {
	t.Parallel()
	name, _, typed := secops1TapeCleanup(t)
	def := secops1IndexOf(typed, name+"() {")
	trap := -1
	for i, l := range typed {
		if regexp.MustCompile(`^trap '?` + regexp.QuoteMeta(name) + `'? EXIT$`).MatchString(strings.TrimSpace(l)) {
			trap = i
		}
	}
	start := secops1IndexOf(typed, "marvel daemon")
	if trap < 0 {
		t.Fatalf("secops1.tape never types `trap %s EXIT`, so an exit 1 in the setup leaves the daemon running", name)
	}
	if start < 0 || def > trap || trap > start {
		t.Errorf("the tape must define %s (line %d), trap it on EXIT (line %d) and only then start the daemon (line %d)", name, def, trap, start)
	}
	for _, l := range typed {
		if strings.HasPrefix(strings.TrimSpace(l), "exec ") {
			t.Errorf("the tape types %q: exec replaces the shell that holds the EXIT trap, so the cleanup never runs", l)
		}
	}
}

// TAPE_DAEMON_PID is set from $! on the line after the daemon starts, before
// the wait loop whose exit 1 the cleanup must cover, and the cleanup reads it.
func TestSecops1TapeRecordsTheDaemonPidAtOnce(t *testing.T) {
	t.Parallel()
	name, def, typed := secops1TapeCleanup(t)
	start, pid, wait := secops1IndexOf(typed, "marvel daemon"), secops1IndexOf(typed, "TAPE_DAEMON_PID=$!"), secops1IndexOf(typed, "marvel reap")
	if start < 0 || pid != start+1 || wait < pid {
		t.Errorf("TAPE_DAEMON_PID=$! must be typed on the line right after the daemon starts (line %d) and before the wait loop (line %d); it is on line %d", start, wait, pid)
	}
	if !strings.Contains(def, "TAPE_DAEMON_PID") {
		t.Errorf("%s never reads TAPE_DAEMON_PID, so the daemon it did not stop stays running", name)
	}
}

// The last step of the tape runs the cleanup in the shell that holds the trap,
// after tmux has ended, and prints a marker that the typed text does not
// spell, so a failed cleanup leaves the Wait to time out and fails the render.
func TestSecops1TapeChecksItsTeardown(t *testing.T) {
	t.Parallel()
	name, _, typed := secops1TapeCleanup(t)
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	i := strings.LastIndex(tape, "\nHide\n")
	if i < 0 {
		t.Fatal("secops1.tape has no hidden teardown")
	}
	tail := tape[i:]
	re := regexp.MustCompile(`(?m)^Wait\+Screen(?:@\S+)? /(.+)/\s*$`)
	m := re.FindStringSubmatch(tail)
	if m == nil {
		t.Fatal("the hidden teardown of secops1.tape ends with no Wait+Screen on a marker, so a failed cleanup is not noticed")
	}
	for _, l := range typed {
		if strings.Contains(l, m[1]) {
			t.Errorf("the typed line %q spells the marker %q the teardown waits for, so the wait is met by the typed text", l, m[1])
		}
	}
	teardown := regexp.MustCompile(`(?m)^Type "` + regexp.QuoteMeta(name) + ` && echo \S*\$\(\(.*\)\)\S*" Enter$`)
	if !teardown.MatchString(tail) {
		t.Errorf("the hidden teardown never types `%s && echo <marker built by arithmetic>`", name)
	}
	if d, s := strings.Index(tail, "tmux -L reel kill-server"), strings.Index(tail, name+" &&"); d < 0 || s < d {
		t.Error("the cleanup runs before the pane's tmux server is ended; the pane's kill-server returns the outer shell, and the cleanup then runs there")
	}
}

// runTapeCleanup runs the tape's cleanup function under stand-in marvel and tmux
// commands. daemon is none, term (a process that ends on TERM) or stubborn (one
// that records TERM and ignores it). The list-sessions of the stand-in tmux
// returns finalRC with finalMsg on stderr, or hangs when hang is set.
//
// Round 3 adds marvel's own tmux server, named by `marvel config tmux-server`
// (the stand-in prints mrvl-x), which the cleanup must also show gone by the same
// rule: msRC and msMsg are its final answer when msCustom is set, and a clean
// no-server answer on its physical path otherwise. daemon "stops" is a process
// that the stand-in `marvel stop --teardown` ends, which is the case a run that
// went right takes. stopRC is the status of that stop.
type tapeRun struct {
	daemon, finalRC, finalMsg string
	hang, twice               bool
	msCustom                  bool
	msRC, msMsg, stopRC       string
	// configFail makes `marvel config tmux-server` exit 1 with no output. The
	// hang fields make one call ignore TERM and hang for 100 s: the config read,
	// the stop, marvel's list-sessions, and kill-server on any server.
	configFail, hangConfig, hangStop, hangMsList, hangKill bool
}

type tapeResult struct {
	rc, rc2 int
	// ranOut is set when the cleanup returned only after a hung stand-in had
	// ended by itself, so nothing had bounded the wait for it.
	ranOut bool
	out    string
	calls  string
	gone   bool
}

func onOff(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func runTapeCleanup(t *testing.T, in tapeRun) (res tapeResult) {
	t.Helper()
	daemon, finalRC, finalMsg, hang := in.daemon, in.finalRC, in.finalMsg, in.hang
	name, def, _ := secops1TapeCleanup(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(filepath.Join(real, "t", "tmux-"+strconv.Itoa(os.Getuid())), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	phys, err := filepath.EvalSymlinks(filepath.Join(real, "t", "tmux-"+strconv.Itoa(os.Getuid())))
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(phys, "reel")
	msSock := filepath.Join(phys, "mrvl-x")
	stubs := filepath.Join(dir, "stubs")
	if err := os.MkdirAll(stubs, 0o755); err != nil {
		t.Fatal(err)
	}
	callsFile := filepath.Join(dir, "calls")
	write := func(file, body string) {
		if err := os.WriteFile(filepath.Join(stubs, file), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("marvel", `#!/bin/bash
echo "marvel $*" >>"$CALLS"
hang() { trap '' TERM; end=$((SECONDS + 100)); while ((SECONDS < end)); do sleep 1 & wait $!; done; : >"$RANOUT"; }
case "$*" in
*config*tmux-server*)
  if [[ "$CONFIG_HANG" == 1 ]]; then hang; fi
  if [[ "$CONFIG_FAIL" == 1 ]]; then exit 1; fi
  echo mrvl-x; exit 0 ;;
*stop*--teardown*)
  if [[ "$STOP_HANG" == 1 ]]; then hang; fi
  if [[ "$STOP_KILLS" == 1 && -n "${TAPE_DAEMON_PID:-}" ]]; then kill "$TAPE_DAEMON_PID" 2>/dev/null; fi
  exit "${STOP_RC:-0}" ;;
esac
exit 0
`)
	write("tmux", `#!/bin/bash
echo "tmux $*" >>"$CALLS"
hang() { trap '' TERM; end=$((SECONDS + 100)); while ((SECONDS < end)); do sleep 1 & wait $!; done; : >"$RANOUT"; }
case "$*" in
*kill-server*)
  if [[ "$HANG_KILL" == 1 ]]; then hang; fi
  exit 0 ;;
*mrvl-x*list-sessions*)
  if [[ "$MS_HANG" == 1 ]]; then hang; fi
  if [[ -n "$MS_MSG" ]]; then echo "$MS_MSG" >&2; fi
  exit "$MS_RC" ;;
*list-sessions*)
  if [[ "$TMUX_HANG" == 1 ]]; then trap '' TERM; end=$((SECONDS + 50)); while ((SECONDS < end)); do sleep 1 & wait $!; done; : >"$RANOUT"; fi
  if [[ -n "$FINAL_MSG" ]]; then echo "$FINAL_MSG" >&2; fi
  exit "$FINAL_RC" ;;
esac
exit 0
`)
	msRC, msMsg := in.msRC, in.msMsg
	if !in.msCustom {
		msRC, msMsg = "1", "no server running on <mssock>"
	}
	msMsg = strings.ReplaceAll(msMsg, "<mssock>", msSock)
	stopRC := in.stopRC
	if stopRC == "" {
		stopRC = "0"
	}
	termlog := filepath.Join(dir, "term")
	script := `export PATH="$STUBS:/usr/bin:/bin"; export TAPE_SCRATCH="$1" TMUX_TMPDIR="$1/t"
eval "$DEF"
case "$DAEMON" in
term|stops) sleep 30 & export TAPE_DAEMON_PID=$! ;;
stubborn) bash -c 'trap "echo term >>\"$TERMLOG\"" TERM; end=$((SECONDS + 50)); while ((SECONDS < end)); do sleep 1 & wait $!; done; : >"$RANOUT"' >/dev/null 2>&1 &
  export TAPE_DAEMON_PID=$! ;;
esac
` + name + `
echo "rc=$?"
if [[ -e "$RANOUT" ]]; then echo stand-in-ran-out; fi
# A process KILL ended can read as running until it is reaped, so a state of Z is gone.
if [[ -n "${TAPE_DAEMON_PID:-}" ]]; then st=$(ps -o stat= -p "$TAPE_DAEMON_PID" 2>/dev/null | tr -d ' '); if [[ -z "$st" || "$st" == Z* ]]; then echo daemon-gone; else echo daemon-alive "$st"; fi; fi
if [[ "$TWICE" == 1 ]]; then ` + name + `; echo "rc2=$?"; fi`
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", link)
	finalMsg = strings.ReplaceAll(finalMsg, "<sock>", sock)
	cmd.Env = append(os.Environ(), "STUBS="+stubs, "CALLS="+callsFile, "RANOUT="+filepath.Join(dir, "ranout"), "DEF="+def, "DAEMON="+daemon, "TERMLOG="+termlog,
		"FINAL_RC="+finalRC, "FINAL_MSG="+finalMsg, "TMUX_HANG="+map[bool]string{true: "1", false: "0"}[hang], "TWICE="+map[bool]string{true: "1", false: "0"}[in.twice],
		"MS_RC="+msRC, "MS_MSG="+msMsg, "STOP_RC="+stopRC, "STOP_KILLS="+map[bool]string{true: "1", false: "0"}[daemon == "stops"],
		"CONFIG_FAIL="+onOff(in.configFail), "CONFIG_HANG="+onOff(in.hangConfig), "STOP_HANG="+onOff(in.hangStop), "MS_HANG="+onOff(in.hangMsList), "HANG_KILL="+onOff(in.hangKill))
	cmd.WaitDelay = 2 * time.Second
	b, _ := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Errorf("tape-cleanup-timeout: the cleanup did not end within 3 min; output %q", b)
	}
	out := strings.ReplaceAll(string(b), dir, "<scratch>")
	m := regexp.MustCompile(`\brc=(\d+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("tape-cleanup: the cleanup function did not return to its caller; output %q", out)
	}
	rc, _ := strconv.Atoi(m[1])
	rc2 := -1
	if m2 := regexp.MustCompile(`\brc2=(\d+)`).FindStringSubmatch(out); m2 != nil {
		rc2, _ = strconv.Atoi(m2[1])
	}
	raw, _ := os.ReadFile(callsFile)
	if daemon == "stubborn" {
		if _, err := os.Stat(termlog); err != nil {
			t.Errorf("tape-cleanup-term: the cleanup sent no TERM to a daemon that did not stop (the stand-in records the TERM it gets); output %q", out)
		}
	}
	return tapeResult{rc: rc, rc2: rc2, ranOut: strings.Contains(out, "stand-in-ran-out"), out: out, calls: string(raw), gone: strings.Contains(out, "daemon-gone")}
}

func TestSecops1TapeCleanupProvesTheTmuxServerIsGone(t *testing.T) {
	t.Parallel()
	t.Run("the no-server answer on this run's path", func(t *testing.T) {
		t.Parallel()
		r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>"})
		rc, out, calls := r.rc, r.out, r.calls
		if rc != 0 || !strings.Contains(calls, "kill-server") || !strings.Contains(calls, "stop --teardown") {
			t.Errorf("tape-cleanup-gone: want status 0 after stop --teardown and kill-server, got %d, %q, calls %q", rc, out, calls)
		}
	})
	t.Run("the missing-file answer on this run's path", func(t *testing.T) {
		t.Parallel()
		r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "error connecting to <sock> (No such file or directory)"})
		rc, out := r.rc, r.out
		if rc != 0 {
			t.Errorf("tape-cleanup-enoent: tmux prints this when the socket file is absent, which proves the server is gone; want status 0, got %d, %q", rc, out)
		}
	})
	for _, c := range []struct{ name, rc, msg, want string }{
		{"the no-server answer on a different path", "1", "no server running on /somewhere/else/tmux-0/reel", "/somewhere/else"},
		{"an error connecting", "1", "error connecting to <sock> (Permission denied)", "Permission denied"},
		{"a status of 0, a server still answering", "0", "", ""},
		{"a status of 1 with no message", "1", "", ""},
		{"another status", "126", "", ""},
	} {
		t.Run("the final check says "+c.name, func(t *testing.T) {
			t.Parallel()
			r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: c.rc, finalMsg: c.msg})
			rc, out, calls := r.rc, r.out, r.calls
			if rc == 0 {
				t.Errorf("tape-cleanup-%s: want a non-zero status, got 0, %q", c.rc, out)
			}
			if !strings.Contains(calls, "kill-server") {
				t.Errorf("tape-cleanup-kill: want a kill-server call; calls %q", calls)
			}
			if c.want != "" && !strings.Contains(out, c.want) {
				t.Errorf("tape-cleanup-stderr: the failure must print the stderr it read (%q); output %q", c.want, out)
			}
		})
	}
}

func TestSecops1TapeCleanupEndsADaemonThatIgnoresTerm(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "stubborn", finalRC: "1", finalMsg: "no server running on <sock>"})
	if r.rc == 0 {
		t.Errorf("tape-cleanup-fallback-rc: the daemon did not stop on its own and was ended by KILL, which keeps the failed status; got 0, output %q", r.out)
	}
	if !r.gone {
		t.Errorf("tape-cleanup-kill: the daemon ignores TERM and is still running after the cleanup, which must follow TERM and a bounded wait with KILL and confirm it is gone; output %q", r.out)
	}
	// The stand-in lives for 50 s, so a cleanup that waits for it with no bound
	// and never sends KILL returns only once it has run out.
	if r.ranOut {
		t.Errorf("tape-cleanup-daemon-bound: the cleanup waited until a daemon that ignores TERM ended by itself: it wants a bounded wait after TERM and then KILL; output %q", r.out)
	}
}

func TestSecops1TapeCleanupBeforeAnyDaemonExists(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "none", finalRC: "1", finalMsg: "error connecting to <sock> (No such file or directory)"})
	rc, out := r.rc, r.out
	if rc != 0 || strings.Contains(out, "usage") || strings.Contains(out, "kill:") {
		t.Errorf("tape-cleanup-nodaemon: with no daemon started, the cleanup has nothing to end and must return 0 without a stray kill; got %d, %q", rc, out)
	}
}

// The final answer the stand-in gives is the clean pair, status 1 with the
// no-server text, but it gives it after 50 s. A cleanup that waits for it with
// no bound returns 0 once it has, and one with a bound ends the check itself,
// cannot tell the server is gone, and fails. The cleanup must return before the
// stand-in answers.
func TestSecops1TapeCleanupBoundsATmuxThatHangs(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>", hang: true})
	if r.rc == 0 {
		t.Errorf("tape-cleanup-hang: a tmux check that did not answer within its bound is not proof the server is gone, so the cleanup must fail; got status 0, %q", r.out)
	}
	if r.ranOut {
		t.Errorf("tape-cleanup-bound: the cleanup waited for a tmux that hangs until it answered by itself: the cleanup must end the check with its own bound; output %q", r.out)
	}
}

// The cleanup clears its own EXIT trap when it starts, so the trap does not run
// it a second time after the teardown has called it. The function is still
// idempotent: called twice by hand, with TAPE_DAEMON_PID naming a process that
// is gone the second time, it ends with status 0 both times.
func TestSecops1TapeCleanupIsIdempotent(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>", twice: true})
	if r.rc != 0 || r.rc2 != 0 {
		t.Errorf("tape-cleanup-twice: want status 0 from the first call and 0 from the second call, got %d and %d; output %q", r.rc, r.rc2, r.out)
	}
}

// secopsOldReelGlob matches the glob spellings of the dashed names: the design
// and the plan still carry docs/media/secops-* and secops-*.tape.
var secopsOldReelGlob = regexp.MustCompile(`docs/media/secops-|secops-\*\.(?:tape|txt)|scripts/secops-<n>`)

func TestSecopsOldNameGlobReaderReadsWhatItClaims(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text string
		bad  bool
	}{
		{"`docs/media/secops-*`", true},
		{"each `docs/media/secops-*.tape` that exists", true},
		{"`docs/media/secops[0-9].tape`", false},
		{"`scripts/secops-*` helpers", false},
		{"scripts/secops-reel.sh and scripts/secops-seat.sh", false},
	} {
		if got := secopsOldReelGlob.MatchString(c.text); got != c.bad {
			t.Errorf("%q: matched = %v, want %v", c.text, got, c.bad)
		}
	}
}

// The design's file inventory and the plan's rows name the reel files by their
// secopsN names, in the glob spelling too.
func TestSecopsDocsCarryNoOldNameGlob(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"secops-demo-reels.md", "secops-demo-reels-plan.md"} {
		for i, line := range strings.Split(secops1Read(t, "docs", "design", name), "\n") {
			if m := secopsOldReelGlob.FindString(line); m != "" {
				t.Errorf("docs/design/%s line %d still spells a reel file the old way (%q): the names are docs/media/secopsN.tape, docs/media/secopsN.txt and scripts/secopsN-transcript.sh", name, i+1, m)
			}
		}
	}
}

func TestSecopsDesignFileInventoryNamesReel1(t *testing.T) {
	t.Parallel()
	text := secops1Read(t, "docs", "design", "secops-demo-reels.md")
	_, files, ok := strings.Cut(text, "\n## Files\n")
	if !ok {
		t.Fatal("docs/design/secops-demo-reels.md has no Files section")
	}
	files, _, _ = strings.Cut(files, "\n## ")
	for _, want := range []string{"docs/media/secops1.tape", "docs/media/secops1.txt", "scripts/secops1-transcript.sh"} {
		if !strings.Contains(files, want) {
			t.Errorf("the Files section of the design does not name %s", want)
		}
	}
}
