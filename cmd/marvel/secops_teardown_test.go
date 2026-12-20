package main

import (
	"bufio"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/childproof"
	"github.com/arcavenae/marvel/internal/shorttmp"
)

// A secops reel starts a scratch daemon, applies examples/secops.toml and
// types into eleven seats. When a wait runs out, or the daemon dies, the
// driver ends the reel through secops_teardown (scripts/secops-reel.sh), and
// nothing may be left running: a seat that outlives its reel holds a pane on
// the scratch tmux server and a later reel reads its lines.
//
// Teardown runs `marvel stop --teardown` and then ends the scratch tmux
// server. At f1993d0d the first step alone leaves nothing alive within a
// second, because the seat traps HUP and the server exits with its last pane.
// The case that still leaks is a daemon that is already gone. Then there is
// nobody to ask, tape_teardown sees no live daemon and does nothing, and the
// seats and the scratch tmux server keep running. These tests kill the daemon
// with KILL, run the teardown, and expect every seat pane and the tmux server
// to be gone. They check the processes the reel recorded: the seat panes, the
// daemon's own pane and the tmux server, not every process of the scratch dir.

// secopsRefusal is the status secops_teardown returns when it refuses to touch
// a tmux server it cannot show is its own. Pinned, so a missing command (127)
// or any other failure does not read as a refusal.
const secopsRefusal = 2

