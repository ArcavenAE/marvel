package daemon

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/procargs"
)

// The reader the daemon ships is the one that refuses an empty environment.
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

	if m, err := probe.marker(cmd.Process.Pid); !errors.Is(err, procargs.ErrEnvEmpty) && !errors.Is(err, unix.ESRCH) {
		t.Errorf("marker = %+v, err = %v, want ErrEnvEmpty", m, err)
	}
}
