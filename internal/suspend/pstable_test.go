package suspend

import (
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/arcavenae/marvel/internal/childproof"
)

// The suspend path reads the process table without ps: with no ps on PATH
// (and none that a profile would run), PSTable still lists this process under
// its parent.
func TestPSTableNeedsNoPs(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	rows, err := PSTable()
	if err != nil {
		t.Fatalf("PSTable with no ps on PATH: %v", err)
	}
	for _, r := range rows {
		if r.Pid == os.Getpid() {
			if r.Ppid != os.Getppid() {
				t.Errorf("PSTable gives this process parent %d, want %d", r.Ppid, os.Getppid())
			}
			return
		}
	}
	t.Errorf("PSTable holds %d rows and none is this process (pid %d)", len(rows), os.Getpid())
}

// A Collector wired to PSTable, with no ps on PATH, records a child of the
// pane process: the walk follows the kernel table's parent links.
func TestCollectorWalksTheKernelTable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	child := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	c := &Collector{
		// The server is this process's parent, so it is excluded from the seats.
		Server: func() (int, error) { return os.Getppid(), nil },
		Panes:  func() ([]int, error) { return []int{os.Getpid()}, nil },
		Table:  PSTable,
		Identify: func(pid int) (childproof.Identity, error) {
			return childproof.Identity{Start: fmt.Sprintf("t:%d", pid)}, nil
		},
	}
	rec, err := c.Collect()
	if err != nil {
		t.Fatalf("Collect over PSTable with no ps on PATH: %v", err)
	}
	for _, s := range rec.Seats {
		if s.Pid == child {
			return
		}
	}
	t.Errorf("the walk from pane pid %d did not return its child %d; seats = %v", os.Getpid(), child, rec.Seats)
}
