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

// Round 3 of reel 1 (review of marvel#1811, second and third passes). The tape's
// cleanup keeps a failed status whenever the daemon had to be signalled, shows
// marvel's own tmux server gone by the round 6 rule as well as the reel's, and
// fails the run when `marvel stop --teardown` fails. Every wait in the tape has
// a bound: the wait for the daemon to answer, and the two teardown commands that
// the pane typed, which are now run only by the cleanup, in the outer shell,
// after the pane detaches.

// A daemon that did not stop on `marvel stop --teardown` and was ended by TERM
// leaves the run failed, as the transcript script and the hero cleanup do. The
// stand-in ends on TERM, so it is the fallback at its mildest.
func TestSecops1TapeCleanupKeepsFailureWhenTermEndsTheDaemon(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "term", finalRC: "1", finalMsg: "no server running on <sock>"})
	if r.rc == 0 {
		t.Errorf("tape-cleanup-term-rc: the daemon did not stop on its own and TERM ended it, which keeps the failed status; got 0, output %q", r.out)
	}
	if !r.gone {
		t.Errorf("tape-cleanup-term-gone: TERM ended the daemon, so it must read as gone; output %q", r.out)
	}
}

// marvel's own tmux server holds the seats, and the tape's `-L reel` server is a
// different one. The cleanup names marvel's with `marvel config tmux-server` and
// shows it gone by the same rule: a bounded list-sessions, status 1, and exactly
// "no server running on <P>" or "error connecting to <P> (No such file or
// directory)" for the physical path.
func TestSecops1TapeCleanupProvesMarvelsOwnTmuxServerIsGone(t *testing.T) {
	t.Parallel()
	t.Run("the no-server answer on its path", func(t *testing.T) {
		t.Parallel()
		r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>"})
		if r.rc != 0 || !strings.Contains(r.calls, "-L mrvl-x list-sessions") {
			t.Errorf("tape-cleanup-ms-gone: want status 0 after a list-sessions of marvel's server (mrvl-x), got %d, %q, calls %q", r.rc, r.out, r.calls)
		}
	})
	t.Run("the missing-file answer on its path", func(t *testing.T) {
		t.Parallel()
		r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>", msCustom: true, msRC: "1", msMsg: "error connecting to <mssock> (No such file or directory)"})
		if r.rc != 0 {
			t.Errorf("tape-cleanup-ms-enoent: want status 0, got %d, %q", r.rc, r.out)
		}
	})
	for _, c := range []struct{ name, rc, msg, want string }{
		{"a status of 0, a server still answering", "0", "", ""},
		{"a status of 1 with no message", "1", "", ""},
		{"the no-server answer on a different path", "1", "no server running on /somewhere/else/tmux-0/mrvl-x", "/somewhere/else"},
		{"an error connecting", "1", "error connecting to <mssock> (Permission denied)", "Permission denied"},
		{"another status", "126", "", ""},
	} {
		t.Run("marvel's server answers "+c.name, func(t *testing.T) {
			t.Parallel()
			r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>", msCustom: true, msRC: c.rc, msMsg: c.msg})
			if r.rc == 0 {
				t.Errorf("tape-cleanup-ms-%s: marvel's tmux server is not shown gone, want a non-zero status, got 0, %q", c.rc, r.out)
			}
			if c.want != "" && !strings.Contains(r.out, c.want) {
				t.Errorf("tape-cleanup-ms-stderr: the failure must print the stderr it read (%q); output %q", c.want, r.out)
			}
		})
	}
}

// A `marvel stop --teardown` that fails fails the run, even when the daemon then
// went away and both tmux servers read as gone.
func TestSecops1TapeCleanupFailsWhenStopFails(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>", stopRC: "1"})
	if r.rc == 0 {
		t.Errorf("tape-cleanup-stop-rc: marvel stop --teardown returned 1, so the run must fail; got 0, output %q", r.out)
	}
	if !regexp.MustCompile(`(?i)stop.*(fail|status|did not)|(fail|did not).*stop`).MatchString(r.out) {
		t.Errorf("tape-cleanup-stop-message: the failure must say that stop --teardown failed; output %q", r.out)
	}
}

