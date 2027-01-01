package procargs

import (
	"errors"
	"os/exec"
	"testing"
)

// Some hosts keep a system binary's environment back without an error. That is
// an error here, never an answer with no marker.
func TestReadMarkerStrictRefusesAKeptBackEnvironment(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Env = []string{"MARVEL_SESSION=probe"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	m, err := ReadMarkerStrict(cmd.Process.Pid)
	if !errors.Is(err, ErrEnvEmpty) && (err != nil || m.Session != "probe") {
		t.Errorf("marker = %+v, err = %v, want ErrEnvEmpty or the session read", m, err)
	}
}
