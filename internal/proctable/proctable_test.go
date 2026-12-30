package proctable

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// noPath makes every PATH lookup fail, so a reader that execs ps (or any other
// program by name) cannot find it, whether or not the host would run it.
func noPath(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

// startSleep runs /bin/sleep for the life of the test and returns its pid. The
// child is signalled by pid on cleanup.
func startSleep(t *testing.T, secs string) int {
	t.Helper()
	cmd := exec.Command("/bin/sleep", secs)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGCONT)
		_ = syscall.Kill(pid, syscall.SIGTERM)
		_ = cmd.Wait()
	})
	return pid
}

func find(procs []Proc, pid int) (Proc, bool) {
	for _, p := range procs {
		if p.Pid == pid {
			return p, true
		}
	}
	return Proc{}, false
}

func TestListHoldsThisProcessWithItsParent(t *testing.T) {
	noPath(t)
	procs, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	me, ok := find(procs, os.Getpid())
	if !ok {
		t.Fatalf("List holds %d processes and none is this one (pid %d)", len(procs), os.Getpid())
	}
	if me.Ppid != os.Getppid() {
		t.Errorf("this process's parent = %d, want %d", me.Ppid, os.Getppid())
	}
	if me.UID != uint32(os.Geteuid()) {
		t.Errorf("this process's uid = %d, want %d", me.UID, os.Geteuid())
	}
	if me.Stopped {
		t.Error("this process reads as stopped while it runs")
	}
}

func TestListNamesTheExecutableAndItsGroup(t *testing.T) {
	pid := startSleep(t, "30")
	procs, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	p, ok := find(procs, pid)
	if !ok {
		t.Fatalf("List does not hold the child sleep (pid %d)", pid)
	}
	if p.Comm != "sleep" {
		t.Errorf("Comm = %q, want sleep", p.Comm)
	}
	if p.Ppid != os.Getpid() {
		t.Errorf("the child's parent = %d, want %d", p.Ppid, os.Getpid())
	}
	if want, err := syscall.Getpgid(pid); err != nil || p.Pgid != want {
		t.Errorf("Pgid = %d, want %d (syscall.Getpgid: %v)", p.Pgid, want, err)
	}
}

func TestListReadsAStopAndItsEnd(t *testing.T) {
	pid := startSleep(t, "30")
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatalf("stop %d: %v", pid, err)
	}
	if !waitFor(func() bool { p, ok := lookup(t, pid); return ok && p.Stopped }) {
		t.Error("a SIGSTOPped child never read as Stopped")
	}
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		t.Fatalf("continue %d: %v", pid, err)
	}
	if !waitFor(func() bool { p, ok := lookup(t, pid); return ok && !p.Stopped }) {
		t.Error("a continued child still reads as Stopped")
	}
}

func lookup(t *testing.T, pid int) (Proc, bool) {
	t.Helper()
	procs, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return find(procs, pid)
}

func waitFor(cond func() bool) bool {
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return false
}

func TestArgsLinesHoldsPidAndArguments(t *testing.T) {
	noPath(t)
	pid := startSleep(t, "31")
	out, err := ArgsLines(context.Background(), func(comm string) bool { return comm == "sleep" })
	if err != nil {
		t.Fatalf("ArgsLines: %v", err)
	}
	want := strconv.Itoa(pid) + " /bin/sleep 31"
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == want {
			found = true
		}
	}
	if !found {
		t.Errorf("ArgsLines does not hold the line %q; got %q", want, out)
	}
}

func TestArgsLinesKeepsOnlyWhatMatchAccepts(t *testing.T) {
	pid := startSleep(t, "32")
	out, err := ArgsLines(context.Background(), func(comm string) bool { return comm == "no-such-program" })
	if err != nil {
		t.Fatalf("ArgsLines: %v", err)
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Errorf("ArgsLines kept lines no process matched: %q", out)
	}
	// The same list holds the child when the matcher accepts it.
	out, err = ArgsLines(context.Background(), func(comm string) bool { return comm == "sleep" })
	if err != nil || !strings.Contains(string(out), strconv.Itoa(pid)+" ") {
		t.Errorf("ArgsLines with an accepting matcher = %q, %v; want a line for pid %d", out, err, pid)
	}
}

func TestArgsLinesStopsForACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ArgsLines(ctx, func(string) bool { return true }); err == nil {
		t.Error("ArgsLines with a cancelled context returned no error")
	}
}

func TestTTYOfPathThatIsNotADeviceNamesNoDevice(t *testing.T) {
	if dev, err := TTYOf(t.TempDir()); err == nil && dev != 0 {
		t.Errorf("TTYOf(a directory) = %d, want an error or 0", dev)
	}
	if _, err := TTYOf("/dev/no-such-tty-for-marvel"); err == nil {
		t.Error("TTYOf(a missing path) returned no error")
	}
}
