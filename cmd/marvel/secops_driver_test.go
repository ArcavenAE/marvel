package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/shorttmp"
)

// The reel driver, scripts/secops-reel.sh <reel>, types each handoff into its
// seat with `marvel inject` and waits for the seat's line in $SECOPS_LOG before
// the next hop. The hops are the ratified table in
// docs/design/secops-demo-reels-hops.md, and these tests take their expected
// lines from that file, so the driver cannot drift from the table unseen.
//
// Because the driver runs `marvel inject`, it must refuse before its first
// inject unless the marvel home and socket it would reach are inside the
// reel's scratch directory: an inject that reaches a live daemon types into a
// live seat. Those cases run with a stand-in marvel that records every call, so
// "no inject ran" is read from the record and not from an exit status.

const (
	// hopsDocPath is the ratified hop table. A new sha needs a new ratification.
	hopsDocPath = "../../docs/design/secops-demo-reels-hops.md"
	hopsDocSHA  = "4ca731d0160caca221a7f594d308414f04d9116dbc78336af61be2d3c4438dd2"

	// driverRefusal is the status the driver exits with when its guard refuses.
	driverRefusal = 2
)

type hop struct {
	n    int
	key  string
	want string // the line expected in $SECOPS_LOG
}

// secopsHopTable reads the ratified table: the hops of reels 1 and 2 by reel.
// Reel 3 is reel 1 with a kill and a wait after its third hop, and adds no log
// line of its own.
func secopsHopTable(t *testing.T) map[int][]hop {
	t.Helper()
	raw, err := os.ReadFile(hopsDocPath)
	if err != nil {
		t.Fatalf("the ratified hop table cannot be read: %v", err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != hopsDocSHA {
		t.Fatalf("docs/design/secops-demo-reels-hops.md has sha256 %s, want the ratified %s; a changed table needs a new ratification", got, hopsDocSHA)
	}
	row := regexp.MustCompile("^\\| (\\d+) \\| (secops/[^ ]+) \\| `[^`]*` \\| `([^`]*)` \\|")
	tables := map[int][]hop{}
	reel := 0
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "## Reel 1"):
			reel = 1
		case strings.HasPrefix(line, "## Reel 2"):
			reel = 2
		case strings.HasPrefix(line, "## Reel 3"):
			reel = 0
		}
		if m := row.FindStringSubmatch(line); m != nil && reel != 0 {
			n, _ := strconv.Atoi(m[1])
			tables[reel] = append(tables[reel], hop{n: n, key: m[2], want: m[3]})
		}
	}
	if len(tables[1]) != 10 || len(tables[2]) != 7 {
		t.Fatalf("the hop table holds %d hops for reel 1 and %d for reel 2, want 10 and 7", len(tables[1]), len(tables[2]))
	}
	tables[3] = tables[1]
	return tables
}

func wantLog(hops []hop) string {
	var b strings.Builder
	for _, h := range hops {
		b.WriteString(h.want + "\n")
	}
	return b.String()
}

// between returns the text between a "<name>-begin" line and a "<name>-end"
// line, or false when either marker is missing.
func between(text, name string) (string, bool) {
	_, rest, ok := strings.Cut(text, name+"-begin\n")
	if !ok {
		return "", false
	}
	body, _, ok := strings.Cut(rest, name+"-end\n")
	return body, ok
}

// secopsDriverUp is the reel up to the point where its daemon and eleven
// seats run, and it leaves them running for the driver. The test driver of this
// script reads the "gate=" lines as runSecopsReel does.
const secopsDriverUp = `
gate() {
  echo "gate=$1"
  local end=$((SECONDS + 30))
  until [[ -e "$SCRATCH_PARENT/go-$1" ]]; do
    ((SECONDS < end)) || { echo "gate-timeout=$1"; exit 1; }
    sleep 0.1
  done
}
export SECOPS_DIR="$SCRATCH_PARENT/sd" SECOPS_LOG="$SCRATCH_PARENT/sd/handoff.log"
mkdir -p "$SECOPS_DIR" || exit 1
source scripts/tape-setup.sh || exit 1
echo "daemon=$TAPE_DAEMON_PID"
gate daemon
marvel work examples/secops.toml >/dev/null || { echo "work-failed"; tape_teardown; exit 1; }
end=$((SECONDS + 30))
until [[ $(marvel get sessions | grep -c ' running ') -eq 11 ]]; do
  ((SECONDS < end)) || { echo "seats-not-up"; marvel get sessions; tape_teardown; exit 1; }
  sleep 0.3
done
sock=$(basename "$(ls -d "$TMUX_TMPDIR"/tmux-*/*)")
echo "sock=$sock"
echo "pids=$(tmux -L "$sock" list-panes -a -F '#{pane_pid}' | tr '\n' ' ')"
echo "server=$(tmux -L "$sock" display -p '#{pid}')"
gate seats
if [[ -r scripts/secops-reel.sh ]]; then source scripts/secops-reel.sh; fi
`

