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
		k, l := strings.Index(r.calls, "-L mrvl-x kill-server"), strings.LastIndex(r.calls, "-L mrvl-x list-sessions")
		if k < 0 || l < k {
			t.Errorf("tape-cleanup-ms-kill: the round 6 rule runs kill-server on marvel's server (mrvl-x) before the list-sessions that proves it gone; calls %q", r.calls)
		}
		if r.rc != 0 || l < 0 {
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
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	if took > 45*time.Second {
		t.Errorf("reap-loop-bound: a reap that never answers held the line for %s, want under 45 s: each call and the loop need their own bound; output %q", took.Round(time.Second), out)
	}
	if code != 1 || strings.Contains(out, "reached") || !strings.Contains(out, "daemon never answered") {
		t.Errorf("reap-loop-fail: a daemon that never answers ends the line with exit 1 and its own message, got %d, %q", code, out)
	}
}

// The pane's two teardown commands were typed with no bound and followed by a
// fixed sleep. A detach with Ctrl+B and d does not render: after it the VHS
// terminal stops answering as soon as the outer shell runs a marvel or tmux
// command (CI runs 50865121146, 50866771129 and 50867589073 on the bootstrap
// branch). So the pane types its own stop and kill-server again, each as one
// typed line that bounds the call: the call runs in the background, the line
// polls it for a limit, and a call still alive at the limit gets TERM and then
// KILL. The stand-ins ignore TERM and hang for 100 s.
func TestSecops1TapeTeardownTypesEachCallThroughABound(t *testing.T) {
	t.Parallel()
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	i := strings.LastIndex(tape, "\nHide\n")
	if i < 0 {
		t.Fatal("secops1.tape has no hidden teardown")
	}
	tail := tape[i:]
	if regexp.MustCompile(`(?m)^Ctrl\+B`).MatchString(tail) {
		t.Error("the hidden teardown still detaches with Ctrl+B; that stalls the render terminal")
	}
	for _, bad := range []string{`Type "marvel stop --teardown"`, `Type "tmux -L reel kill-server"`} {
		if strings.Contains(tail, bad) {
			t.Errorf("the hidden teardown still types %s with no bound of its own", bad)
		}
	}
	typed := secops1AllTyped(tail)
	find := func(sub string) string {
		for _, l := range typed {
			if strings.Contains(l, sub) {
				return l
			}
		}
		return ""
	}
	stop := find("marvel stop --teardown")
	kill := find("tmux -L reel kill-server")
	for name, re := range map[string]*regexp.Regexp{
		"marvel stop":      regexp.MustCompile(`\bmarvel\s+stop\b`),
		"tmux kill-server": regexp.MustCompile(`\btmux\b.*\bkill-server\b`),
	} {
		count := 0
		for _, l := range typed {
			if re.MatchString(l) {
				count++
			}
		}
		if count != 1 {
			t.Errorf("the hidden teardown types %d lines that call %s, want exactly one, so a second unbounded call cannot ride beside the bounded one", count, name)
		}
	}
	if stop == "" || kill == "" {
		t.Fatalf("the hidden teardown types no stop line (%q) or no kill-server line (%q)", stop, kill)
	}
	if secops1IndexOf(typed, "marvel stop --teardown") > secops1IndexOf(typed, "tmux -L reel kill-server") {
		t.Error("the pane must stop marvel before it ends the tmux server, not after")
	}
	dir := t.TempDir()
	// Each stand-in appends its own name and arguments to the calls file, so a
	// run proves the typed line made exactly one call. HANG=1 ignores TERM, records
	// its pid and hangs for 100 s; SLOW=1 answers after 3 s and writes the done
	// marker just before it exits.
	stand := `#!/bin/bash
echo "$(basename "$0") $*" >>"$CALLS"
if [[ "$HANG" == 1 ]]; then echo $$ >"$PIDFILE"; trap '' TERM; end=$((SECONDS + 100)); while ((SECONDS < end)); do sleep 1 & wait $!; done; fi
if [[ "$SLOW" == 1 ]]; then sleep 3; echo done >"$DONE"; fi
exit 0
`
	for _, name := range []string{"marvel", "tmux"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(stand), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(pid int) bool {
		for range 20 {
			if err := syscall.Kill(pid, 0); err != nil {
				return true
			}
			if b, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output(); err == nil && strings.HasPrefix(strings.TrimSpace(string(b)), "Z") {
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		return false
	}
	for _, c := range []struct{ name, line string }{
		{"marvel stop --teardown", stop},
		{"tmux -L reel kill-server", kill},
	} {
		want := c.name
		run := func(mode string) (out, calls string, took time.Duration, pid int) {
			tag := strings.NewReplacer(" ", "_", "-", "_").Replace(c.name) + mode
			calls = filepath.Join(dir, "calls."+tag)
			done := filepath.Join(dir, "done."+tag)
			pidf := filepath.Join(dir, "pid."+tag)
			tail := "; echo reached"
			if mode == "slow" {
				tail = "; if [[ -f " + done + " ]]; then echo reached-after-done; else echo reached-early; fi"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "bash", "-c", c.line+tail, "x")
			cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin", "CALLS="+calls, "DONE="+done, "PIDFILE="+pidf,
				"HANG="+onOff(mode == "hang"), "SLOW="+onOff(mode == "slow"))
			cmd.WaitDelay = 2 * time.Second
			began := time.Now()
			b, _ := cmd.CombinedOutput()
			took = time.Since(began)
			if raw, err := os.ReadFile(pidf); err == nil {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			}
			rec, _ := os.ReadFile(calls)
			return string(b), strings.TrimSpace(string(rec)), took, pid
		}
		for _, mode := range []string{"fast", "slow", "hang"} {
			out, calls, took, pid := run(mode)
			if calls != want {
				t.Errorf("teardown-call-%s: the typed %s line must make exactly one call %q, recorded %q", mode, c.name, want, calls)
			}
			switch mode {
			case "fast":
				if !strings.Contains(out, "reached") {
					t.Errorf("teardown-control: a %s that answers at once must let the line go on, got %q", c.name, out)
				}
			case "slow":
				if !strings.Contains(out, "reached-after-done") || took < 3*time.Second {
					t.Errorf("teardown-waits: a %s that answers after 3 s must be waited for, so the pane goes on only after its done marker; got %q after %s", c.name, out, took.Round(time.Millisecond))
				}
			case "hang":
				if took > 30*time.Second {
					t.Errorf("teardown-bound: a %s that ignores TERM and hangs held the typed line for %s, want under 30 s; output %q", c.name, took.Round(time.Second), out)
				}
				if !strings.Contains(out, "reached") {
					t.Errorf("teardown-continue: after the bound a hung %s must let the pane go on to its next line, got %q", c.name, out)
				}
				if pid == 0 {
					t.Errorf("teardown-pid: the hung %s stand-in never recorded a pid", c.name)
				} else if !gone(pid) {
					t.Errorf("teardown-gone: the hung %s (pid %d) is still running after the line ended; the bound must end it with KILL", c.name, pid)
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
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

// secops1TranscriptBlockProblems reads the block of the script that writes the
// transcript, from the line `{` that follows "running the reel" to `} >"$out"`.
// A shown line is printed by shown or shown_driver from the arguments of the call
// they run, and the rest of the transcript is the output of those calls and the
// handoff log, so the block may hold four statements and no other: the work call
// through shown, the printf of its output, the driver through shown_driver, and
// cat of the log. A line that sets a variable, echoes or prints another way could
// forge a shown line by a spelling no reader of the literal text sees.
func secops1TranscriptBlockProblems(text string) []string {
	lines := strings.Split(text, "\n")
	start := -1
	for i, l := range lines {
		if strings.Contains(l, "running the reel") {
			start = i
			break
		}
	}
	if start < 0 || start+1 >= len(lines) || strings.TrimSpace(lines[start+1]) != "{" {
		return []string{"the script has no block of the form `{ ... } >\"$out\"` after the line that says it is running the reel"}
	}
	allowed := []*regexp.Regexp{
		regexp.MustCompile(`^work_out=\$\(shown [0-9]+ work [A-Za-z0-9_./-]+ \| sed "[^"]*"\) \|\| die "[^"]*"$`),
		regexp.MustCompile(`^printf '%s\\n' "\$\{work_out//"\$sock"/<scratch-socket>\}"$`),
		regexp.MustCompile(`^shown_driver [0-9]+ [0-9]+ \| sed "[^"]*" \|\| die "[^"]*"$`),
		regexp.MustCompile(`^cat "\$log"$`),
	}
	var p []string
	closed := false
	for i := start + 2; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "}") {
			closed = l == `} >"$out"`
			break
		}
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		ok := false
		for _, re := range allowed {
			if re.MatchString(l) {
				ok = true
			}
		}
		if !ok {
			p = append(p, "script line "+strconv.Itoa(i+1)+" in the transcript block is none of the four statements it may hold (work through shown, the printf of its output, shown_driver, cat of the log): "+l)
		}
	}
	if !closed {
		p = append(p, "the transcript block does not end with `} >\"$out\"`")
	}
	return p
}

// secops1DirectCallProblems lists the bounded calls of the reel driver, or of a
// marvel verb other than config, reap, events and stop, that sit outside the
// bodies of shown and shown_driver. A shown line is printed from the arguments of
// the call it runs, so a second run of the driver or of work outside the helpers
// would be a run the transcript does not show.
func secops1DirectCallProblems(text string) []string {
	var p []string
	call := regexp.MustCompile(`\bbounded\s+\S+\s+(m|driver)\b(?:\s+([A-Za-z0-9_-]+))?`)
	inHelper := false
	for i, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "shown() {"), strings.HasPrefix(line, "shown_driver() {"):
			inHelper = true
		case inHelper && line == "}":
			inHelper = false
		}
		if inHelper || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, m := range call.FindAllStringSubmatch(line, -1) {
			switch {
			case m[1] == "driver":
				p = append(p, "script line "+strconv.Itoa(i+1)+" runs the reel driver outside shown_driver: "+strings.TrimSpace(line))
			case m[2] != "config" && m[2] != "reap" && m[2] != "events" && m[2] != "stop":
				p = append(p, "script line "+strconv.Itoa(i+1)+" runs a marvel verb ("+m[2]+") outside shown: "+strings.TrimSpace(line))
			}
		}
	}
	return p
}

func TestSecops1TranscriptBlockWritesOnlyThroughTheHelpers(t *testing.T) {
	t.Parallel()
	text := secops1Read(t, "scripts", "secops1-transcript.sh")
	for _, p := range secops1TranscriptBlockProblems(text) {
		t.Error(p)
	}
	for _, p := range secops1DirectCallProblems(text) {
		t.Error(p)
	}
}

// The four spellings g16 found, and a second run of the driver, each appended to
// the block or the script, are refused. The old readers let them through: the
// literal "$ scripts/secops-reel.sh" count sees none of the first three, and the
// printf spelling holds the one exemption.
func TestSecops1TranscriptReadersRefuseEachForgedLine(t *testing.T) {
	t.Parallel()
	head := "echo \"secops1-transcript: running the reel\" >&2\n{\n" +
		"  work_out=$(shown 60 work examples/secops.toml | sed \"s# (socket .*)\\$##\") || die \"marvel work failed\"\n" +
		"  printf '%s\\n' \"${work_out//\"$sock\"/<scratch-socket>}\"\n" +
		"  shown_driver 120 1 | sed \"s# (socket .*)\\$##\" || die \"the reel driver failed\"\n" +
		"  cat \"$log\"\n} >\"$out\"\n"
	if p := secops1TranscriptBlockProblems(head); len(p) != 0 {
		t.Fatalf("the control block reads as wrong: %q", p)
	}
	blockWith := func(extra string) string {
		return strings.Replace(head, "  cat \"$log\"\n", "  cat \"$log\"\n  "+extra+"\n", 1)
	}
	for name, extra := range map[string]string{
		"a dollar kept in a variable":    `d="$"; echo "$d scripts/secops-reel.sh 2"`,
		"an escaped dollar and space":    `echo \$\ scripts/secops-reel.sh 2`,
		"a printf of a forged line":      `printf '%s\n' "$d scripts/secops-reel.sh 2"`,
		"a second driver run in a block": `bounded 120 driver 2`,
		"a plain echo of a shown line":   `echo '$ scripts/secops-reel.sh 2'`,
	} {
		if p := secops1TranscriptBlockProblems(blockWith(extra)); len(p) == 0 {
			t.Errorf("%s inside the transcript block reads as clean", name)
		}
	}
	good := "shown() {\n  bounded \"$limit\" m \"$@\"\n}\nshown_driver() {\n  bounded \"$limit\" driver \"$@\"\n}\nbounded 10 m config tmux-server\nbounded 5 m reap\n"
	if p := secops1DirectCallProblems(good); len(p) != 0 {
		t.Errorf("calls the script may make read as wrong: %q", p)
	}
	for name, extra := range map[string]string{
		"a second driver run":    "bounded 120 driver 2\n",
		"a work call by itself":  "bounded 60 m work examples/secops.toml\n",
		"a kill call by itself":  "bounded 30 m kill secops/x\n",
		"a driver run in a pipe": "bounded 120 driver 2 | cat\n",
	} {
		if p := secops1DirectCallProblems(good + extra); len(p) == 0 {
			t.Errorf("%s outside the helpers reads as clean", name)
		}
	}
	if p := secops1DirectCallProblems(good + "# bounded 120 driver 2\n"); len(p) != 0 {
		t.Errorf("a comment reads as a problem: %q", p)
	}
}

// A crashed daemon leaves the seats up. With no daemon left to stop, the cleanup
// still reads marvel's tmux server name and shows that server gone, so a server
// that still answers fails the run.
func TestSecops1TapeCleanupChecksMarvelsServerWithNoDaemonLeft(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "none", finalRC: "1", finalMsg: "no server running on <sock>", msCustom: true, msRC: "0"})
	if r.rc == 0 {
		t.Errorf("tape-cleanup-ms-nodaemon: no daemon is left and marvel's tmux server still answers with status 0, so the run must fail; got 0, output %q", r.out)
	}
	r = runTapeCleanup(t, tapeRun{daemon: "none", finalRC: "1", finalMsg: "no server running on <sock>"})
	if r.rc != 0 || !strings.Contains(r.calls, "-L mrvl-x list-sessions") {
		t.Errorf("tape-cleanup-ms-nodaemon-control: with no daemon and marvel's server gone the run is clean, and the server is still probed; got %d, %q, calls %q", r.rc, r.out, r.calls)
	}
}

