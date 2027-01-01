package daemon

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/arcavenae/marvel/internal/procargs"
)

// The reader the daemon ships is the one that refuses a kept-back environment.
func TestShippedMarkerReaderRefusesAKeptBackEnvironment(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Env = []string{"MARVEL_SESSION=probe"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	if m, err := probe.marker(cmd.Process.Pid); !errors.Is(err, procargs.ErrEnvEmpty) {
		t.Errorf("marker = %+v, err = %v, want ErrEnvEmpty", m, err)
	}
}