// secopsDriverOrderScript runs reel $1 on the live scratch daemon and prints
// what the driver left: its status, how long it took, the handoff log, and for
// reel 3 the replacement's pane.
func secopsDriverOrderScript(reel int) string {
	script := secopsDriverUp + `
began=$(date +%s)
scripts/secops-reel.sh ` + strconv.Itoa(reel) + `
echo "driver-status=$?"
echo "elapsed=$(( $(date +%s) - began ))"
echo "log-begin"
cat "$SECOPS_LOG" 2>/dev/null
echo "log-end"
`
	if reel == 3 {
		script += `
echo "capture-begin"
marvel capture secops/incident-response-commander-g1-0 2>&1
echo "capture-end"
`
	}
	script += `
if declare -F secops_teardown >/dev/null; then secops_teardown; else tape_teardown; fi
sleep 1
`
	return script
}

// orderLimits is the most seconds the driver may take for each reel, measured
// with date +%s, whose resolution is one second.
var orderLimits = map[int]int{1: 15, 2: 12, 3: 25}

func TestSecopsDriverOrder(t *testing.T) {
	t.Parallel()
	tables := secopsHopTable(t)
	for _, reel := range []int{1, 2, 3} {
		t.Run("reel"+strconv.Itoa(reel), func(t *testing.T) {
			r := runSecopsReel(t, secopsDriverOrderScript(reel))
			text := r.output()
			if !strings.Contains(text, "driver-status=0\n") {
				t.Errorf("driver-status: scripts/secops-reel.sh %d must run the reel and exit 0; output:\n%s", reel, text)
			}
			// Each hop waits on the log, so a seat that answers at once costs
			// the driver a poll, not a sleep. Reel 1 has 10 hops and reel 2 has
			// 7: a driver that sleeps 2 s between hops needs 20 s and 14 s, and
			// is caught here and not by the 120 s timeout. Reel 3 adds the kill
			// and the replacement's start, which the 10 s deadline bounds.
			t.Logf("reel %d driver time: %d s, limit %d s", reel, lineInt(text, "elapsed="), orderLimits[reel])
			if limit := orderLimits[reel]; lineInt(text, "elapsed=") > limit {
				t.Errorf("order-pace: reel %d must wait on the log and not on sleeps, and it took %d s, want at most %d s; output:\n%s", reel, lineInt(text, "elapsed="), limit, text)
			}
			got, ok := between(text, "log")
			if !ok {
				t.Fatalf("the run never printed the handoff log; output:\n%s", text)
			}
			if want := wantLog(tables[reel]); got != want {
				t.Errorf("log-order: reel %d must leave exactly the ratified lines in $SECOPS_LOG, in order, byte for byte\nwant:\n%s\ngot:\n%s", reel, want, got)
			}
			if reel == 3 {
				capture, _ := between(text, "capture")
				resume := "[incident-response/commander] resuming: INC-0042 opened, owner commander"
				if !strings.Contains(capture, resume) {
					t.Errorf("reel3-resume: after the kill the replacement's pane must show %q; its pane read:\n%s", resume, capture)
				}
			}
		})
	}
}

