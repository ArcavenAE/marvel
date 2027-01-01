package procargs

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// A process that exited and was not waited for is not one without a marker.
// Some kernels give an empty environment, others refuse the read; either is an
// error. Where the read is refused this passes with ReadMarker too, and the
// strict parsers' own cases are what tell the two apart.
func TestReadMarkerStrictRefusesAnExitedProcess(t *testing.T) {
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

	// Some kernels refuse the read instead, which is as good: it is an error.
	if m, err := ReadMarkerStrict(cmd.Process.Pid); err == nil || m != (Marker{}) {
		t.Errorf("marker = %+v, err = %v, want an error and no marker", m, err)
	}
}
