package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/procargs"
	"github.com/arcavenae/marvel/internal/shorttmp"
)

// scripts/tape-setup.sh is the fresh-host setup the M1, E2 and M2 tapes share:
// a tape's hidden setup sources it and gets a scratch HOME, a scratch tmux
// directory, bin/ first on PATH and a daemon that answers. These tests run it
// against stub binaries in a copy of the repository layout, so they start no
// real daemon and need no tmux.

const tapeSetupScript = "tape-setup.sh"

// stubMarvel stands in for bin/marvel. It logs every call with the HOME it was
// given. `daemon` answers after STUB_UP_DELAY seconds (0.3 by default), unless the run sets STUB_NEVER_UP, and
// finishes adopting STUB_ADOPT_DELAY seconds after that (none by default; never
// with STUB_NEVER_ADOPT). Until then `get sessions` answers and `reap` is
// refused with the daemon's own text, the way a daemon that is still adopting
// tmux state does. STUB_REAP_HANG=N makes `reap` sleep N seconds instead of
// answering. Every reap answer is logged as a reap-result line. The daemon ends when `stop --teardown` is called or after STUB_LIFE seconds (a minute by
// default). With STUB_IGNORE_STOP set, `stop --teardown` is logged and does
// nothing, so only a signal to the daemon's pid can end it early.
const stubMarvel = `#!/usr/bin/env bash
log="$(dirname "$0")/../stub.log"
echo "marvel $* HOME=$HOME TMUX_TMPDIR=${TMUX_TMPDIR:-} PID=$$" >>"$log"
case "$1 $2" in
daemon\ *|daemon)
  mkdir -p "$HOME/.marvel/run"
  [[ -n "${STUB_NEVER_UP:-}" ]] || {
    sleep "${STUB_UP_DELAY:-0.3}"; touch "$HOME/.marvel/up"
    [[ -n "${STUB_NEVER_ADOPT:-}" ]] || { sleep "${STUB_ADOPT_DELAY:-0}"; touch "$HOME/.marvel/adopted"; }
  }
  end=$((SECONDS + ${STUB_LIFE:-60}))
  while [[ ! -e "$HOME/.marvel/stopped" ]] && ((SECONDS < end)); do sleep 0.1; done
  ;;
"get sessions") [[ -e "$HOME/.marvel/up" ]] ;;
reap\ *|reap)
  [[ -z "${STUB_REAP_HANG:-}" ]] || exec sleep "$STUB_REAP_HANG"
  if [[ -e "$HOME/.marvel/adopted" ]]; then
    echo "reap-result ok" >>"$log"
  else
    echo "reap-result refused" >>"$log"
    echo "Error: daemon is starting: adopting tmux state, retry" >&2
    exit 1
  fi
  ;;
"stop --teardown") [[ -n "${STUB_IGNORE_STOP:-}" ]] || touch "$HOME/.marvel/stopped" ;;
esac
`

// stubTmux stands in for tmux. It logs the call and the TMUX_TMPDIR it saw to
// the same log as the stub marvel, and does nothing else, so no test reaches a
// real tmux server.
const stubTmux = `#!/bin/sh
echo "tmux $* TMUX_TMPDIR=${TMUX_TMPDIR:-}" >>"$(dirname "$0")/../stub.log"
`

type tapeRepo struct {
	root string
	log  string
}

// hostTmux is the TMUX_TMPDIR the stand-in host carries into the setup. It is
// a scratch directory, so a script that never sets its own would still not
// reach /tmp/tmux-<uid>, and a test can tell the two apart.
func (r tapeRepo) hostTmux() string { return filepath.Join(r.root, "hosttmux") }