// secopsDriverDeadlineScript runs reel 1 with a commander that never writes
// $SECOPS_LOG (testdata/secops/secops-silent.toml), after a control line shows
// the silence by effect: the seat reads the line, and the log does not gain it.
// It runs no teardown of its own: whether anything is left running is the
// driver's doing.
//
// The seat is silent by design and not stopped with SIGSTOP: a tmux pane
// process was measured not to stay stopped.
const secopsDriverDeadlineScript = secopsDriverUp + `
marvel inject secops/incident-response-commander-g1-0 'SILENT-CONTROL' --key Enter >/dev/null
sleep 1
if marvel capture secops/incident-response-commander-g1-0 | grep -qF '[incident-response/commander] SILENT-CONTROL'; then echo "control-read"; else echo "control-unread"; fi
if grep -qF 'SILENT-CONTROL' "$SECOPS_LOG" 2>/dev/null; then echo "control-logged"; else echo "control-not-logged"; fi
began=$(date +%s)
scripts/secops-reel.sh 1
echo "driver-status=$?"
echo "elapsed=$(( $(date +%s) - began ))"
echo "log-begin"
cat "$SECOPS_LOG" 2>/dev/null
echo "log-end"
`

// silentCommanderLayout swaps the commander for a seat that never writes the
// log: the manifest copy and the seat script come from testdata.
func silentCommanderLayout(root string) {
	for src, dst := range map[string]string{
		"secops-silent.toml":    filepath.Join("examples", "secops.toml"),
		"secops-seat-silent.sh": filepath.Join("scripts", "secops-seat-silent.sh"),
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", "secops", src))
		if err != nil {
			panic("the silent commander's testdata cannot be read: " + err.Error())
		}
		if err := os.WriteFile(filepath.Join(root, dst), raw, 0o755); err != nil {
			panic(err)
		}
	}
}

