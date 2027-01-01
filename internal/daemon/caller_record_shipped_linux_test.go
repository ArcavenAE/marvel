package daemon

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/procargs"
)

// The shipped reader gives an error for a process that exited and was not
// waited for. Some kernels give an empty environment, others refuse the read.
// Where the read is refused this passes with the plain reader too, and
// TestShippedMarkerReaderIsTheStrictOne is what tells the two apart.
func TestShippedMarkerReaderRefusesAnExitedProcess(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = []string{"MARVEL_SESSION=probe"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	var info unix.Siginfo
	if err := unix.Waitid(unix.P_PID, cmd.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil); err != nil {
		t.Fatal(err)
	}

	if m, err := probe.marker(cmd.Process.Pid); err == nil || m != (procargs.Marker{}) {
		t.Errorf("marker = %+v, err = %v, want an error and no marker", m, err)
	}
}