// newTapeRepo copies scripts/tape-setup.sh into a scratch layout with stub
// binaries. The script is read from the real tree, so a missing script reads as
// a missing file in the layout, not as a test error.
func newTapeRepo(t *testing.T, withMarvel bool) tapeRepo {
	t.Helper()
	root := shorttmp.Dir(t)
	for _, d := range []string{"scripts", "bin", "toolbin", "hosttmux"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if src, err := os.ReadFile(filepath.Join("..", "..", "scripts", tapeSetupScript)); err == nil {
		if err := os.WriteFile(filepath.Join(root, "scripts", tapeSetupScript), src, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if withMarvel {
		if err := os.WriteFile(filepath.Join(root, "bin", "marvel"), []byte(stubMarvel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "marvel-simulator"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The only tools on PATH beyond the system directories: a bash link and a
	// stub tmux. The directory holding the host's bash is never added, since on
	// a Homebrew host it also holds the real marvel and tmux.
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	if err := os.Symlink(bash, filepath.Join(root, "toolbin", "bash")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "toolbin", "tmux"), []byte(stubTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	return tapeRepo{root: root, log: filepath.Join(root, "stub.log")}
}

// runWithin runs cmd and returns its combined output and error. When cmd has
// not finished after limit its whole process group is killed and timedOut is true.
func runWithin(cmd *exec.Cmd, limit time.Duration) (out []byte, err error, timedOut bool) {
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	// Its own process group, so a timeout ends the stub daemon and anything
	// else the shell started, not only the shell.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err, false
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(limit):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		err = <-done
		timedOut = true
	}
	return buf.Bytes(), err, timedOut
}

// A shell that runs past the limit is killed with what it started: a
// background process the shell left running does not outlive the test.
func TestRunWithinEndsWhatTheShellStartedOnATimeout(t *testing.T) {
	pidFile := filepath.Join(shorttmp.Dir(t), "bg.pid")
	// The sleep outlives the 5s poll below and the 6s ceiling on the return, but
	// is short enough that a run which waits it out still ends in about 20s.
	cmd := exec.Command("bash", "-c", "sleep 20 >/dev/null 2>&1 & echo $! >"+pidFile+"; wait")
	began := time.Now()
	_, _, timedOut := runWithin(cmd, 2*time.Second)
	took := time.Since(began)
	if !timedOut {
		t.Fatal("the shell finished inside the limit, so the timeout path did not run")
	}
	// Killed by its group the shell ends at once. Without its own group the kill
	// reaches nothing and the shell waits out its sleep.
	if took > 6*time.Second {
		t.Errorf("runWithin returned after %s, want within a few seconds of its 2s limit: the kill did not reach the shell", took.Round(time.Second))
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 1 {
		t.Fatalf("no background pid in %s: %q", pidFile, b)
	}
	t.Cleanup(func() {
		if args, _ := procargs.Read(pid); strings.Contains(strings.Join(args, " "), "sleep") {
			_ = exec.Command("kill", "-TERM", strconv.Itoa(pid)).Run()
		}
	})
	for end := time.Now().Add(5 * time.Second); pidAlive(pid) && time.Now().Before(end); {
		time.Sleep(100 * time.Millisecond)
	}
	if pidAlive(pid) {
		t.Errorf("the background process (pid %d) was still running after the timeout killed the shell", pid)
	}
}

// run sources the script in a fresh bash with a clean environment plus extra,
// then runs body in the same shell. It returns the output and the exit status.
func (r tapeRepo) run(t *testing.T, extra []string, body string) (string, int) {
	t.Helper()
	bash := filepath.Join(r.root, "toolbin", "bash")
	realHome := filepath.Join(r.root, "realhome")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("cd %q && source scripts/%s || exit 97\n%s", r.root, tapeSetupScript, body)
	cmd := exec.Command(bash, "-c", script)
	cmd.Env = append([]string{
		"HOME=" + realHome,
		"PATH=" + filepath.Join(r.root, "toolbin") + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"TMUX_TMPDIR=" + r.hostTmux(),
		"TAPE_SCRATCH_PARENT=" + r.root,
	}, extra...)
	out, err, timedOut := runWithin(cmd, 60*time.Second)
	if timedOut {
		t.Fatalf("the shell did not finish within 60s:\n%s", out)
	}
	status := 0
	if ee, ok := err.(*exec.ExitError); ok {
		status = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(r.logText(t), "\n") {
		if !strings.HasPrefix(line, "tmux ") {
			continue
		}
		if _, dir, _ := strings.Cut(line, "TMUX_TMPDIR="); !strings.HasPrefix(dir, r.root+"/") {
			t.Errorf("tmux ran with a TMUX_TMPDIR outside the scratch root: %s", line)
		}
	}
	return string(out), status
}

func (r tapeRepo) logText(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(r.log)
	return string(b)
}

func pidAlive(pid int) bool { return exec.Command("kill", "-0", strconv.Itoa(pid)).Run() == nil }

// logPID reads the pid the stub logged for its first call that starts with
// prefix, or 0.
func logPID(log, prefix string) int {
	for _, line := range strings.Split(log, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if _, p, ok := strings.Cut(line, " PID="); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(p))
			return n
		}
	}
	return 0
}

// The tape records a real daemon, so a variable that points marvel at another
// daemon or bus must stop the setup before it starts anything.
func TestTapeSetupRefusesAHostThatCouldReachAnotherDaemon(t *testing.T) {
	for _, v := range []string{"MARVEL_SOCKET=/x/marvel.sock", "MARVEL_HOME=/x", "NATS_URL=nats://127.0.0.1:4222", "DIRECTOR_NATS_URL=nats://127.0.0.1:4222"} {
		t.Run(strings.SplitN(v, "=", 2)[0], func(t *testing.T) {
			r := newTapeRepo(t, true)
			out, status := r.run(t, []string{v}, "echo setup-returned")
			if status == 0 || strings.Contains(out, "setup-returned") {
				t.Errorf("with %s set the setup returned 0 and the shell went on:\n%s", v, out)
			}
			name := strings.SplitN(v, "=", 2)[0]
			if !strings.Contains(out, name) {
				t.Errorf("the refusal does not name %s:\n%s", name, out)
			}
			if got := r.logText(t); strings.Contains(got, "daemon") {
				t.Errorf("a daemon was started with %s set:\n%s", v, got)
			}
		})
	}
}

// marvel attach reads TMUX and opens a window on the server it names, and
// TMUX_TMPDIR does not redirect that, so a tape recorded from a shell inside
// tmux could open a window on the operator's own server. The setup refuses while
// TMUX or TMUX_PANE is set, and still accepts the TMUX_TMPDIR the harness sets.
func TestTapeSetupRefusesAHostInsideTmux(t *testing.T) {
	for _, v := range []string{"TMUX=/x/tmux-501/default,123,0", "TMUX_PANE=%0"} {
		t.Run(strings.SplitN(v, "=", 2)[0], func(t *testing.T) {
			r := newTapeRepo(t, true)
			out, status := r.run(t, []string{v}, "echo setup-returned")
			if status == 0 || strings.Contains(out, "setup-returned") {
				t.Errorf("with %s set the setup returned 0 and the shell went on:\n%s", v, out)
			}
			name := strings.SplitN(v, "=", 2)[0]
			if !strings.Contains(out, name+" ") {
				t.Errorf("the refusal does not name %s as a whole variable:\n%s", name, out)
			}
			if got := r.logText(t); strings.Contains(got, "daemon") {
				t.Errorf("a daemon was started with %s set:\n%s", v, got)
			}
		})
	}
}

func TestTapeSetupNamesAMissingBuild(t *testing.T) {
	r := newTapeRepo(t, false)
	out, status := r.run(t, nil, "echo setup-returned")
	if status == 0 || strings.Contains(out, "setup-returned") {
		t.Errorf("without bin/marvel the setup returned 0:\n%s", out)
	}
	if !strings.Contains(out, "bin/marvel") || !strings.Contains(out, "just build") {
		t.Errorf("the message does not name bin/marvel and `just build`:\n%s", out)
	}
}

// Everything the tape's commands touch lives under a fresh directory: the HOME
// the daemon sees is not the host's, the tmux directory is a scratch one, and
// bin/ comes first on PATH so the tape runs the build under test.
func TestTapeSetupGivesTheDaemonAScratchHomeAndTmuxDirectory(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, nil, `
echo "home=$HOME"
echo "tmux=$TMUX_TMPDIR"
echo "path0=${PATH%%:*}"
echo "pid=$TAPE_DAEMON_PID"
tape_teardown
`)
	if status != 0 {
		t.Fatalf("the setup failed with status %d:\n%s", status, out)
	}
	field := func(name string) string {
		for _, line := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(line, name+"="); ok {
				return v
			}
		}
		return ""
	}
	realHome := filepath.Join(r.root, "realhome")
	home, tmux := field("home"), field("tmux")
	if home == "" || home == realHome || strings.HasPrefix(home, realHome+"/") {
		t.Errorf("HOME after the setup is %q, want a scratch directory that is not the host's %q", home, realHome)
	}
	if !strings.HasPrefix(home, r.root+"/") {
		t.Errorf("HOME %q is not under TAPE_SCRATCH_PARENT %q", home, r.root)
	}
	if tmux == "" || !strings.HasPrefix(tmux, r.root+"/") || tmux == home || tmux == r.hostTmux() {
		t.Errorf("TMUX_TMPDIR is %q, want its own scratch directory under %q, not the host's %q", tmux, r.root, r.hostTmux())
	}
	log := r.logText(t)
	if want := logPID(log, "marvel daemon"); want == 0 || field("pid") != strconv.Itoa(want) {
		t.Errorf("TAPE_DAEMON_PID is %q, want the pid %d the daemon logged:\n%s", field("pid"), want, log)
	}
	if got, want := field("path0"), filepath.Join(r.root, "bin"); got != want {
		t.Errorf("PATH starts with %q, want %q", got, want)
	}
	if !strings.Contains(log, "marvel daemon") || !strings.Contains(log, "HOME="+home+" ") {
		t.Errorf("the daemon was not started with the scratch HOME %q:\n%s", home, log)
	}
	if strings.Contains(log, "HOME="+realHome) {
		t.Errorf("a marvel call saw the host's HOME:\n%s", log)
	}
	if !strings.Contains(log, "TMUX_TMPDIR="+tmux+" ") {
		t.Errorf("the daemon was not started with TMUX_TMPDIR %q:\n%s", tmux, log)
	}
}

// The tape's first visible command must find a daemon that answers, so the
// setup returns only after the daemon has finished adopting.
// A daemon that answers after the old 3 second window, as one does on a host
// under load, is waited for: the setup returns once it answers.
func TestTapeSetupWaitsForASlowDaemon(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, []string{"STUB_UP_DELAY=5"}, `
marvel get sessions; echo answered-$?
pid=$TAPE_DAEMON_PID
tape_teardown
if kill -0 "$pid" 2>/dev/null; then echo "daemon-still-up"; fi
`)
	if status != 0 || !strings.Contains(out, "answered-0") {
		t.Errorf("the setup gave up on a daemon that answers after 5s (status %d):\n%s", status, out)
	}
	// The stub daemon lives up to a minute, so the test ends it and checks that.
	if strings.Contains(out, "daemon-still-up") {
		t.Errorf("the stub daemon was still running after the test's own teardown:\n%s", out)
	}
}

func TestTapeSetupReturnsOnlyOnceTheDaemonAnswers(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, nil, `
marvel reap && echo answered
tape_teardown
`)
	if status != 0 || !strings.Contains(out, "answered") {
		t.Errorf("reap did not answer right after the setup (status %d):\n%s", status, out)
	}
}

// logLines returns the stub log's lines that start with prefix.
func logLines(log, prefix string) []string {
	var out []string
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

// The daemon answers `get sessions` while it adopts tmux state, and refuses
// every state-changing verb until it has finished (marvel#1818). `reap` with no
// flags only lists, and it is held until adoption ends, so the setup waits on it:
// the first `marvel work` after the setup then meets a daemon that accepts it.
func TestTapeSetupWaitsForAdoption(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, []string{"STUB_ADOPT_DELAY=2"}, fmt.Sprintf(`
echo setup-returned >>%q
marvel reap; echo "reap-first-after-setup=$?"
tape_teardown
`, r.log))
	if status != 0 {
		t.Fatalf("the setup failed with status %d:\n%s", status, out)
	}
	if !strings.Contains(out, "reap-first-after-setup=0") {
		t.Errorf("the first reap after the setup was refused, so the daemon was still adopting when the setup returned:\n%s", out)
	}
	lines := strings.Split(r.logText(t), "\n")
	ok, returned := -1, -1
	for i, line := range lines {
		if line == "reap-result ok" && ok < 0 {
			ok = i
		}
		if line == "setup-returned" && returned < 0 {
			returned = i
		}
	}
	if ok < 0 || returned < 0 || ok > returned {
		t.Errorf("the setup returned before a reap succeeded (first ok at log line %d, setup-returned at %d):\n%s", ok, returned, r.logText(t))
	}
}

// A daemon that never finishes adopting fails the setup within the wait, says
// so, and is ended by its pid.
func TestTapeSetupFailsWhenAdoptionNeverEnds(t *testing.T) {
	r := newTapeRepo(t, true)
	began := time.Now()
	out, status := r.run(t, []string{"TAPE_SETUP_WAIT=3", "STUB_NEVER_ADOPT=1", "STUB_IGNORE_STOP=1", "STUB_LIFE=60"}, "echo setup-returned")
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("the setup took %s to give up on a daemon that never finished adopting (the wait is 3s)", took.Round(time.Second))
	}
	if status == 0 || strings.Contains(out, "setup-returned") {
		t.Errorf("the setup returned 0 for a daemon that never finished adopting:\n%s", out)
	}
	if !strings.Contains(out, "did not finish adopting") {
		t.Errorf("the failure does not say the daemon did not finish adopting:\n%s", out)
	}
	pid := logPID(r.logText(t), "marvel daemon")
	if pid == 0 {
		t.Fatalf("no daemon pid in the stub log:\n%s", r.logText(t))
	}
	if !endedByPid(t, r, pid, 15*time.Second) {
		t.Errorf("the daemon (pid %d) was still running 15s after the setup failed", pid)
	}
}

// A reap that hangs is ended by the setup's own bound, so the setup still
// returns within its wait plus that bound, fails, and leaves no reap behind.
func TestTapeSetupBoundsAHangingReap(t *testing.T) {
	r := newTapeRepo(t, true)
	began := time.Now()
	out, status := r.run(t, []string{"TAPE_SETUP_WAIT=3", "STUB_REAP_HANG=30", "STUB_IGNORE_STOP=1", "STUB_LIFE=60"}, "echo setup-returned")
	// The wait (3s), the call bound (5s) and about 2s to end the call and the daemon.
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the setup took %s, want it within the 3s wait plus the 5s call bound and about 2s", took.Round(time.Second))
	}
	if status == 0 || strings.Contains(out, "setup-returned") {
		t.Errorf("the setup returned 0 although no reap ever answered:\n%s", out)
	}
	calls := logLines(r.logText(t), "marvel reap")
	if len(calls) == 0 {
		t.Fatalf("the setup never called marvel reap:\n%s", r.logText(t))
	}
	for _, line := range calls {
		pid := logPID(line, "marvel reap")
		if pid == 0 {
			continue
		}
		t.Cleanup(func() {
			if args, _ := procargs.Read(pid); strings.Contains(strings.Join(args, " "), "sleep") {
				_ = exec.Command("kill", "-TERM", strconv.Itoa(pid)).Run()
			}
		})
		if pidAlive(pid) {
			t.Errorf("a reap call (pid %d) was still running after the setup failed", pid)
		}
	}
	if pid := logPID(r.logText(t), "marvel daemon"); pid != 0 {
		endedByPid(t, r, pid, 15*time.Second)
	}
}