func TestSecopsDriverDeadline(t *testing.T) {
	t.Parallel()
	tables := secopsHopTable(t)
	r := runSecopsReelWith(t, secopsDriverDeadlineScript, silentCommanderLayout)
	text := r.output()
	if !strings.Contains(text, "control-read\n") || !strings.Contains(text, "control-not-logged\n") {
		t.Fatalf("premise: a line injected to the silent commander must reach its pane and stay out of the log, and the run showed neither as it should; output:\n%s", text)
	}
	if !strings.Contains(text, "driver-status=1\n") {
		t.Errorf("driver-status: with the commander's line never logged, scripts/secops-reel.sh 1 must exit 1; output:\n%s", text)
	}
	// Hop 2 is the commander's. The driver names the seat and the line it
	// waited for, which the table writes as the expected log line.
	want := tables[1][1].want
	if !strings.Contains(text, want) {
		t.Errorf("deadline-names-seat-and-line: the driver must print the seat and the line it waited for, %q; output:\n%s", want, text)
	}
	elapsed := lineInt(text, "elapsed=")
	if elapsed < 9 {
		t.Errorf("deadline-wait: the driver must wait the 10 s deadline before it gives up, and it ended after %d s; output:\n%s", elapsed, text)
	}
	if elapsed > 25 {
		t.Errorf("deadline-bound: the driver must end within the 10 s deadline plus the teardown, and it took %d s; output:\n%s", elapsed, text)
	}
	// The driver stopped at the missed hop: the log holds hop 1's line alone, so
	// a driver that types hops 3 to 10 past a missed wait fails here.
	if got, ok := between(text, "log"); !ok || got != tables[1][0].want+"\n" {
		t.Errorf("deadline-stops-at-the-hop: after the commander's hop is missed the log must hold hop 1's line alone, %q; it held %q", tables[1][0].want+"\n", got)
	}
	// The driver ran the teardown: nothing recorded is left running.
	var alive []int
	for end := time.Now().Add(5 * time.Second); ; {
		alive = r.running("seat", "server", "daemon")
		if len(alive) == 0 || time.Now().After(end) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(alive) > 0 {
		t.Errorf("deadline-teardown: after the deadline the driver must run secops_teardown, and these recorded pids still run: %v; output:\n%s", alive, text)
	}
}

// driverGuardRun is one run of the driver in a layout with a stand-in marvel
// that records every call.
type driverGuardRun struct {
	out    string
	status int
	calls  []string // every marvel call, one argument line each
	root   string
	home   string // the scratch HOME the reel would use
	log    string // $SECOPS_LOG as the stand-in left it
	// timedOut is set when the driver did not finish inside the limit of the run.
	timedOut bool
}

// A run of the driver makes many processes, and on a loaded host the whole run
// can take longer than any one of them should. So a run is ended when it has made
// no new marvel call for driverStall, and in any case after driverCap.
const (
	driverStall = 60 * time.Second
	driverCap   = 5 * time.Minute
)

// runWhileProgressing is runWithin with a limit that counts from the command's
// last progress: the command is ended, with everything it started, once progress
// has not grown for stall, or once limit has passed since it started. A loop that
// keeps calling is ended by limit.
func runWhileProgressing(cmd *exec.Cmd, stall, limit time.Duration, progress func() int64) (out []byte, err error, timedOut bool) {
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	// Its own process group, as in runWithin.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A process outside the group can hold the output pipe past the kill.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, err, false
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	began := time.Now()
	last, moved := progress(), began
	for {
		select {
		case err = <-done:
			return buf.Bytes(), err, false
		case now := <-tick.C:
			if n := progress(); n > last {
				last, moved = n, now
			}
			if now.Sub(moved) < stall && now.Sub(began) < limit {
				continue
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			err = <-done
			return buf.Bytes(), err, true
		}
	}
}

// runDriverGuard lays out a scratch directory and a "real-looking" marvel home
// outside it, runs `scripts/secops-reel.sh 1` with a stand-in marvel first on
// PATH, and returns what it did. env is applied over the scratch defaults, and
// a value of "-" unsets the variable.
func runDriverGuard(t *testing.T, env func(root string) map[string]string) driverGuardRun {
	t.Helper()
	run := runDriverOn(t, "1", func(cmd *exec.Cmd, calls string) ([]byte, error, bool) {
		return runWhileProgressing(cmd, driverStall, driverCap, func() int64 {
			info, err := os.Stat(calls)
			if err != nil {
				return 0
			}
			return info.Size()
		})
	}, env)
	if run.timedOut {
		t.Fatalf("the driver made no new marvel call for %s, or ran for %s:\n%s", driverStall, driverCap, run.out)
	}
	return run
}

// runDriverWith is runDriverGuard for reel and a limit of the caller's choosing:
// a run that outlasts limit is returned with timedOut set, so a test of a hung
// call fails on its own assertion and not on a harness fatal.
func runDriverWith(t *testing.T, reel string, limit time.Duration, env func(root string) map[string]string) driverGuardRun {
	t.Helper()
	return runDriverOn(t, reel, func(cmd *exec.Cmd, _ string) ([]byte, error, bool) { return runWithin(cmd, limit) }, env)
}

// runDriverOn is runDriverWith for any way of bounding the run. wait is given
// the file the stand-in marvel records its calls in.
func runDriverOn(t *testing.T, reel string, wait func(cmd *exec.Cmd, calls string) ([]byte, error, bool), env func(root string) map[string]string) driverGuardRun {
	t.Helper()
	root := shorttmp.Dir(t)
	for _, d := range []string{"scripts", "bin", "s/h/.marvel/run", "s/t", "s/sd", "real/.marvel/run", "realhome/.marvel/run", "s2/.marvel/run"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"tape-setup.sh", "secops-seat.sh", "secops-reel.sh"} {
		src, err := os.ReadFile(filepath.Join("..", "..", "scripts", f))
		if err != nil {
			t.Fatalf("scripts/%s cannot be read: %v", f, err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", f), src, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The stand-in records each call and, for an inject, appends the line the
	// seat would have logged, so a driver that waits on the log is not stuck.
	stub := `#!/bin/sh
printf '%s\n' "$*" >>"$CALLS"
if [ "$HANG" = "$1" ] || { [ "$1" = inject ] && [ "$HANG" = "inject:$2" ]; }; then exec sleep 60; fi
if [ "$1" = capture ]; then printf '%s\n' "$PANE_TEXT"; fi
if [ "$1" = "${REWRITE_ON:-stop}" ] && [ -n "$REWRITE" ]; then printf '%s' "$REWRITE_TEXT" >"$REWRITE"; fi
if [ "$FAIL" = "$1" ]; then exit 1; fi
if [ "$1" = inject ] && [ "$2" != "$SILENT" ]; then
	k=${2#secops/}
	k=${k%-g1-0}
	printf '[%s/%s] %s\n' "${k%-*}" "${k##*-}" "$3" >>"$SECOPS_LOG"
fi
`
	if err := os.WriteFile(filepath.Join(root, "bin", "marvel"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(root, "s")
	base := map[string]string{
		"PATH":         filepath.Join(root, "bin") + ":" + os.Getenv("PATH"),
		"HOME":         filepath.Join(scratch, "h"),
		"TAPE_SCRATCH": scratch,
		"TMUX_TMPDIR":  filepath.Join(scratch, "t"),
		"SECOPS_DIR":   filepath.Join(scratch, "sd"),
		"SECOPS_LOG":   filepath.Join(scratch, "sd", "handoff.log"),
		"CALLS":        filepath.Join(root, "calls.log"),
	}
	for k, v := range env(root) {
		if v == "-" {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	cmd := exec.Command("bash", "-c", "scripts/secops-reel.sh "+reel)
	cmd.Dir = root
	for k, v := range base {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err, timedOut := wait(cmd, filepath.Join(root, "calls.log"))
	status := 0
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		status = exit.ExitCode()
	case timedOut:
	default:
		t.Fatalf("the driver could not run: %v", err)
	}
	run := driverGuardRun{out: string(out), status: status, root: root, home: base["HOME"], timedOut: timedOut}
	if logged, err := os.ReadFile(base["SECOPS_LOG"]); err == nil {
		run.log = string(logged)
	}
	if rec, err := os.ReadFile(filepath.Join(root, "calls.log")); err == nil {
		run.calls = strings.Split(strings.TrimSpace(string(rec)), "\n")
		if len(run.calls) == 1 && run.calls[0] == "" {
			run.calls = nil
		}
	}
	return run
}

// passes is the control: a layout whose marvel home and socket are inside
// TAPE_SCRATCH passes the guard and the driver injects, so a refusal in the
// same test is the guard's and not a script that does nothing. Each refusal
// test runs it first, so a run of that test cannot pass without it.
func (g driverGuardRun) passes(t *testing.T) {
	t.Helper()
	if g.status != 0 {
		t.Errorf("guard-control-status: a reel whose marvel home and socket are inside TAPE_SCRATCH must run and exit 0, and it exited %d; output:\n%s", g.status, g.out)
	}
	injects := 0
	for _, c := range g.calls {
		if strings.HasPrefix(c, "inject ") {
			injects++
		}
	}
	if injects != 10 {
		t.Errorf("guard-control-injects: reel 1 has 10 hops and the stand-in must record 10 injects, it recorded %d: %q", injects, g.calls)
	}
	if len(g.calls) > 0 && !strings.HasPrefix(g.calls[0], "inject secops/monitoring-triager-g1-0 ") {
		t.Errorf("guard-control-first: the first call must be the triager's inject, it was %q", g.calls[0])
	}
}

// refused checks one refusal: status 2, a message naming the variable and
// TAPE_SCRATCH, and no marvel call of any kind in the stand-in's record.
func (g driverGuardRun) refused(t *testing.T, variable string) {
	t.Helper()
	if g.status != driverRefusal {
		t.Errorf("guard-status: the driver must refuse with status %d, and it exited %d; output:\n%s", driverRefusal, g.status, g.out)
	}
	if !strings.Contains(g.out, variable) || !strings.Contains(g.out, "TAPE_SCRATCH") {
		t.Errorf("guard-message: the refusal must name %s and TAPE_SCRATCH; output:\n%s", variable, g.out)
	}
	if len(g.calls) > 0 {
		t.Errorf("guard-no-inject: the driver must make no marvel call before it refuses, and the stand-in recorded %d: %q", len(g.calls), g.calls)
	}
}

func TestSecopsDriverRefusesAHomeOutsideScratch(t *testing.T) {
	cases := []struct {
		name string
		env  func(root string) map[string]string
	}{
		{"marvel home outside", func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": filepath.Join(root, "real", ".marvel")}
		}},
		{"home outside, marvel home unset", func(root string) map[string]string {
			return map[string]string{"HOME": filepath.Join(root, "realhome")}
		}},
		{"marvel home beside the scratch directory, with the same name prefix", func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": filepath.Join(root, "s2", ".marvel")}
		}},
		{"marvel home a link into the scratch directory that leads out", func(root string) map[string]string {
			if err := os.Symlink(filepath.Join(root, "real", ".marvel"), filepath.Join(root, "s", "link")); err != nil {
				t.Fatal(err)
			}
			return map[string]string{"MARVEL_HOME": filepath.Join(root, "s", "link")}
		}},
	}
	t.Run("control: marvel home inside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_HOME": filepath.Join(root, "s", "h", ".marvel")}
		}).passes(t)
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, c.env).refused(t, "MARVEL_HOME")
		})
	}
}

func TestSecopsDriverRefusesASocketOutsideScratch(t *testing.T) {
	cases := []struct {
		name string
		env  func(root string) map[string]string
	}{
		{"socket outside", func(root string) map[string]string {
			return map[string]string{"MARVEL_SOCKET": filepath.Join(root, "real", ".marvel", "run", "marvel.sock")}
		}},
		{"socket beside the scratch directory, with the same name prefix", func(root string) map[string]string {
			return map[string]string{"MARVEL_SOCKET": filepath.Join(root, "s2", ".marvel", "run", "marvel.sock")}
		}},
		{"socket a link into the scratch directory that leads out", func(root string) map[string]string {
			if err := os.Symlink(filepath.Join(root, "real", ".marvel", "run"), filepath.Join(root, "s", "runlink")); err != nil {
				t.Fatal(err)
			}
			return map[string]string{"MARVEL_SOCKET": filepath.Join(root, "s", "runlink", "marvel.sock")}
		}},
	}
	t.Run("control: socket inside scratch", func(t *testing.T) {
		runDriverGuard(t, func(root string) map[string]string {
			return map[string]string{"MARVEL_SOCKET": filepath.Join(root, "s", "h", ".marvel", "run", "marvel.sock")}
		}).passes(t)
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runDriverGuard(t, c.env).refused(t, "MARVEL_SOCKET")
		})
	}
}

