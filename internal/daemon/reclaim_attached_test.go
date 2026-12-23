package daemon

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/tmux"
)

// attachControlClient attaches a control-mode tmux client to the session and
// returns once tmux counts it.
func attachControlClient(t *testing.T, name string) {
	t.Helper()
	cmd := exec.Command("tmux", "-L", os.Getenv("MARVEL_TMUX_SOCKET"), "-C", "attach", "-t", "="+name)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("attach control client: %v", err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		out, err := exec.Command("tmux", "-L", os.Getenv("MARVEL_TMUX_SOCKET"),
			"list-clients", "-t", "="+name).Output()
		if err == nil && len(out) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no client attached to %s: %v", name, err)
		}
	}
}

// A daemon started with --reclaim leaves the session a client is attached to,
// and the driver says which one that is.
//
// Not parallel: a reclaim start destroys every unrecorded marvel-* session on
// this package's tmux server.
func TestReclaimStartLeavesAnAttachedSession(t *testing.T) {
	skipIfNoTmux(t)
	driver, err := tmux.NewDriver()
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	watched, idle := "marvel-reclaim-watched", "marvel-reclaim-idle"
	for _, name := range []string{watched, idle} {
		if err := driver.NewSession(name); err != nil {
			t.Fatalf("new session %s: %v", name, err)
		}
		t.Cleanup(func() { _ = driver.KillSession(name) })
	}
	attachControlClient(t, watched)

	for name, want := range map[string]bool{watched: true, idle: false} {
		got, err := driver.SessionAttached(name)
		if err != nil || got != want {
			t.Errorf("SessionAttached(%s) = %v, %v, want %v", name, got, err, want)
		}
	}

	d, err := NewWithOptions(Options{Reclaim: true})
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	if err := d.Start(testSocket(t, "reclaim-attached")); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(d.Stop)

	if !driver.HasSession(watched) {
		t.Errorf("--reclaim destroyed %s, which had a client attached", watched)
	}
	if driver.HasSession(idle) {
		t.Errorf("--reclaim left %s, which nobody was attached to", idle)
	}
}
