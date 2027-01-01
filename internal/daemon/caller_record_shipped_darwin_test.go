package daemon

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/arcavenae/marvel/internal/procargs"
)

// Some hosts keep a system binary's environment back without an error. The
// shipped reader then gives an error, never an answer with no marker.
func TestShippedMarkerReaderRefusesAKeptBackEnvironment(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Env = []string{"MARVEL_SESSION=probe"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	m, err := probe.marker(cmd.Process.Pid)
	if !errors.Is(err, procargs.ErrEnvEmpty) && (err != nil || m.Session != "probe") {
		t.Errorf("marker = %+v, err = %v, want ErrEnvEmpty or the session read", m, err)
	}
}