// A daemon that dies is reported as dead at once, not as slow: the setup does
// not wait out its 20 seconds.
func TestTapeSetupFailsFastWhenTheDaemonDies(t *testing.T) {
	r := newTapeRepo(t, true)
	began := time.Now()
	out, status := r.run(t, []string{"TAPE_SETUP_WAIT=20", "STUB_NEVER_UP=1", "STUB_LIFE=1"}, "echo setup-returned")
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the setup took %s to notice that the daemon had exited (the wait is 20s)", took.Round(time.Second))
	}
	if status == 0 || strings.Contains(out, "setup-returned") {
		t.Errorf("the setup returned 0 for a daemon that had exited:\n%s", out)
	}
	if !strings.Contains(out, "the daemon exited") {
		t.Errorf("the failure does not say the daemon exited:\n%s", out)
	}
}

// endedByPid waits up to window for pid to end, and says whether it did. When
// it did not, the process is ended here so a failing run leaves nothing behind,
// but only after its arguments confirm it is the stub daemon this test started (a reused
// pid would be some other process).
func endedByPid(t *testing.T, r tapeRepo, pid int, window time.Duration) bool {
	t.Helper()
	for end := time.Now().Add(window); pidAlive(pid) && time.Now().Before(end); {
		time.Sleep(100 * time.Millisecond)
	}
	if !pidAlive(pid) {
		return true
	}
	// Read from the kernel, not with ps, which a sandbox can refuse.
	args, _ := procargs.Read(pid)
	if strings.Contains(strings.Join(args, " "), r.root) {
		_ = exec.Command("kill", "-TERM", strconv.Itoa(pid)).Run()
	}
	return false
}

