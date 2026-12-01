//go:build linux

package procstat

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// slashProbeName is a comm with a slash, short enough for the kernel's 15
// character limit.
const slashProbeName = "mv/probe"

// startSlashNamedChild starts a child of this test whose comm holds a slash and
// whose name this test controls, and returns its pid once /proc shows the new
// comm. The shell waits on a background sleep instead of exec'ing it, because
// an exec resets the comm. The child and its sleep are killed at test end.
func startSlashNamedChild(t *testing.T) int {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("no bash to start a child with a slash in its comm: %v", err)
	}
	cmd := exec.Command(bash, "-c", `printf %s `+slashProbeName+` > /proc/$$/comm; sleep 20 & wait`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the probe child: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", cmd.Process.Pid))
		if err == nil && strings.TrimSuffix(string(raw), "\n") == slashProbeName {
			return cmd.Process.Pid
		}
		if time.Now().After(deadline) {
			t.Skipf("the probe child's comm never became %q here (last read %q, %v)", slashProbeName, raw, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ReadTable keeps a Linux comm with a slash whole, read from the live /proc. The
// process is this test's own child, so its name does not change between the
// table read and the check, unlike a kernel thread's. This is the end-to-end
// half that TestReadTableOnThisHost cannot cover for a name it does not control.
func TestReadTableKeepsASlashNameFromLiveProc(t *testing.T) {
	pid := startSlashNamedChild(t)
	procs, err := ReadTable()
	if err != nil {
		t.Skipf("the process table cannot be read here: %v", err)
	}
	for _, p := range procs {
		if p.PID != pid {
			continue
		}
		if p.Name != slashProbeName {
			t.Fatalf("pid %d: name %q, want %q kept whole", pid, p.Name, slashProbeName)
		}
		checkSlashName(t, p)
		return
	}
	t.Fatalf("the probe child (pid %d) is not in a table of %d processes", pid, len(procs))
}