// The cleanup reads marvel's server name itself, bounded, because the harness
// evaluates only the function. A read that fails or prints nothing leaves
// marvel's server unproven, so the run fails and the message names the read.
func TestSecops1TapeCleanupFailsWhenItCannotReadMarvelsServerName(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]tapeRun{
		"the daemon is alive": {daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>", configFail: true},
		"no daemon is left":   {daemon: "none", finalRC: "1", finalMsg: "no server running on <sock>", configFail: true},
	} {
		r := runTapeCleanup(t, in)
		if r.rc == 0 {
			t.Errorf("tape-cleanup-config-%s: marvel config tmux-server fails, so marvel's server is unproven and the run must fail; got 0, output %q", name, r.out)
		}
		if !regexp.MustCompile(`(?i)tmux-server|server name`).MatchString(r.out) {
			t.Errorf("tape-cleanup-config-message-%s: the failure must name the read that failed; output %q", name, r.out)
		}
	}
}

// Each call the cleanup makes is bounded. A stand-in that ignores TERM and hangs
// for 100 s must not hold the cleanup for more than 45 s. Where the hang leaves
// a proof unmade, the run fails as well.
func TestSecops1TapeCleanupBoundsEachCallItMakes(t *testing.T) {
	t.Parallel()
	clean := tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>"}
	for _, c := range []struct {
		name     string
		set      func(*tapeRun)
		wantFail bool
	}{
		{"marvel stop --teardown", func(r *tapeRun) { r.hangStop = true }, true},
		{"marvel config tmux-server", func(r *tapeRun) { r.hangConfig = true }, true},
		{"marvel's tmux list-sessions", func(r *tapeRun) { r.hangMsList = true }, true},
		{"tmux kill-server", func(r *tapeRun) { r.hangKill = true }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := clean
			c.set(&in)
			r := runTapeCleanup(t, in)
			if r.elapsed > 45*time.Second {
				t.Errorf("tape-cleanup-hang-bound: a %s that ignores TERM held the cleanup for %s, want under 45 s: it needs its own bound; output %q", c.name, r.elapsed, r.out)
			}
			if c.wantFail && r.rc == 0 {
				t.Errorf("tape-cleanup-hang-rc: a %s that never answered leaves a proof unmade, so the run must fail; got 0, output %q", c.name, r.out)
			}
		})
	}
}