// A daemon that never answers fails the setup within the wait, says so, and is
// ended by its pid: nothing is left running. The stub ignores stop --teardown
// and lives for 60 seconds, so only a signal to the pid can end it inside the
// 15 second window, and the setup ceiling (25s) plus that window is 40s,
// under its life, and a script that asks marvel to stop leaves it up.
func TestTapeSetupEndsAnUnansweringDaemonByPid(t *testing.T) {
	r := newTapeRepo(t, true)
	began := time.Now()
	out, status := r.run(t, []string{"TAPE_SETUP_WAIT=3", "STUB_NEVER_UP=1", "STUB_IGNORE_STOP=1", "STUB_LIFE=60"}, "echo setup-returned")
	if took := time.Since(began); took > 25*time.Second {
		t.Errorf("the setup took %s to give up on a daemon that never answered (the wait is 3s, the daemon's own life is 60s), so it waited the daemon out instead of ending it", took.Round(time.Second))
	}
	if status == 0 || strings.Contains(out, "setup-returned") {
		t.Errorf("the setup returned 0 for a daemon that never answered:\n%s", out)
	}
	if !strings.Contains(out, "did not finish adopting") {
		t.Errorf("the failure does not say the daemon did not finish adopting:\n%s", out)
	}
	pid := logPID(r.logText(t), "marvel daemon")
	if pid == 0 {
		t.Fatalf("no daemon pid in the stub log:\n%s", r.logText(t))
	}
	if !endedByPid(t, r, pid, 15*time.Second) {
		t.Errorf("the daemon (pid %d) was still running 15s after the setup failed, and the stub ignores stop --teardown, so nothing ended it by pid", pid)
	}
}