// The line that waits for the daemon to answer runs marvel reap in a loop. Each
// call and the loop have a bound, so a daemon whose socket accepts and never
// answers ends the line in time with its own message and a failed status, and
// the EXIT trap then runs the cleanup. The stand-in reap ignores TERM and hangs
// for 100 s.
func TestSecops1TapeReapLoopIsBounded(t *testing.T) {
	t.Parallel()
	_, _, typed := secops1TapeCleanup(t)
	i := secops1IndexOf(typed, "marvel reap")
	if i < 0 {
		t.Fatal("secops1.tape types no wait loop on marvel reap")
	}
	line := typed[i]
	dir := t.TempDir()
	stub := dir + "/marvel"
	body := `#!/bin/bash
case "$*" in
reap*) if [[ "$REAP_HANG" == 1 ]]; then trap '' TERM; end=$((SECONDS + 100)); while ((SECONDS < end)); do sleep 1 & wait $!; done; fi
  n=$(cat "$COUNT" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$COUNT"
  if ((n < 3)); then exit 1; fi
  exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(stub, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(hang string) (code int, out string, took time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-c", line+"; echo reached", "x")
		cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin", "REAP_HANG="+hang, "COUNT="+dir+"/count"+hang)
		cmd.WaitDelay = 2 * time.Second
		began := time.Now()
		b, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return code, string(b), time.Since(began)
	}
	code, out, _ := run("0")
	if code != 0 || !strings.Contains(out, "reached") {
		t.Errorf("reap-loop-control: a daemon that answers on the third call must let the line go on, got %d, %q", code, out)
	}
	code, out, took := run("1")
	if took > 40*time.Second {
		t.Errorf("reap-loop-bound: a reap that never answers held the line for %s, want under 40 s: each call and the loop need their own bound; output %q", took.Round(time.Second), out)
	}
	if code != 1 || strings.Contains(out, "reached") || !strings.Contains(out, "daemon never answered") {
		t.Errorf("reap-loop-fail: a daemon that never answers ends the line with exit 1 and its own message, got %d, %q", code, out)
	}
}

// The pane's two teardown commands were typed with no bound and followed by a
// fixed sleep. The pane now detaches with Ctrl+B and d, and the cleanup, which
// bounds each of its calls, ends marvel and both tmux servers from the outer
// shell, so the hidden teardown types neither command.
func TestSecops1TapeTeardownTypesNoUnboundedCommand(t *testing.T) {
	t.Parallel()
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	i := strings.LastIndex(tape, "\nHide\n")
	if i < 0 {
		t.Fatal("secops1.tape has no hidden teardown")
	}
	tail := tape[i:]
	for _, bad := range []string{`Type "marvel stop --teardown"`, `Type "tmux -L reel kill-server"`} {
		if strings.Contains(tail, bad) {
			t.Errorf("the hidden teardown still types %s with no bound of its own", bad)
		}
	}
	if !regexp.MustCompile(`(?m)^Ctrl\+B\s*\n(?:Sleep \S+\n)?Type "d"\s*$`).MatchString(tail) {
		t.Error("the hidden teardown does not detach the pane's tmux client with Ctrl+B and d before it runs the cleanup")
	}
}

// The five spellings of a shown line that a reader of the literal "$ marvel"
// cannot see are refused, as #1809 refuses them: an octal escape, a padded octal
// escape, a hex escape, a unicode escape and an ANSI-C string.
func TestSecops1ShownReaderRefusesEachEvasion(t *testing.T) {
	t.Parallel()
	good := "shown() {\n  local limit=$1\n  shift\n  echo \"\\$ marvel $*\"\n  bounded \"$limit\" m \"$@\"\n}\nshown 30 work x\n"
	for name, extra := range map[string]string{
		"an octal escape":        "printf '\\044 marvel work x\\n'\n",
		"a padded octal escape":  "printf '\\0044 marvel work x\\n'\n",
		"a hex escape":           "printf '\\x24 marvel work x\\n'\n",
		"a unicode escape":       "printf '\\u0024 marvel work x\\n'\n",
		"an ANSI-C quoted shown": "echo $'\\x24 marvel work x'\n",
	} {
		if p := secops1ShownProblems(good + extra); len(p) == 0 {
			t.Errorf("%s reads as a clean script", name)
		}
	}
	if p := secops1ShownProblems(good + "# printf '\\044 marvel'\n"); len(p) != 0 {
		t.Errorf("an escape in a comment reads as a problem: %q", p)
	}
}

// runSecops1CleanupKill runs the transcript script's cleanup with stand-in tmux
// calls: the first list-sessions returns 1, kill-server returns killRC, and the
// final list-sessions answers status 1 with finalMsg, where "<sock>" stands for
// this run's physical socket path.
func runSecops1CleanupKill(t *testing.T, killRC, finalMsg string) (code int, out string) {
	t.Helper()
	text := secops1Read(t, "scripts", "secops1-transcript.sh")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(dir, "cleanup.sh")
	if err := os.WriteFile(lib, []byte(secops1Function(t, text, "cleanup")), 0o644); err != nil {
		t.Fatal(err)
	}
	sockDir := filepath.Join(dir, "t", "tmux-"+strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(sockDir, "s1-x")
	script := `scratch=$1; tmux_server=s1-x; daemon_pid=""
daemon_alive() { return 1; }
bounded() { shift
  if [[ "$*" == *list-sessions* ]]; then
    n=$(cat "$scratch/n" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$scratch/n"
    if ((n == 1)); then return 1; fi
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
	cmd.Env = append(os.Environ(), "KILL_RC="+killRC, "FINAL_MSG="+strings.ReplaceAll(finalMsg, "<sock>", sock))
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

// The final probe decides whether the server is gone, and the status of
// kill-server alone does not fail the run. When the probe proves it gone, a
// kill-server that returned 1 (tmux does so when no server is there to end) is
// expected, and the output may not call it a failure. The same wording as the
// hero cleanup (marvel#1809, round 7).
func TestSecops1CleanupDoesNotReportAKillServerThatTheProbeExplains(t *testing.T) {
	t.Parallel()
	code, out := runSecops1CleanupKill(t, "1", "no server running on <sock>")
	if code != 0 || !strings.Contains(out, "clean teardown") {
		t.Errorf("cleanup-kill-exit: kill-server returned 1 and the final probe proved the server gone; want exit 0 and a clean teardown, got %d, %q", code, out)
	}
	if strings.Contains(out, "failed with status") {
		t.Errorf("cleanup-kill-message: the output calls kill-server failed although the final probe proves the server gone; output %q", out)
	}
	code, out = runSecops1CleanupKill(t, "1", "error connecting to <sock> (Permission denied)")
	if code == 0 || strings.Contains(out, "clean teardown") || !strings.Contains(out, "Permission denied") {
		t.Errorf("cleanup-kill-unproven: a probe that does not prove the server gone fails the run and prints what tmux said; got %d, %q", code, out)
	}
}