// The failure line for a stop is for a stop that failed. A run whose stop
// succeeded prints no such line.
func TestSecops1TapeCleanupSaysNothingAboutAStopThatSucceeded(t *testing.T) {
	t.Parallel()
	r := runTapeCleanup(t, tapeRun{daemon: "stops", finalRC: "1", finalMsg: "no server running on <sock>"})
	if r.rc != 0 || regexp.MustCompile(`(?i)stop.*(fail|status|did not)|(fail|did not).*stop`).MatchString(r.out) {
		t.Errorf("tape-cleanup-stop-control: a clean run must exit 0 and print no stop failure; got %d, %q", r.rc, r.out)
	}
	if regexp.MustCompile(`(?i)tmux-server|server name`).MatchString(r.out) {
		t.Errorf("tape-cleanup-config-control: a run that read marvel's server name prints no message about the read; output %q", r.out)
	}
}

// The block reader matches each line, so a block that replaces an allowed line
// by a forged one is refused, not only one that adds a fifth.
func TestSecops1TranscriptBlockReaderRefusesAReplacedLine(t *testing.T) {
	t.Parallel()
	head := "echo \"secops1-transcript: running the reel\" >&2\n{\n" +
		"  work_out=$(shown 60 work examples/secops.toml | sed \"s# (socket .*)\\$##\") || die \"marvel work failed\"\n" +
		"  printf '%s\\n' \"${work_out//\"$sock\"/<scratch-socket>}\"\n" +
		"  shown_driver 120 1 | sed \"s# (socket .*)\\$##\" || die \"the reel driver failed\"\n" +
		"  cat \"$log\"\n} >\"$out\"\n"
	for name, repl := range map[string][2]string{
		"the cat of the log": {"  cat \"$log\"\n", "  echo '$ marvel work x'\n"},
		"the work call":      {"  work_out=$(shown 60 work examples/secops.toml | sed \"s# (socket .*)\\$##\") || die \"marvel work failed\"\n", "  work_out=forged\n"},
		"the driver call":    {"  shown_driver 120 1 | sed \"s# (socket .*)\\$##\" || die \"the reel driver failed\"\n", "  echo '$ scripts/secops-reel.sh 2'\n"},
		"the printf of work": {"  printf '%s\\n' \"${work_out//\"$sock\"/<scratch-socket>}\"\n", "  printf '%s\\n' \"$d scripts/secops-reel.sh 2\"\n"},
	} {
		if !strings.Contains(head, repl[0]) {
			t.Fatalf("fixture for %s does not hold the line it replaces", name)
		}
		if p := secops1TranscriptBlockProblems(strings.Replace(head, repl[0], repl[1], 1)); len(p) == 0 {
			t.Errorf("a block with %s replaced reads as clean", name)
		}
	}
}

