package session

import (
	"os"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// The home sweep leaves a home alone while its seat is starting. The sweep
// here looks only in the test's own base.
func TestSweepLeavesTheHomeOfAStartingSeat(t *testing.T) {
	// No t.Parallel: it sets CODEX_HOME for the process.
	t.Setenv("CODEX_HOME", loginDir(t))
	store := api.NewStore()
	mgr := NewManager(store, fake.New())
	mgr.HarnessHomeDir = t.TempDir()
	if err := os.Chmod(mgr.HarnessHomeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.ProjectionDir = t.TempDir()
	mgr.skipBaseCheck = true
	mgr.socketLimitOverride = 1 << 20
	m, err := api.ParseManifestBytes([]byte(sessionIDManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(store); err != nil {
		t.Fatal(err)
	}

	swept := make(chan struct{})
	linked := false
	mgr.homeLinked = func() {
		linked = true
		go func() {
			defer close(swept)
			s := mgr.homeSweeper()
			s.bases, s.tmpDir = []string{mgr.HarnessHomeDir}, ""
			s.sweep(true)
		}()
		// Give the sweep the chance to finish while the seat is still starting.
		select {
		case <-swept:
		case <-time.After(500 * time.Millisecond):
		}
	}

	sess := sessionFor("coder", "codex")
	sess.Runtime.Command = "/bin/sleep" // no harness is run
	if err := mgr.Create(sess); err != nil {
		t.Fatalf("create: %v", err)
	}
	if !linked {
		t.Fatal("the launch made no codex home")
	}
	select {
	case <-swept:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep did not finish after the seat had started")
	}

	if sess.HarnessHome == "" {
		t.Fatal("the seat got no home")
	}
	if _, err := os.Lstat(sess.HarnessHome); err != nil {
		t.Errorf("the home of the starting seat is gone: %v", err)
	}
}
