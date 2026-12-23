package api

import (
	"os"
	"path/filepath"
	"testing"
)

// A role's own profile file can't be in a write path.
func TestProfileFileInAWritePathIsRefused(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(r *scopeRig, m *Manifest, at string) []Team{
		"this apply's role": func(_ *scopeRig, m *Manifest, at string) []Team {
			m.Teams[0].Roles[0].SandboxProfile = at
			return nil
		},
		"another role of this apply": func(r *scopeRig, m *Manifest, at string) []Team {
			m.Teams[0].Roles = append(m.Teams[0].Roles, ManifestRole{Name: "second", Replicas: 1, WorkDir: r.work, SandboxProfile: at, Runtime: ManifestRuntime{Command: "/bin/sh"}})
			return nil
		},
		"a stored role": func(_ *scopeRig, _ *Manifest, at string) []Team {
			return []Team{{Workspace: "w", Name: "kept", Roles: []Role{{Name: "other", SandboxProfile: at}}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			at := filepath.Join(r.work, "out", "p.sb")
			r.write(at)
			m := r.manifest("out")
			r.refused(m, set(r, m, at), "sandbox profile")
		})
	}
}

// A home base that does not exist yet is compared by where it would be.
func TestAbsentHomeBaseIsResolved(t *testing.T) {
	t.Parallel()
	r := newScopeRig(t)
	store := filepath.Join(r.root, "store")
	r.mkdir(store)
	r.link(store, filepath.Join(r.root, "by"))
	r.host.HomeBases = []string{filepath.Join(r.root, "by", "absent")}
	if _, err := os.Lstat(r.host.HomeBases[0]); err == nil {
		t.Fatal("the base exists")
	}
	r.refused(r.manifest(store), nil, "harness home base")
}

// One rule for replaced roles: an apply replaces a team's whole role list.
func TestReplacedRolesAreOneRule(t *testing.T) {
	t.Parallel()
	listed := func(r *scopeRig) []Team {
		return []Team{{Workspace: "w", Name: "squad", Roles: []Role{{
			Name: "before", Replicas: 1, WorkDir: r.work,
			WriteScope: &WriteScope{WorkDir: r.work, GitDir: filepath.Join(r.work, ".git")},
		}}}}
	}
	t.Run("a renamed role with no live seat", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		r.mkdir(filepath.Join(r.work, ".git"))
		if err := r.manifest(".", ".git").RecordWriteScopes(r.host, listed(r)); err != nil {
			t.Errorf("refused: %v", err)
		}
	})
	t.Run("a renamed role whose old seat still lives", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		r.mkdir(filepath.Join(r.work, ".git"))
		r.host.Sessions = []Session{{
			Name: "squad-before-g1-0", Workspace: "w", Team: "squad", Role: "before", State: SessionRunning,
			Started: &StartRecord{Scope: listed(r)[0].Roles[0].WriteScope},
		}}
		r.refused(r.manifest(".", ".git"), listed(r), "w/squad-before-g1-0")
		r.refused(r.manifest(".", ".git"), listed(r), "stop it, then apply")
	})
}