// secopsReelUp is the reel up to the point where its daemon is gone. The
// driver of the test reads the "gate=" lines: at each one it records the
// identity of every pid printed so far, then lets the script go on. A pid is
// then ended by a cleanup only while it is still the process that was
// recorded, by its start time and its arguments, and never by a name match.
const secopsReelUp = `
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

// reelRun is one run of a scratch reel and the processes it recorded.
type reelRun struct {
	t      *testing.T
	prober *childproof.Prober
	mu     sync.Mutex
	text   strings.Builder
	proved map[string][]childproof.Child // by label: daemon, seat, server, decoy, bystander
	sock   string
	issues []string
}

func (r *reelRun) output() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String()
}

// record reads the identity of pid now and keeps it under label.
func (r *reelRun) record(label string, pid int) {
	id, err := r.prober.Identify(pid)
	if err != nil {
		r.issues = append(r.issues, label+" pid "+strconv.Itoa(pid)+" could not be identified when recorded: "+err.Error())
		return
	}
	if label == "server" && !slices.Contains(id.Argv, r.sock) {
		r.issues = append(r.issues, "the tmux server pid "+strconv.Itoa(pid)+" does not carry the recorded socket "+r.sock+" in its arguments: "+strings.Join(id.Argv, " "))
		return
	}
	child, err := r.prober.Prove(pid, id)
	if err != nil {
		r.issues = append(r.issues, label+" pid "+strconv.Itoa(pid)+" could not be proved when recorded: "+err.Error())
		return
	}
	r.proved[label] = append(r.proved[label], child)
}

// running lists the pids under the given labels that are still the recorded
// process.
func (r *reelRun) running(labels ...string) []int {
	var pids []int
	for _, l := range labels {
		for _, c := range r.proved[l] {
			if r.prober.Same(c) {
				pids = append(pids, c.Pid())
			}
		}
	}
	return pids
}

// endAll ends, by pid, each recorded process that is still the one recorded.
func (r *reelRun) endAll() {
	for _, cs := range r.proved {
		for _, c := range cs {
			if r.prober.Same(c) {
				_ = r.prober.Signal(c, syscall.SIGKILL, false)
			}
		}
	}
}

var reelPidLine = regexp.MustCompile(`^(daemon|server|decoy|bystander)=(\d+)$`)

// handle reads one line of the script's output and acts on it.
func (r *reelRun) handle(line, scratch string) {
	switch {
	case strings.HasPrefix(line, "sock="):
		r.sock = strings.TrimPrefix(line, "sock=")
	case strings.HasPrefix(line, "pids="):
		for _, f := range strings.Fields(strings.TrimPrefix(line, "pids=")) {
			if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
				r.record("seat", pid)
			}
		}
	case reelPidLine.MatchString(line):
		m := reelPidLine.FindStringSubmatch(line)
		if pid, err := strconv.Atoi(m[2]); err == nil && pid > 1 {
			r.record(m[1], pid)
		}
	case strings.HasPrefix(line, "gate="):
		if err := os.WriteFile(filepath.Join(scratch, "go-"+strings.TrimPrefix(line, "gate=")), nil, 0o644); err != nil {
			r.issues = append(r.issues, "cannot open the gate "+line+": "+err.Error())
		}
	}
}

// runSecopsReel builds the scratch layout, runs script in it under bash, and
// returns the run with what it recorded. The layout is short, and the scratch
// directory the daemon lives in is made under /tmp: a harness socket path under
// a long default TMPDIR (a macOS /var/folders path) runs past the 104 byte
// limit and the seats never start.
func runSecopsReel(t *testing.T, script string) *reelRun {
	t.Helper()
	return runSecopsReelWith(t, script, nil)
}

// runSecopsReelWith is runSecopsReel with a hook that changes the layout after
// the real scripts and manifest are copied in, so a test can swap one seat.
func runSecopsReelWith(t *testing.T, script string, layout func(root string)) *reelRun {
	t.Helper()
	root := shorttmp.Dir(t)
	tapeParent, err := os.MkdirTemp("/tmp", "sx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tapeParent) })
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
	if layout != nil {
		layout(root)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "marvel-simulator"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(root, "bin", "marvel"), "../../cmd/marvel")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("cannot build marvel for the scratch reel: %v\n%s", err, out)
	}

	r := &reelRun{t: t, prober: childproof.New(), proved: map[string][]childproof.Child{}}
	t.Cleanup(r.endAll)

	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = root
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + root,
		"SCRATCH_PARENT=" + root,
		"TAPE_SCRATCH_PARENT=" + tapeParent,
	}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	cmd.WaitDelay = 5 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			r.mu.Lock()
			r.text.WriteString(line + "\n")
			r.mu.Unlock()
			r.handle(line, root)
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		t.Logf("the reel script ended: %v", err)
	case <-time.After(120 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Logf("the reel script ended after the kill: %v", <-done)
		_ = pw.Close()
		<-read
		t.Fatalf("the scratch reel did not finish in 120s:\n%s", r.output())
	}
	_ = pw.Close()
	<-read
	for _, issue := range r.issues {
		t.Errorf("%s", issue)
	}
	// Eleven seat panes and a pane the daemon makes for itself.
	if got := len(r.proved["seat"]); got < 12 {
		t.Fatalf("the reel recorded %d seat panes, want at least 12, so the premise (eleven running seats and a tmux server) does not hold:\n%s", got, r.output())
	}
	if len(r.proved["server"]) != 1 {
		t.Fatalf("the reel recorded no tmux server to check:\n%s", r.output())
	}
	return r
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
	r := runSecopsReel(t, secopsTeardownScript)
	text := r.output()
	if !strings.Contains(text, "teardown=secops_teardown\n") {
		t.Errorf("scripts/secops-reel.sh defines no secops_teardown, so the reel can only run tape_teardown, which does nothing once the daemon is gone; output:\n%s", text)
	}
	if alive := r.running("seat", "server"); len(alive) > 0 {
		t.Errorf("%d seat or tmux processes the reel started still run after its teardown (pids %v): seats or the scratch tmux server outlived the reel; output:\n%s", len(alive), alive, text)
	}
}

// The teardown ends a tmux server, so it must be sure which one. A TMUX_TMPDIR
// outside the reel's scratch directory names someone else's server (the decoy
// is a sibling of it, so a check against the scratch directory's parent
// fails too), and so does one that only looks inside it: a symlink in the scratch directory that
// points out. Both are refused with status 2 and a message that names
// TMUX_TMPDIR, and the server they name survives.
func TestSecopsTeardownRefusesATmuxDirOutsideItsScratch(t *testing.T) {
	r := runSecopsReel(t, secopsReelUp+`