// tape_teardown is what a tape's hidden teardown calls: it asks marvel to stop
// the team, waits for the daemon, and ends it by pid only if it stays up.
func TestTapeTeardownStopsTheDaemonItStarted(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, nil, `
pid=$TAPE_DAEMON_PID
[[ $pid =~ ^[0-9]+$ ]] || echo "no-pid"
echo "pid=$pid"
tape_teardown
if kill -0 "$pid" 2>/dev/null; then echo "daemon-still-up"; fi
`)
	if status != 0 {
		t.Fatalf("setup or teardown failed with status %d:\n%s", status, out)
	}
	if strings.Contains(out, "no-pid") {
		t.Errorf("TAPE_DAEMON_PID was not a number after the setup:\n%s", out)
	}
	log := r.logText(t)
	want := logPID(log, "marvel daemon")
	if want == 0 || !strings.Contains(out, "pid="+strconv.Itoa(want)+"\n") {
		t.Errorf("TAPE_DAEMON_PID is not the pid %d the daemon logged:\n%s", want, out)
	}
	if strings.Contains(out, "daemon-still-up") {
		t.Errorf("the daemon was still running after tape_teardown:\n%s", out)
	}
	if !strings.Contains(log, "marvel stop --teardown") {
		t.Errorf("tape_teardown did not call `marvel stop --teardown`:\n%s", log)
	}
}