// secops1OutWriteProblems lists the lines outside the transcript block that name
// "$out": the script may check it with grep and copy it with cp, and nothing may
// write to it, because the block alone writes the transcript.
func secops1OutWriteProblems(text string) []string {
	allowed := []*regexp.Regexp{
		regexp.MustCompile(`^\} >"\$out"$`),
		regexp.MustCompile(`^if grep -q -F "\$scratch" "\$out"; then$`),
		regexp.MustCompile(`^grep -n -F "\$scratch" "\$out" >&2 \|\| true$`),
		regexp.MustCompile(`^cp "\$out" "\$repo/docs/media/secops1\.txt"$`),
	}
	var p []string
	blocks := 0
	// The file is also named by path: the assignment of out, and the cp that copies
	// it to docs, are the only places either path appears.
	for i, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "#") {
			continue
		}
		if (strings.Contains(l, "transcript.txt") && l != `out="$scratch/transcript.txt"`) || (strings.Contains(l, "media/secops1.txt") && l != `cp "$out" "$repo/docs/media/secops1.txt"`) {
			p = append(p, "script line "+strconv.Itoa(i+1)+" names the transcript file by path other than where out is set or where it is copied: "+l)
		}
	}
	for i, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "#") || (!strings.Contains(l, `"$out"`) && !strings.Contains(l, "${out}") && !strings.Contains(l, "$out")) {
			continue
		}
		ok := false
		for _, re := range allowed {
			if re.MatchString(l) {
				ok = true
			}
		}
		if l == `} >"$out"` {
			blocks++
		}
		if !ok {
			p = append(p, "script line "+strconv.Itoa(i+1)+" uses the transcript file outside the block, other than to check or copy it: "+l)
		}
	}
	if blocks != 1 {
		p = append(p, "the transcript file is written by "+strconv.Itoa(blocks)+" blocks, want exactly one")
	}
	return p
}