decoy_dir="$(dirname "$TAPE_SCRATCH")/decoy"
mkdir -p "$decoy_dir/real" || exit 1
( export TMUX_TMPDIR="$decoy_dir/real"; tmux -L decoy new-session -d 'sleep 300' )
echo "decoy=$(TMUX_TMPDIR="$decoy_dir/real" tmux -L decoy display -p '#{pid}')"
gate decoy
if declare -F secops_teardown >/dev/null; then echo "teardown=secops_teardown"; else echo "teardown=none"; fi
export TMUX_TMPDIR="$decoy_dir/real"
secops_teardown >"$SCRATCH_PARENT/out-a" 2>&1; echo "status-outside=$?"
echo "message-outside=$(tr '\n' ' ' <"$SCRATCH_PARENT/out-a")"
ln -s "$decoy_dir/real" "$TAPE_SCRATCH/link" || exit 1
export TMUX_TMPDIR="$TAPE_SCRATCH/link"
secops_teardown >"$SCRATCH_PARENT/out-b" 2>&1; echo "status-symlink=$?"
echo "message-symlink=$(tr '\n' ' ' <"$SCRATCH_PARENT/out-b")"
sleep 1
`)
	text := r.output()
	if !strings.Contains(text, "teardown=secops_teardown\n") {
		t.Errorf("scripts/secops-reel.sh defines no secops_teardown, so there is no guard to check; output:\n%s", text)
	}
	if len(r.proved["decoy"]) != 1 {
		t.Fatalf("the test recorded no decoy tmux server:\n%s", text)
	}
	if alive := r.running("decoy"); len(alive) != 1 {
		t.Errorf("the tmux server outside the reel's scratch directory is gone: the teardown ended a server it does not own; output:\n%s", text)
	}
	for _, k := range []string{"status-outside=", "status-symlink="} {
		if n := lineInt(text, k); n != secopsRefusal {
			t.Errorf("%s%d: the teardown did not refuse with status %d a TMUX_TMPDIR that is not inside its scratch directory; output:\n%s", k, n, secopsRefusal, text)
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
	r := runSecopsReel(t, secopsReelUp+`
bystander_dir="$TAPE_SCRATCH/bystander"
mkdir -p "$bystander_dir" || exit 1
( cd "$bystander_dir" && exec -a "scripts/secops-seat.sh $TAPE_SCRATCH monitoring/triager" sleep 300 ) </dev/null >/dev/null 2>&1 &
sleep 0.5 # the subshell has exec'd the sleep before its identity is read
echo "bystander=$!"
gate bystander
if declare -F secops_teardown >/dev/null; then
  echo "teardown=secops_teardown"
  secops_teardown
else
  echo "teardown=none"
  tape_teardown
fi
sleep 1
`)
	text := r.output()
	if !strings.Contains(text, "teardown=secops_teardown\n") {
		t.Errorf("scripts/secops-reel.sh defines no secops_teardown, so there is no sweep to check; output:\n%s", text)
	}
	if len(r.proved["bystander"]) != 1 {
		t.Fatalf("the test recorded no bystander process:\n%s", text)
	}
	if alive := r.running("bystander"); len(alive) != 1 {
		t.Errorf("a process that only looks like a seat was ended: the sweep matched by name or path and not by the pids the run recorded; output:\n%s", text)
	}
	if alive := r.running("seat", "server"); len(alive) > 0 {
		t.Errorf("%d recorded seat or tmux pids still run after the teardown (%v); output:\n%s", len(alive), alive, text)
	}
}

// The sweep ends a recorded pid only while it is still the process recorded: a
// pid freed when its seat died can be reused by anything on the host, and a
// KILL to it would land on a stranger. secops_end_recorded takes the pid, the
// start time recorded for it and, for a tmux server, the -L socket recorded. A
// bystander stands in for the reused pid; the readers of start time and
// arguments are replaced by functions that read a file, so the test needs no
// ps and no pid reuse.
func TestSecopsEndRecordedChecksTheStartTime(t *testing.T) {
	root := shorttmp.Dir(t)
	reel, err := os.ReadFile(filepath.Join("..", "..", "scripts", "secops-reel.sh"))
	if err != nil {
		t.Fatalf("scripts/secops-reel.sh cannot be read: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "secops-reel.sh"), reel, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `
source ./secops-reel.sh
if ! declare -F secops_end_recorded >/dev/null; then echo "defined=no"; exit 0; fi
echo "defined=yes"
secops_proc_start() { cat "$PWD/start"; }
secops_proc_args() { cat "$PWD/args"; }
# end_if_running ends one of this shell's own background jobs, and only while
# the shell's job table still lists it as running, so a pid the shell has
# already reaped, and the host may have reused, is never signalled.
end_if_running() {
  case " $(jobs -rp | tr '\n' ' ') " in *" $1 "*) kill -KILL "$1" 2>/dev/null ;; esac
}
check() { # name, recorded start, recorded sock, expected: ended|kept
  local pid
  sleep 300 </dev/null >/dev/null 2>&1 &
  pid=$!
  sleep 0.3
  echo "pid=$pid" >>"$PWD/pids"
  secops_end_recorded "$pid" "$2" "$3" >/dev/null 2>&1
  sleep 0.3
  if kill -0 "$pid" 2>/dev/null; then echo "$1=kept"; else echo "$1=ended"; fi
  end_if_running "$pid"
}
echo "tmux -u -L marvel-abc new-session" >"$PWD/args"
echo "A" >"$PWD/start"
check same-start A "" ended
check reused-start B "" kept
echo "" >"$PWD/start"
check start-unreadable-now A "" kept
echo "A" >"$PWD/start"
check server-with-its-socket A marvel-abc ended
check server-without-its-socket A marvel-other kept
check nothing-recorded "" "" kept
# A recorded process that traps TERM, changes the start the stub reports (as a
# pid reused during the wait would) and keeps running. The sweep must read the
# start again before it sends KILL, and so keep it.
echo "A" >"$PWD/start"
( trap 'echo B >"$PWD/start"' TERM; while :; do sleep 0.1; done ) </dev/null >/dev/null 2>&1 &
trapper=$!
sleep 0.3
secops_end_recorded "$trapper" A "" >/dev/null 2>&1
sleep 0.3
if kill -0 "$trapper" 2>/dev/null; then echo "start-changes-after-term=kept"; else echo "start-changes-after-term=ended"; fi
end_if_running "$trapper"
`)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root}
	out, runErr, timedOut := runWithin(cmd, 60*time.Second)
	text := string(out)
	if timedOut {
		t.Fatalf("the check did not finish in 60s:\n%s", text)
	}
	if runErr != nil {
		t.Logf("the check script ended: %v", runErr)
	}
	if !strings.Contains(text, "defined=yes\n") {
		t.Fatalf("scripts/secops-reel.sh defines no secops_end_recorded, so the sweep has no check that a pid is still the process recorded; output:\n%s", text)
	}
	for _, c := range []struct{ name, want string }{
		{"same-start", "ended"},
		{"reused-start", "kept"},
		{"start-unreadable-now", "kept"},
		{"server-with-its-socket", "ended"},
		{"server-without-its-socket", "kept"},
		{"nothing-recorded", "kept"},
		{"start-changes-after-term", "kept"},
	} {
		if !strings.Contains(text, c.name+"="+c.want+"\n") {
			t.Errorf("%s: want the process %s; output:\n%s", c.name, c.want, text)
		}
	}
}

// ps's lstart has whole-second resolution, so on a host with no /proc a pid
// reused within the same second as the recorded one reads as the same process,
// and would take the TERM and the KILL. The sweep therefore acts only where
// /proc gives a start time. Here SECOPS_PROC_ROOT points at an empty directory
// to stand for a host with no /proc, and a stand-in ps answers the same lstart
// for every pid, as a reuse within one second would. The readers must give
// nothing, the sweep must keep the process, and the teardown must name the
// pids it left running. The teardown itself is run on the same empty root,
// over a stand-in tmux that reports one pane pid and one server pid: it must
// name both on stderr and leave both alive.
func TestSecopsSweepFailsClosedWithoutProc(t *testing.T) {
	root := shorttmp.Dir(t)
	reel, err := os.ReadFile(filepath.Join("..", "..", "scripts", "secops-reel.sh"))
	if err != nil {
		t.Fatalf("scripts/secops-reel.sh cannot be read: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "secops-reel.sh"), reel, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"bin", "noproc", "tt/tmux-0"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A listening socket for the teardown to find under TMUX_TMPDIR.
	ln, err := net.Listen("unix", filepath.Join(root, "tt", "tmux-0", "default"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	tmuxStub := "#!/bin/sh\ncase \"$*\" in *list-panes*) echo \"$SECOPS_TEST_PANE\" ;; *display*) echo \"$SECOPS_TEST_SERVER\" ;; esac\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "tmux"), []byte(tmuxStub), 0o755); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\ncase \"$*\" in *lstart*) echo 'Sat Dec 20 02:00:00 2026' ;; *) echo 'tmux -u -L marvel-abc' ;; esac\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "ps"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `
