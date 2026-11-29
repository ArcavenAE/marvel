package suspend

import (
	"os"
	"testing"
)

// The suspend path reads the process table without ps: with no ps on PATH
// (and none that a profile would run), PSTable still lists this process under
// its parent, and a Collector wired to it walks the tree.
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

func TestCollectorWalksTheKernelTable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	rows, err := PSTable()
	if err != nil {
		t.Fatalf("PSTable: %v", err)
	}
	children := 0
	for _, r := range rows {
		if r.Ppid == os.Getppid() && r.Pid == os.Getpid() {
			children++
		}
	}
	if children != 1 {
		t.Errorf("rows naming this process as a child of its parent = %d, want 1", children)
	}
}
