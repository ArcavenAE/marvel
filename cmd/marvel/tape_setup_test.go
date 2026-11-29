package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/shorttmp"
)

// scripts/tape-setup.sh is the fresh-host setup the M1, E2 and M2 tapes share:
// a tape's hidden setup sources it and gets a scratch HOME, a scratch tmux
// directory, bin/ first on PATH and a daemon that answers. These tests run it
// against stub binaries in a copy of the repository layout, so they start no
// real daemon and need no tmux.

const tapeSetupScript = "tape-setup.sh"

// stubMarvel stands in for bin/marvel. It logs every call with the HOME it was
// given. `daemon` answers after a moment, unless the run sets STUB_NEVER_UP, and
// ends when `stop --teardown` is called or after a minute.
const stubMarvel = `#!/usr/bin/env bash
log="$(dirname "$0")/../stub.log"
echo "marvel $* HOME=$HOME TMUX_TMPDIR=${TMUX_TMPDIR:-} PID=$$" >>"$log"
case "$1 $2" in
daemon\ *|daemon)
  mkdir -p "$HOME/.marvel/run"
  [[ -n "${STUB_NEVER_UP:-}" ]] || { sleep 0.3; touch "$HOME/.marvel/up"; }
  end=$((SECONDS + 60))
  while [[ ! -e "$HOME/.marvel/stopped" ]] && ((SECONDS < end)); do sleep 0.1; done
  ;;
"get sessions") [[ -e "$HOME/.marvel/up" ]] ;;
"stop --teardown") touch "$HOME/.marvel/stopped" ;;
esac
`

type tapeRepo struct {
	root string
	log  string
}

// newTapeRepo copies scripts/tape-setup.sh into a scratch layout with stub
// binaries. The script is read from the real tree, so a missing script reads as
// a missing file in the layout, not as a test error.
func newTapeRepo(t *testing.T, withMarvel bool) tapeRepo {
	t.Helper()
	root := shorttmp.Dir(t)
	for _, d := range []string{"scripts", "bin"} {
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
	return tapeRepo{root: root, log: filepath.Join(root, "stub.log")}
}

// run sources the script in a fresh bash with a clean environment plus extra,
// then runs body in the same shell. It returns the output and the exit status.
func (r tapeRepo) run(t *testing.T, extra []string, body string) (string, int) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	realHome := filepath.Join(r.root, "realhome")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("cd %q && source scripts/%s || exit 97\n%s", r.root, tapeSetupScript, body)
	cmd := exec.Command(bash, "-c", script)
	cmd.Env = append([]string{
		"HOME=" + realHome,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin:" + filepath.Dir(bash),
		"TAPE_SCRATCH_PARENT=" + r.root,
		"TAPE_SETUP_WAIT=3",
	}, extra...)
	done := make(chan struct{})
	var out []byte
	go func() {
		out, err = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("the shell did not finish within 60s:\n%s", out)
	}
	status := 0
	if ee, ok := err.(*exec.ExitError); ok {
		status = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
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
	if tmux == "" || !strings.HasPrefix(tmux, r.root+"/") || tmux == home {
		t.Errorf("TMUX_TMPDIR is %q, want its own scratch directory under %q", tmux, r.root)
	}
	if got, want := field("path0"), filepath.Join(r.root, "bin"); got != want {
		t.Errorf("PATH starts with %q, want %q", got, want)
	}
	log := r.logText(t)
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
// setup returns only after `marvel get sessions` succeeds.
func TestTapeSetupReturnsOnlyOnceTheDaemonAnswers(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, nil, `
marvel get sessions && echo answered
tape_teardown
`)
	if status != 0 || !strings.Contains(out, "answered") {
		t.Errorf("get sessions did not answer right after the setup (status %d):\n%s", status, out)
	}
}

// A daemon that never answers fails the setup within the wait, says so, and is
// ended by its pid: nothing is left running.
func TestTapeSetupEndsAnUnansweringDaemonByPid(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, []string{"STUB_NEVER_UP=1"}, "echo setup-returned")
	if status == 0 || strings.Contains(out, "setup-returned") {
		t.Errorf("the setup returned 0 for a daemon that never answered:\n%s", out)
	}
	if !strings.Contains(out, "did not answer") {
		t.Errorf("the failure does not say the daemon did not answer:\n%s", out)
	}
	pid := logPID(r.logText(t), "marvel daemon")
	if pid == 0 {
		t.Fatalf("no daemon pid in the stub log:\n%s", r.logText(t))
	}
	for end := time.Now().Add(5 * time.Second); pidAlive(pid) && time.Now().Before(end); {
		time.Sleep(100 * time.Millisecond)
	}
	if pidAlive(pid) {
		_ = exec.Command("kill", "-TERM", strconv.Itoa(pid)).Run()
		t.Errorf("the daemon (pid %d) was still running after the setup failed", pid)
	}
}

// tape_teardown is what a tape's hidden teardown calls: it asks marvel to stop
// the team, waits for the daemon, and ends it by pid only if it stays up.
func TestTapeTeardownStopsTheDaemonItStarted(t *testing.T) {
	r := newTapeRepo(t, true)
	out, status := r.run(t, nil, `
pid=$TAPE_DAEMON_PID
tape_teardown
if kill -0 "$pid" 2>/dev/null; then echo "daemon-still-up"; fi
`)
	if status != 0 {
		t.Fatalf("setup or teardown failed with status %d:\n%s", status, out)
	}
	if strings.Contains(out, "daemon-still-up") {
		t.Errorf("the daemon was still running after tape_teardown:\n%s", out)
	}
	if !strings.Contains(r.logText(t), "marvel stop --teardown") {
		t.Errorf("tape_teardown did not call `marvel stop --teardown`:\n%s", r.logText(t))
	}
}

// The script stops what it started by pid, never by process name, and installs
// nothing: the fleet bars npm, pip and uv, and a pattern kill can reach another
// seat's daemon.
func TestTapeSetupScriptStopsByPidAndInstallsNothing(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", tapeSetupScript))
	if err != nil {
		t.Fatalf("scripts/%s cannot be read: %v", tapeSetupScript, err)
	}
	for _, line := range strings.Split(string(src), "\n") {
		code, _, _ := strings.Cut(line, "#")
		for _, banned := range []string{"pkill", "killall", "pgrep", "npm ", "pip ", "pip3", "uv ", "uvx", "brew ", "~/.marvel", "$HOME/.marvel/run/marvel.sock"} {
			if strings.Contains(code, banned) && !strings.Contains(code, "$scratch") {
				t.Errorf("scripts/%s uses %q: %s", tapeSetupScript, banned, strings.TrimSpace(line))
			}
		}
	}
}
