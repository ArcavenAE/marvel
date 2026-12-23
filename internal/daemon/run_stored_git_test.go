package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// marvel run checks its working directory against stored git folders too.
func TestRunChecksStoredGitFolders(t *testing.T) {
	d := newHandlerDaemon(t)
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateTeam(&api.Team{Workspace: "w", Name: "crew", Roles: []api.Role{{
		Name: "rev", WorkDir: work,
		WriteScope: &api.WriteScope{WorkDir: work, GitDir: filepath.Join(work, ".git")},
	}}}); err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(map[string]any{"workspace": "w", "role": "one", "runtime_command": "/bin/sh", "work_dir": work})
	if err != nil {
		t.Fatal(err)
	}
	resp := d.handleRun(params)
	if !strings.Contains(resp.Error, "is in the clone") {
		t.Errorf("error %q does not say the folder is in the clone", resp.Error)
	}
	if n := len(d.store.ListSessions()); n != 0 {
		t.Errorf("%d sessions after a refused run", n)
	}
}
