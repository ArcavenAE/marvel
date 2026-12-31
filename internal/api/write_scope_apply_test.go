package api

import (
	"path/filepath"
	"testing"
)

// Every apply checks new roles against the git folders already stored.
func TestEveryApplyChecksStoredGitFolders(t *testing.T) {
	t.Parallel()
	stored := func(r *scopeRig) []Team {
		return []Team{{Workspace: "w", Name: "squad", Roles: []Role{{
			Name: "seat", Replicas: 1, WorkDir: r.work,
			WriteScope: &WriteScope{WorkDir: r.work, GitDir: filepath.Join(r.work, ".git")},
		}}}}
	}
	other := func(r *scopeRig, dir string) *Manifest {
		m := r.manifest()
		m.Teams[0].Name = "second"
		m.Teams[0].Roles[0].WritePaths = nil
		m.Teams[0].Roles[0].WorkDir = dir
		return m
	}
	for name, dir := range map[string]func(r *scopeRig) string{
		"inside":     func(r *scopeRig) string { return filepath.Join(r.work, "out") },
		"the same":   func(r *scopeRig) string { return r.work },
		"containing": func(r *scopeRig) string { return r.root },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			r.mkdir(filepath.Join(r.work, ".git"))
			r.refused(other(r, dir(r)), stored(r), "is in the clone")
		})
	}
	t.Run("elsewhere", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		r.mkdir(filepath.Join(r.root, "apart"))
		if err := other(r, filepath.Join(r.root, "apart")).RecordWriteScopes(r.host, stored(r)); err != nil {
			t.Errorf("refused: %v", err)
		}
	})
}