// When the daemon ignores stop --teardown, tape_teardown ends it by pid and
// returns well before the daemon's own 90 second life runs out. The life
// outlasts the longest setup (the script's 30s readiness wait) plus the 25s
// window with 35s to spare, so a daemon that is gone by then was ended by the
// teardown and did not run out its clock.
func TestTapeTeardownEndsADaemonThatIgnoresStopByPid(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, []string{"STUB_IGNORE_STOP=1", "STUB_LIFE=90"}, `
pid=$TAPE_DAEMON_PID
start=$SECONDS
tape_teardown
echo "elapsed=$((SECONDS - start))"
if kill -0 "$pid" 2>/dev/null; then echo "daemon-still-up"; fi
`)
	if status != 0 {
		t.Fatalf("setup or teardown failed with status %d:\n%s", status, out)
	}
	if strings.Contains(out, "daemon-still-up") {
		t.Errorf("the daemon was still running after tape_teardown, and it ignores stop --teardown:\n%s", out)
	}
	elapsed := -1
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "elapsed="); ok {
			elapsed, _ = strconv.Atoi(v)
		}
	}
	if elapsed < 0 || elapsed > 25 {
		t.Errorf("tape_teardown took %ds (want it under 25s, well before the daemon's own 90s life):\n%s", elapsed, out)
	}
	if !strings.Contains(r.logText(t), "marvel stop --teardown") {
		t.Errorf("tape_teardown did not try `marvel stop --teardown` first:\n%s", r.logText(t))
	}
}

