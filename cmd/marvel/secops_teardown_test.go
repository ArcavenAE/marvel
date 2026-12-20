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
const secopsTeardownScript = `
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
if declare -F secops_teardown >/dev/null; then
  echo "teardown=secops_teardown"
  secops_teardown
else
  echo "teardown=none"
  tape_teardown
fi
sleep 1
`

func TestSecopsTeardownLeavesNoSeat(t *testing.T) {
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

	cmd := exec.Command("bash", "-c", secopsTeardownScript)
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
	var alive []int
	for _, pid := range pids {
		if syscall.Kill(pid, 0) == nil {
			alive = append(alive, pid)
		}
	}
	t.Cleanup(func() {
		for _, pid := range alive {
			args, _ := procargs.Read(pid)
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "secops-seat") || strings.Contains(joined, "tmux") {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	if !strings.Contains(text, "teardown=secops_teardown\n") {
		t.Errorf("scripts/secops-reel.sh defines no secops_teardown, so the reel can only run tape_teardown, which does nothing once the daemon is gone; output:\n%s", text)
	}
	if len(alive) > 0 {
		t.Errorf("%d of %d processes the reel started still run after its teardown (pids %v): seats or the scratch tmux server outlived the reel; output:\n%s", len(alive), len(pids), alive, text)
	}
}