// The deadline against stand-ins, with no daemon: the stand-in marvel never
// logs the commander's line. The driver must wait the 10 s deadline, name the
// seat and the line, run the teardown, and exit 1. The teardown must ask marvel
// to stop and end the recorded daemon pid (a sleep the test started), and it
// must reach the scratch tmux server's pane: the stand-in tmux reports one pane
// pid (another sleep), which the teardown ends, or, where it cannot prove the
// pid is the reel's own, names in its "left running" line. A driver that calls
// only tape_teardown does neither.
func TestSecopsDriverDeadlineOnASilentSeat(t *testing.T) {
	t.Parallel()
	tables := secopsHopTable(t)
	daemon := exec.Command("sleep", "60")
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { _ = daemon.Wait(); close(gone) }()
	t.Cleanup(func() { _ = daemon.Process.Kill() })
	pane := exec.Command("sleep", "60")
	if err := pane.Start(); err != nil {
		t.Fatal(err)
	}
	paneGone := make(chan struct{})
	go func() { _ = pane.Wait(); close(paneGone) }()
	t.Cleanup(func() { _ = pane.Process.Kill() })

	began := time.Now()
	g := runDriverGuard(t, func(root string) map[string]string {
		// A scratch tmux socket under TMUX_TMPDIR, and a tmux that reports the pane.
		if err := os.MkdirAll(filepath.Join(root, "s", "t", "tmux-0"), 0o755); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", filepath.Join(root, "s", "t", "tmux-0", "default"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		tmux := "#!/bin/sh\ncase \"$*\" in *list-panes*) echo \"$PANE_PID\" ;; esac\n"
		if err := os.WriteFile(filepath.Join(root, "bin", "tmux"), []byte(tmux), 0o755); err != nil {
			t.Fatal(err)
		}
		// A proc root that proves both start times, so the teardown has the record
		// it needs to end each pid on any host, with or without a /proc.
		procRoot := filepath.Join(root, "proc")
		fakeProc(t, procRoot, daemon.Process.Pid, "4242")
		fakeProc(t, procRoot, pane.Process.Pid, "4243")
		return map[string]string{
			"SECOPS_PROC_ROOT":   procRoot,
			"PANE_PID":           strconv.Itoa(pane.Process.Pid),
			"SILENT":             "secops/incident-response-commander-g1-0",
			"TAPE_DAEMON_PID":    strconv.Itoa(daemon.Process.Pid),
			"TAPE_TEARDOWN_WAIT": "1",
		}
	})
	took := time.Since(began)
	if g.status != 1 {
		t.Errorf("driver-status: with the commander's line never logged, scripts/secops-reel.sh 1 must exit 1, and it exited %d; output:\n%s", g.status, g.out)
	}
	want := tables[1][1].want
	if !strings.Contains(g.out, want) || !strings.Contains(g.out, "secops/incident-response-commander-g1-0") {
		t.Errorf("deadline-names-seat-and-line: the driver must print the seat and the line it waited for, %q; output:\n%s", want, g.out)
	}
	if took < 10*time.Second {
		t.Errorf("deadline-wait: the driver must wait the 10 s deadline before it gives up, and it ended after %s; output:\n%s", took.Round(100*time.Millisecond), g.out)
	}
	if took > 25*time.Second {
		t.Errorf("deadline-bound: the driver must end within the 10 s deadline plus the teardown, and it took %s", took.Round(100*time.Millisecond))
	}
	var injects int
	for _, c := range g.calls {
		if strings.HasPrefix(c, "inject ") {
			injects++
		}
	}
	if injects != 2 {
		t.Errorf("deadline-stops-at-the-hop: the driver must stop at the silent hop after 2 injects (the triager's, then the commander's), and the stand-in recorded %d: %q", injects, g.calls)
	}
	if g.log != tables[1][0].want+"\n" {
		t.Errorf("deadline-stops-at-the-hop: after the commander's hop is missed the log must hold hop 1's line alone, %q; it held %q", tables[1][0].want+"\n", g.log)
	}
	if !slices.Contains(g.calls, "stop --teardown") {
		t.Errorf("deadline-teardown: the driver must ask marvel to stop its seats after the deadline; calls: %q", g.calls)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Errorf("deadline-teardown: the driver must end the recorded daemon pid %d after the deadline, and it still runs", daemon.Process.Pid)
	}
	select {
	case <-paneGone:
	case <-time.After(5 * time.Second):
		leftRunning := regexp.MustCompile(`left running[^\n]*[ :]` + strconv.Itoa(pane.Process.Pid) + `( |\n|$)`)
		if !leftRunning.MatchString(g.out) {
			t.Errorf("deadline-teardown-pane: the teardown must end the scratch tmux server's pane pid %d or name it in its \"left running\" line, and it did neither; output:\n%s", pane.Process.Pid, g.out)
		}
	}
}

// The limit on a driver run counts from its last marvel call, so a slow host
// does not end a run that is still going, while a silent one and an endless one
// are both ended.
func TestRunWhileProgressingCountsFromTheLastProgress(t *testing.T) {
	t.Parallel()
	const stall = 10 * time.Second
	cases := []struct {
		name, script string
		limit        time.Duration
		timedOut     bool
	}{
		// 14 steps of a second each outlast the stall limit as a whole.
		{"slow but going", `for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14; do echo x >>"$0"; sleep 1; done`, 2 * time.Minute, false},
		{"silent", `echo x >>"$0"; sleep 60`, 2 * time.Minute, true},
		{"endless", `end=$((SECONDS + 60)); while ((SECONDS < end)); do echo x >>"$0"; sleep 1; done`, 15 * time.Second, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := filepath.Join(t.TempDir(), "calls")
			out, err, timedOut := runWhileProgressing(exec.Command("bash", "-c", c.script, f), stall, c.limit, func() int64 {
				info, err := os.Stat(f)
				if err != nil {
					return 0
				}
				return info.Size()
			})
			if timedOut != c.timedOut {
				t.Errorf("timedOut = %v, want %v (err %v, output %q)", timedOut, c.timedOut, err, out)
			}
		})
	}
}
