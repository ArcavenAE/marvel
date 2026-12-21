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

// Round 7 of the hero transcript script (review of marvel#1809). When the daemon
// outlives `marvel stop --teardown`, cleanup sends TERM, waits with a bound,
// sends KILL, and confirms with a bounded check that the pid is gone, and it
// keeps rc=1. The stand-in daemon records the TERM it gets and ignores it, and lives
// for 55 s, well past the 30 s the cleanup may take (its 15 s wait for stop and
// a short bounded wait after TERM), so a cleanup that waits with no bound and
// never sends KILL runs out the clock and fails.
func TestHeroCleanupEndsADaemonThatIgnoresTerm(t *testing.T) {
	t.Parallel()
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	body := heroFunction(t, text, "cleanup") + "\n" + heroFunction(t, text, "daemon_alive")
	if err := os.WriteFile(lib, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	pidfile, termlog := filepath.Join(dir, "pid"), filepath.Join(dir, "term")
	script := `scratch=$1; daemon_pid=""; tmux_server=""
report() { :; }
bounded() { return 0; }
. "$2"
bash -c 'trap "echo term >>\"$TERMLOG\"" TERM; end=$((SECONDS + 55)); while ((SECONDS < end)); do sleep 1 & wait $!; done' >/dev/null 2>&1 &
daemon_pid=$!
echo "$daemon_pid" >"$PIDFILE"
(exit 0)
cleanup`
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", dir, lib)
	cmd.Env = append(os.Environ(), "PIDFILE="+pidfile, "TERMLOG="+termlog)
	cmd.WaitDelay = 2 * time.Second
	began := time.Now()
	out, err := cmd.CombinedOutput()
	if elapsed := time.Since(began); elapsed > 30*time.Second {
		t.Errorf("cleanup-daemon-bound: cleanup took %s to end a daemon that ignores TERM, want under 30 s: a bounded wait after TERM and then KILL; output %q", elapsed.Round(time.Second), out)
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
	// KILL ended it, so no line may name the pid as still running, survived or
	// outlived: that message belongs to a daemon the confirm found alive.
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, strconv.Itoa(pid)) && regexp.MustCompile(`(?i)still running|survived|outlived`).MatchString(l) {
			t.Errorf("cleanup-daemon-survivor-line: a daemon that KILL ended is named as a survivor: %q", l)
		}
	}
}

