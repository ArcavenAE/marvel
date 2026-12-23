package team

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A session the controller builds for a role with its own profile is marked
// as needing a sandbox.
func TestControllerBuiltSessionNeedsASandbox(t *testing.T) {
	skipIfNoTmux(t)
	store, mgr, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, profile := filepath.Join(dir, "sandbox-exec"), filepath.Join(dir, "p.sb")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nshift 2\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte("(version 1)\n(allow default)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.GOOS, mgr.SandboxExec, mgr.SandboxDir, mgr.RealHome = "darwin", exe, t.TempDir(), t.TempDir()
	createTeamFixture(t, store, "test-marked", "agents", []api.Role{{
		Name: "worker", Replicas: 1, SandboxProfile: profile, WorkDir: dir,
		Runtime: api.Runtime{Name: "sleep", Command: "/bin/sleep", Args: []string{"300"}},
	}})
	ctrl.ReconcileOnce()
	sessions := store.ListSessions()
	if len(sessions) != 1 || !sessions[0].NeedsSandbox {
		t.Errorf("sessions = %+v, want one marked as needing a sandbox", sessions)
	}
}