// A setup and a teardown leave the stand-in host's HOME as it was: nothing is
// written under it, so the real ~/.marvel of whoever runs a tape is untouched.
func TestTapeSetupLeavesTheHostHomeUntouched(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, nil, "tape_teardown")
	if status != 0 {
		t.Fatalf("setup or teardown failed with status %d:\n%s", status, out)
	}
	// A script that does nothing leaves the host's HOME empty too, so the
	// setup must first be shown to have run: a daemon was started with a HOME
	// that is under the scratch root and is not the host's.
	hostHome := filepath.Join(r.root, "realhome")
	started := regexp.MustCompile(`(?m)^marvel daemon\b.* HOME=(\S+) `).FindStringSubmatch(r.logText(t))
	if started == nil {
		t.Fatalf("no `marvel daemon` call in the stub log, so no setup ran and the host's HOME was never at risk:\n%s", r.logText(t))
	}
	if h := started[1]; h == hostHome || strings.HasPrefix(h, hostHome+"/") || !strings.HasPrefix(h, r.root+"/") {
		t.Fatalf("the daemon was started with HOME=%s, want a scratch directory under %s that is not the host's %s", h, r.root, hostHome)
	}
	entries, err := os.ReadDir(hostHome)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the host's HOME holds %q after the setup, want it empty", names)
	}
	if got := r.logText(t); strings.Contains(got, "HOME="+filepath.Join(r.root, "realhome")) {
		t.Errorf("a marvel call saw the host's HOME:\n%s", got)
	}
}

// The script stops what it started by pid, never by process name, and installs
// nothing: the fleet bars npm, pip and uv, and a pattern kill can reach another
// seat's daemon. This is a guard over the source and a script that holds none
// of these words passes it, so it does not count toward the Red Gate; the
// behavior is held by the tests above.
func TestTapeSetupScriptStopsByPidAndInstallsNothing(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", tapeSetupScript))
	if err != nil {
		t.Fatalf("scripts/%s cannot be read: %v", tapeSetupScript, err)
	}
	words := regexp.MustCompile(`(^|[^A-Za-z0-9_-])(pkill|killall|pgrep|npm|pip3?|uv|uvx|brew)([^A-Za-z0-9_-]|$)`)
	marvelHome := []string{"~/.marvel", "${HOME}/.marvel", "$HOME/.marvel/run/marvel.sock", "/Users/", "/home/"}
	for _, line := range strings.Split(string(src), "\n") {
		code := line
		// A comment starts at a # that opens the line or follows a blank, so
		// ${#x} and $# stay in the code that is read.
		if loc := regexp.MustCompile(`(^|[ \t])#`).FindStringIndex(code); loc != nil {
			code = code[:loc[0]]
		}
		if m := words.FindStringSubmatch(code); m != nil {
			t.Errorf("scripts/%s uses %q: %s", tapeSetupScript, m[2], strings.TrimSpace(line))
		}
		for _, banned := range marvelHome {
			if strings.Contains(code, banned) {
				t.Errorf("scripts/%s names %q, a path the real marvel home can live under: %s", tapeSetupScript, banned, strings.TrimSpace(line))
			}
		}
	}
}