// The confirm after KILL is bounded and names a survivor. A daemon_alive that
// answers alive for good stands for a process that outlives KILL (one in an
// uninterruptible state, say). The cleanup must still end within a bound, fail
// the run, and print a line that names the pid that survived. A wait with no
// bound on that pid would hang here.
func TestHeroCleanupNamesADaemonThatSurvivesKill(t *testing.T) {
	t.Parallel()
	text := heroScriptText(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	// kill is shadowed by a function that writes to fd 3, a copy of stderr, so the
	// call's own 2>/dev/null does not hide it. It stands for the signals the
	// cleanup sends, and the survivor line must come after the KILL.
	script := `exec 3>&2
scratch=$1; daemon_pid=999999; tmux_server=""
kill() { echo "SENT kill $*" >&3; }
daemon_alive() { return 0; }
report() { :; }
bounded() { return 0; }
. "$2"
(exit 0)
cleanup`
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", dir, lib)
	cmd.WaitDelay = 2 * time.Second
	began := time.Now()
	out, err := cmd.CombinedOutput()
	if elapsed := time.Since(began); elapsed > 30*time.Second {
		t.Errorf("cleanup-survivor-bound: cleanup took %s with a daemon that outlives KILL, want under 30 s; output %q", elapsed.Round(time.Second), out)
	}
	if err == nil {
		t.Errorf("cleanup-survivor-exit: a daemon that outlives KILL fails the run; output %q", out)
	}
	killAt, namedAt := -1, -1
	lines := strings.Split(string(out), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == "SENT kill -KILL 999999" && killAt < 0 {
			killAt = i
		}
		if strings.Contains(l, "999999") && !strings.HasPrefix(l, "SENT ") && regexp.MustCompile(`(?i)still running|survived|outlived`).MatchString(l) {
			namedAt = i
		}
	}
	if killAt < 0 {
		t.Errorf("cleanup-survivor-kill: the cleanup never sent KILL to pid 999999 (the stand-in prints SENT kill -KILL 999999); output %q", out)
	}
	if namedAt < 0 || namedAt < killAt {
		t.Errorf("cleanup-survivor-message: want a line after the KILL (line %d) that names pid 999999 as still running, found it at line %d; output %q", killAt, namedAt, out)
	}
}

// runHeroCleanupMessages runs cleanup with stand-in tmux calls: the first
// list-sessions returns firstRC, kill-server returns killRC, and the final
// list-sessions answers status 1 with finalMsg, where "<sock>" stands for this
// run's socket path.
func runHeroCleanupMessages(t *testing.T, firstRC, killRC, finalMsg string) (code int, out string) {
	t.Helper()
	text := heroScriptText(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(heroFunction(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	sockDir := filepath.Join(dir, "t", "tmux-"+strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "hero-x")
	script := `scratch=$1; tmux_server=hero-x; daemon_pid=""
daemon_alive() { return 1; }
bounded() { shift
  if [[ "$*" == *list-sessions* ]]; then
    n=$(cat "$scratch/n" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$scratch/n"
    if ((n == 1)); then return "$FIRST_RC"; fi
    echo "$FINAL_MSG" >&2; return 1
  fi
  if [[ "$*" == *kill-server* ]]; then return "$KILL_RC"; fi
  return 0; }
. "$2"
(exit 0)
cleanup`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "x", dir, lib)
	cmd.Env = append(os.Environ(), "FIRST_RC="+firstRC, "KILL_RC="+killRC, "FINAL_MSG="+strings.ReplaceAll(finalMsg, "<sock>", sock))
	cmd.WaitDelay = 2 * time.Second
	b, err := cmd.CombinedOutput()
	if err != nil {
		code = -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	return code, strings.ReplaceAll(string(b), dir, "<scratch>")
}

// A status of 0 from the first check means a reachable server answered, which
// may be one with no sessions, so the message may not say it "still had
// sessions".
func TestHeroCleanupNamesWhatTheFirstStatusOfZeroMeans(t *testing.T) {
	t.Parallel()
	code, out := runHeroCleanupMessages(t, "0", "0", "no server running on <sock>")
	if strings.Contains(out, "still had sessions") {
		t.Errorf("cleanup-status0-message: a status of 0 means the server answered, not that it had sessions; output %q", out)
	}
	if !strings.Contains(out, "status 0") {
		t.Errorf("cleanup-status0-message: the message must name the status 0 it read; output %q", out)
	}
	if code == 0 {
		t.Errorf("cleanup-status0-exit: a server found by the first check still fails the run, got 0; output %q", out)
	}
}

// The final probe decides whether the server is gone, and the status of
// kill-server alone does not fail the run. When the probe proves it gone, a
// kill-server that returned 1 (tmux does so when no server is there to kill) is
// expected, and the output may not call it a failure.
func TestHeroCleanupDoesNotReportAKillServerThatTheProbeExplains(t *testing.T) {
	t.Parallel()
	code, out := runHeroCleanupMessages(t, "1", "1", "no server running on <sock>")
	if code != 0 || !strings.Contains(out, "clean teardown") {
		t.Errorf("cleanup-kill-exit: kill-server returned 1 and the final probe proved the server gone; want exit 0 and a clean teardown, got %d, %q", code, out)
	}
	if strings.Contains(out, "failed with status") {
		t.Errorf("cleanup-kill-message: the output calls kill-server failed although the final probe proves the server gone; output %q", out)
	}
}

// A kill-server that returned 1 is explained only when the final probe proves
// the server gone. When the probe says something else, the run fails and prints
// what tmux said.
func TestHeroCleanupFailsWhenTheProbeDoesNotExplainAKillServerStatus(t *testing.T) {
	t.Parallel()
	code, out := runHeroCleanupMessages(t, "1", "1", "error connecting to <sock> (Permission denied)")
	if code == 0 || strings.Contains(out, "clean teardown") {
		t.Errorf("cleanup-kill-unproven: want a non-zero exit and no clean teardown, got %d, %q", code, out)
	}
	if !strings.Contains(out, "Permission denied") {
		t.Errorf("cleanup-kill-unproven-stderr: the failure must print what tmux said; output %q", out)
	}
}
