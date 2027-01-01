package procargs

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// A process that exited and was not waited for gives an empty environment and
// no error.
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
	if m, err := ReadMarkerStrict(cmd.Process.Pid); !errors.Is(err, ErrEnvEmpty) && !errors.Is(err, unix.ESRCH) {
		t.Errorf("marker = %+v, err = %v, want ErrEnvEmpty", m, err)
	}
}