func TestSecops1OnlyTheBlockWritesTheTranscript(t *testing.T) {
	t.Parallel()
	text := secops1Read(t, "scripts", "secops1-transcript.sh")
	for _, p := range secops1OutWriteProblems(text) {
		t.Error(p)
	}
	good := "{\n  cat \"$log\"\n} >\"$out\"\nif grep -q -F \"$scratch\" \"$out\"; then\n  grep -n -F \"$scratch\" \"$out\" >&2 || true\nfi\ncp \"$out\" \"$repo/docs/media/secops1.txt\"\n"
	if p := secops1OutWriteProblems(good); len(p) != 0 {
		t.Errorf("the control reads as wrong: %q", p)
	}
	for name, extra := range map[string]string{
		"an echo appended":            "d=\"$\"; echo \"$d scripts/secops-reel.sh 2\" >>\"$out\"\n",
		"a second block":              "{ echo forged; } >>\"$out\"\n",
		"a tee":                       "echo forged | tee -a \"$out\"\n",
		"a sed in place":              "sed -i '' s/a/b/ \"$out\"\n",
		"a write by the scratch path": "echo forged >\"$scratch/transcript.txt\"\n",
		"a write to the docs file":    "echo forged >>\"$repo/docs/media/secops1.txt\"\n",
	} {
		if p := secops1OutWriteProblems(good + extra); len(p) == 0 {
			t.Errorf("%s reads as clean", name)
		}
	}
}
