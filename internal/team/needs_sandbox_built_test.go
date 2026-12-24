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
		Runtime: api.Runtime{Name: "claude", Command: "/bin/sleep"},
	}})
	ctrl.ReconcileOnce()
	sessions := store.ListSessions()
	if len(sessions) != 1 || !sessions[0].NeedsSandbox {
		t.Errorf("sessions = %+v, want one marked as needing a sandbox", sessions)
	}
}

// The same for a role with write_paths, which is started under its rule.
func TestControllerBuiltScopedSessionNeedsASandbox(t *testing.T) {
	skipIfNoTmux(t)
	store, mgr, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	// Short, so a harness socket under it fits.
	tmp, err := os.MkdirTemp("", "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	dir, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	work, homes, exe := filepath.Join(dir, "w"), filepath.Join(dir, "h"), filepath.Join(dir, "sandbox-exec")
	for _, d := range []string{work, homes} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nshift 2\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.GOOS, mgr.SandboxExec, mgr.SandboxDir, mgr.RealHome = "darwin", exe, t.TempDir(), t.TempDir()
	mgr.HarnessHomeDir, mgr.TCCDeny = homes, true
	mgr.NetMounts = func() []string { return nil }
	// A made-up login for the seat's home to link to.
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	// No codex on PATH: the seed writes its file and asks nothing.
	t.Setenv("PATH", "/usr/bin:/bin")
	createTeamFixture(t, store, "test-scoped", "agents", []api.Role{{
		Name: "worker", Replicas: 1, WorkDir: work, WritePaths: &[]string{"."},
		WriteScope: &api.WriteScope{WorkDir: work, Entries: []api.ScopeEntry{{Path: work, Folder: true}}},
		Runtime:    api.Runtime{Name: "codex", Command: "/bin/sleep"},
	}})
	ctrl.ReconcileOnce()
	sessions := store.ListSessions()
	if len(sessions) != 1 || !sessions[0].NeedsSandbox || sessions[0].WriteBlock == "" {
		t.Errorf("sessions = %+v, want one started under its write rule", sessions)
	}
}
