package procargs

import (
	"errors"
	"os/exec"
	"testing"
)

// The kernel keeps a system binary's environment back without an error.
func TestReadMarkerStrictRefusesAKeptBackEnvironment(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Env = []string{"MARVEL_SESSION=probe"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	if m, err := ReadMarkerStrict(cmd.Process.Pid); !errors.Is(err, ErrEnvEmpty) {
		t.Errorf("marker = %+v, err = %v, want ErrEnvEmpty", m, err)
	}
}