source ./secops-reel.sh
if ! declare -F secops_report_left >/dev/null; then echo "defined=no"; exit 0; fi
echo "defined=yes"
export SECOPS_PROC_ROOT="$PWD/noproc"
export PATH="$PWD/bin:$PATH"
sleep 300 </dev/null >/dev/null 2>&1 &
pid=$!
sleep 0.3
echo "start=[$(secops_proc_start "$pid")]"
secops_end_recorded "$pid" "Sat Dec 20 02:00:00 2026" "" >/dev/null 2>&1
echo "status=$?"
sleep 0.3
if kill -0 "$pid" 2>/dev/null; then echo "process=kept"; else echo "process=ended"; fi
echo "pid=$pid"
echo "report=$(secops_report_left "$pid" 999999 2>&1 | tr '\n' ' ')"
if kill -0 "$pid" 2>/dev/null; then echo "after-report=kept"; else echo "after-report=ended"; fi
sleep 300 </dev/null >/dev/null 2>&1 &
pane=$!
sleep 300 </dev/null >/dev/null 2>&1 &
server=$!
sleep 0.3
export SECOPS_TEST_PANE=$pane SECOPS_TEST_SERVER=$server TAPE_SCRATCH="$PWD" TMUX_TMPDIR="$PWD/tt"
echo "pane=$pane"
echo "server=$server"
secops_teardown 2>"$PWD/td.err" >/dev/null
echo "td-status=$?"
echo "td-err=$(tr '\n' ' ' <"$PWD/td.err")"
if kill -0 "$pane" 2>/dev/null; then echo "td-pane=kept"; else echo "td-pane=ended"; fi
if kill -0 "$server" 2>/dev/null; then echo "td-server=kept"; else echo "td-server=ended"; fi
for j in "$pid" "$pane" "$server"; do
  case " $(jobs -rp | tr '\n' ' ') " in *" $j "*) kill -KILL "$j" 2>/dev/null ;; esac
done
`)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root}
	out, _, timedOut := runWithin(cmd, 60*time.Second)
	text := string(out)
	if timedOut {
		t.Fatalf("the check did not finish in 60s:\n%s", text)
	}
	if !strings.Contains(text, "defined=yes\n") {
		t.Fatalf("scripts/secops-reel.sh defines no secops_report_left, so a host with no /proc has no way to say which pids the teardown left; output:\n%s", text)
	}
	if !strings.Contains(text, "start=[]\n") {
		t.Errorf("start-time-reader: with no /proc the reader must give nothing, and not ps's one-second lstart; output:\n%s", text)
	}
	if !strings.Contains(text, "process=kept\n") {
		t.Errorf("no-proc-sweep: with no /proc the sweep must keep the process, and it was ended on a one-second lstart; output:\n%s", text)
	}
	pidOf := func(key string) string {
		m := regexp.MustCompile(`(?m)^` + key + `=(\d+)$`).FindStringSubmatch(text)
		if m == nil {
			return ""
		}
		return m[1]
	}
	livePid := pidOf("pid")
	if livePid == "" || !regexp.MustCompile(`(?m)^report=.*left running.*[ :]`+livePid+`( |$)`).MatchString(text) {
		t.Errorf("report-names-pid: the report must name the live pid %q it left running; output:\n%s", livePid, text)
	}
	pane, server := pidOf("pane"), pidOf("server")
	errLine := regexp.MustCompile(`(?m)^td-err=(.*)$`).FindStringSubmatch(text)
	named := func(pid string) bool {
		return pid != "" && errLine != nil && regexp.MustCompile(`(^|[ :])`+pid+`( |$)`).MatchString(errLine[1])
	}
	if !named(pane) || !named(server) {
		t.Errorf("teardown-report: with no /proc the teardown must name the pane pid %q and the server pid %q it left running on stderr; output:\n%s", pane, server, text)
	}
	if !strings.Contains(text, "td-pane=kept\n") || !strings.Contains(text, "td-server=kept\n") {
		t.Errorf("teardown-keeps: with no /proc the teardown must signal neither the pane pid nor the server pid; output:\n%s", text)
	}
	if !regexp.MustCompile(`(?m)^report=.*left running.*`).MatchString(text) || strings.Contains(text, "999999") || !strings.Contains(text, "after-report=kept\n") {
		t.Errorf("no-proc-report: the teardown must name the pids it left running that are still alive (and not a dead one), and signal none; output:\n%s", text)
	}
}
