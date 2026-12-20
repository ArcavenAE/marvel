package main

import (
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

// A secops reel starts a scratch daemon, applies examples/secops.toml and
// types into eleven seats. When a wait runs out, or the daemon dies, the
// driver ends the reel through secops_teardown (scripts/secops-reel.sh), and
// nothing may be left running: a seat that outlives its reel holds a pane on
// the scratch tmux server and a later reel reads its lines.
//
// The case that matters is a daemon that is already gone. Then `marvel stop
// --teardown` has nobody to ask, tape_teardown sees no live daemon and does
// nothing, and the seats and the scratch tmux server keep running. This test
// kills the daemon with KILL, runs the teardown, and expects every seat pane
// and the tmux server to be gone.

// secopsTeardownScript runs under bash in the scratch layout. It prints the
// pids it will check on a "pids=" line and names the teardown it ran on a
// "teardown=" line. Without scripts/secops-reel.sh it falls back to
// tape_teardown, so the test fails on what is left running and not on a
// missing file.
const secopsReelUp = `
export SECOPS_DIR="$SCRATCH_PARENT/sd" SECOPS_LOG="$SCRATCH_PARENT/sd/handoff.log"
mkdir -p "$SECOPS_DIR" || exit 1
source scripts/tape-setup.sh || exit 1
marvel work examples/secops.toml >/dev/null || { echo "work-failed"; exit 1; }
end=$((SECONDS + 30))
until [[ $(marvel get sessions | grep -c ' running ') -eq 11 ]]; do
  ((SECONDS < end)) || { echo "seats-not-up"; marvel get sessions; exit 1; }
  sleep 0.3
done
sock=$(basename "$(ls -d "$TMUX_TMPDIR"/tmux-*/*)")
echo "pids=$(tmux -L "$sock" list-panes -a -F '#{pane_pid}' | tr '\n' ' ') $(tmux -L "$sock" display -p '#{pid}')"
kill -KILL "$TAPE_DAEMON_PID"
{ wait "$TAPE_DAEMON_PID"; } 2>/dev/null
if [[ -r scripts/secops-reel.sh ]]; then source scripts/secops-reel.sh; fi
`

// secopsTeardownScript is the reel, then its teardown. Without secops_teardown
// it falls back to tape_teardown, so the test fails on what is left running and
// not on a missing file.
const secopsTeardownScript = secopsReelUp + `
if declare -F secops_teardown >/dev/null; then
  echo "teardown=secops_teardown"
  secops_teardown
else
  echo "teardown=none"
  tape_teardown
fi
sleep 1
`

// runSecopsReel builds the scratch layout, runs script in it under bash, and
// returns the output and the pids the reel recorded on its "pids=" line. Every
// recorded pid still running when the test ends is ended by pid, after it is
// checked to be a seat or a tmux server.
func runSecopsReel(t *testing.T, script string) (string, []int) {
	t.Helper()
	root := shorttmp.Dir(t)
	for _, d := range []string{"scripts", "bin", "examples"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"tape-setup.sh", "secops-seat.sh", "secops-reel.sh"} {
		src, err := os.ReadFile(filepath.Join("..", "..", "scripts", f))
		if err != nil {
			if f == "secops-reel.sh" {
				continue
			}
			t.Fatalf("scripts/%s cannot be read, so there is no layout to run a reel in: %v", f, err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", f), src, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	manifest, err := os.ReadFile(filepath.Join("..", "..", "examples", "secops.toml"))
	if err != nil {
		t.Fatalf("examples/secops.toml cannot be read: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "examples", "secops.toml"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "marvel-simulator"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(root, "bin", "marvel"), "../../cmd/marvel")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("cannot build marvel for the scratch reel: %v\n%s", err, out)
	}

	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = root
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + root,
		"SCRATCH_PARENT=" + root,
		"TAPE_SCRATCH_PARENT=" + root,
	}
	out, runErr, timedOut := runWithin(cmd, 120*time.Second)
	text := string(out)
	if timedOut {
		t.Fatalf("the scratch reel did not finish in 120s:\n%s", text)
	}
	m := regexp.MustCompile(`(?m)^pids=(.*)$`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("the reel never recorded its seat and tmux pids (err %v), so there is nothing to check:\n%s", runErr, text)
	}
	var pids []int
	for _, f := range strings.Fields(m[1]) {
		if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
			pids = append(pids, pid)
		}
	}
	// Eleven seat panes, a pane the daemon makes for itself, and the server.
	if len(pids) < 12 {
		t.Fatalf("the reel recorded %d pids, want at least 12 (eleven seats and the tmux server), so the premise does not hold:\n%s", len(pids), text)
	}
	t.Cleanup(func() { endRecorded(pids) })
	return text, pids
}

// endRecorded ends, by pid, each recorded pid that still runs and is a seat or
// a tmux server.
func endRecorded(pids []int) {
	for _, pid := range pids {
		if syscall.Kill(pid, 0) != nil {
			continue
		}
		args, _ := procargs.Read(pid)
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "secops-seat") || strings.Contains(joined, "tmux") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func runningOf(pids []int) []int {
	var alive []int
	for _, pid := range pids {
		if syscall.Kill(pid, 0) == nil {
			alive = append(alive, pid)
		}
	}
	return alive
}

// lineInt reads the integer after prefix on its own line of text, or -1.
func lineInt(text, prefix string) int {
	for _, line := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(line, prefix); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return -1
}

func TestSecopsTeardownLeavesNoSeat(t *testing.T) {
	text, pids := runSecopsReel(t, secopsTeardownScript)
	alive := runningOf(pids)
	if !strings.Contains(text, "teardown=secops_teardown\n") {
		t.Errorf("scripts/secops-reel.sh defines no secops_teardown, so the reel can only run tape_teardown, which does nothing once the daemon is gone; output:\n%s", text)
	}
	if len(alive) > 0 {
		t.Errorf("%d of %d processes the reel started still run after its teardown (pids %v): seats or the scratch tmux server outlived the reel; output:\n%s", len(alive), len(pids), alive, text)
	}
}

// The teardown ends a tmux server, so it must be sure which one. A TMUX_TMPDIR
// outside the reel's scratch directory names someone else's server, and so
// does one that only looks inside it: a symlink in the scratch directory that
// points out. Both are refused, with a status and a message, and the server
// they name survives.
func TestSecopsTeardownRefusesATmuxDirOutsideItsScratch(t *testing.T) {
	text, _ := runSecopsReel(t, secopsReelUp+`
decoy="$SCRATCH_PARENT/decoy"
mkdir -p "$decoy/real" || exit 1
( export TMUX_TMPDIR="$decoy/real"; tmux -L decoy new-session -d 'sleep 300' )
echo "decoy=$(TMUX_TMPDIR="$decoy/real" tmux -L decoy display -p '#{pid}')"
if declare -F secops_teardown >/dev/null; then echo "teardown=secops_teardown"; else echo "teardown=none"; fi
export TMUX_TMPDIR="$decoy/real"
secops_teardown >"$SCRATCH_PARENT/out-a" 2>&1; echo "status-outside=$?"
echo "message-outside=$(tr '\n' ' ' <"$SCRATCH_PARENT/out-a")"
ln -s "$decoy/real" "$TAPE_SCRATCH/link" || exit 1
export TMUX_TMPDIR="$TAPE_SCRATCH/link"
secops_teardown >"$SCRATCH_PARENT/out-b" 2>&1; echo "status-symlink=$?"
echo "message-symlink=$(tr '\n' ' ' <"$SCRATCH_PARENT/out-b")"
sleep 1
`)
	decoy := lineInt(text, "decoy=")
	if decoy > 1 {
		t.Cleanup(func() { _ = syscall.Kill(decoy, syscall.SIGKILL) })
	}
	if !strings.Contains(text, "teardown=secops_teardown\n") {
		t.Errorf("scripts/secops-reel.sh defines no secops_teardown, so there is no guard to check; output:\n%s", text)
	}
	if decoy <= 1 || syscall.Kill(decoy, 0) != nil {
		t.Errorf("the tmux server outside the reel's scratch directory (pid %d) is gone: the teardown ended a server it does not own; output:\n%s", decoy, text)
	}
	for _, k := range []string{"status-outside=", "status-symlink="} {
		if n := lineInt(text, k); n <= 0 {
			t.Errorf("%s%d: the teardown did not refuse (want a nonzero status) a TMUX_TMPDIR that is not inside its scratch directory; output:\n%s", k, n, text)
		}
	}
	for _, k := range []string{"message-outside=", "message-symlink="} {
		if !regexp.MustCompile(`(?m)^` + k + `.*TMUX_TMPDIR`).MatchString(text) {
			t.Errorf("%s: the refusal does not name TMUX_TMPDIR, so a reader cannot tell why the teardown stopped; output:\n%s", k, text)
		}
	}
}

// The teardown sweeps leftover seats by pid, and only pids the run recorded
// from its own tmux server. A process that merely looks like a seat, with the
// scratch path and the seat script name on its command line, is not the run's
// and must survive.
func TestSecopsTeardownEndsOnlyPidsItRecorded(t *testing.T) {
	text, pids := runSecopsReel(t, secopsReelUp+`
bystander_dir="$TAPE_SCRATCH/bystander"
mkdir -p "$bystander_dir" || exit 1
( cd "$bystander_dir" && exec -a "scripts/secops-seat.sh $TAPE_SCRATCH monitoring/triager" sleep 300 ) </dev/null >/dev/null 2>&1 &
echo "bystander=$!"
if declare -F secops_teardown >/dev/null; then
  echo "teardown=secops_teardown"
  secops_teardown
else
  echo "teardown=none"
  tape_teardown
fi
sleep 1
`)
	bystander := lineInt(text, "bystander=")
	if bystander > 1 {
		t.Cleanup(func() { _ = syscall.Kill(bystander, syscall.SIGKILL) })
	}
	if !strings.Contains(text, "teardown=secops_teardown\n") {
		t.Errorf("scripts/secops-reel.sh defines no secops_teardown, so there is no sweep to check; output:\n%s", text)
	}
	if bystander <= 1 || syscall.Kill(bystander, 0) != nil {
		t.Errorf("a process that only looks like a seat (pid %d) was ended: the sweep matched by name or path and not by the pids the run recorded; output:\n%s", bystander, text)
	}
	if alive := runningOf(pids); len(alive) > 0 {
		t.Errorf("%d recorded seat or tmux pids still run after the teardown (%v); output:\n%s", len(alive), alive, text)
	}
}
