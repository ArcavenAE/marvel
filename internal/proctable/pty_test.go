//go:build darwin || linux

package proctable

import (
	"os/exec"
	"syscall"
	"testing"
)

// A session leader on a pty reads back with the pty as its terminal and its own
// group in the foreground: the fields the tmux driver selects a pane's foreground
// program by.
func TestListReadsTheTerminalAndForegroundGroupOfAPtyChild(t *testing.T) {
	_, slave, slavePath := openPty(t)
	cmd := exec.Command("/bin/sleep", "33")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child on the pty: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	_ = slave.Close()
	dev, err := TTYOf(slavePath)
	if err != nil || dev == 0 {
		t.Fatalf("TTYOf(%s) = %d, %v; want the pty's device", slavePath, dev, err)
	}
	var p Proc
	if !waitFor(func() bool {
		q, ok := lookup(t, pid)
		p = q
		return ok && q.Tty != 0
	}) {
		t.Fatalf("the child on %s never read with a terminal; last read %+v", slavePath, p)
	}
	if p.Tty != dev {
		t.Errorf("Proc.Tty = %d, want TTYOf(%s) = %d", p.Tty, slavePath, dev)
	}
	if p.Pgid != pid {
		t.Errorf("the session leader's Pgid = %d, want its own pid %d", p.Pgid, pid)
	}
	if p.Tpgid != p.Pgid {
		t.Errorf("Tpgid = %d, want the child's group %d (it holds the foreground)", p.Tpgid, p.Pgid)
	}
}
