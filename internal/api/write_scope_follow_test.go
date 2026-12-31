package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// longChain makes n links in dir, the first leading through the others to file,
// and returns the first.
func longChain(r *scopeRig, dir, file string, n int) string {
	r.mkdir(dir)
	to := file
	for i := n; i >= 1; i-- {
		at := filepath.Join(dir, fmt.Sprintf("l%d", i))
		r.link(to, at)
		to = at
	}
	return to
}

// A profile path that cannot be followed to its end is refused.
func TestProfilePathThatCannotBeFollowedIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		place   func(r *scopeRig, away string) string
		refused bool
	}{
		"a longer chain than the walk follows": {func(r *scopeRig, away string) string {
			at := longChain(r, filepath.Join(away, "chain"), filepath.Join(away, "p.sb"), 20)
			if _, err := os.Stat(at); err != nil {
				r.t.Fatalf("the system cannot open the chain: %v", err)
			}
			return at
		}, true},
		"a link to a name that does not exist yet": {func(r *scopeRig, away string) string {
			r.link(filepath.Join(r.work, "mid"), filepath.Join(away, "first"))
			return filepath.Join(away, "first", "p.sb")
		}, true},
		"control: a chain the walk follows": {func(r *scopeRig, away string) string {
			return longChain(r, filepath.Join(away, "chain"), filepath.Join(away, "p.sb"), 10)
		}, false},
		"control: a missing file with no link": {func(_ *scopeRig, away string) string {
			return filepath.Join(away, "absent", "p.sb")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			away := filepath.Join(r.root, "away")
			r.write(filepath.Join(away, "p.sb"))
			m := r.manifest(".")
			m.Teams[0].Roles[0].SandboxProfile = tc.place(r, away)
			if tc.refused {
				r.refused(m, nil, "cannot be followed to its end")
				return
			}
			if err := m.RecordWriteScopes(r.host, nil); err != nil {
				t.Errorf("refused: %v", err)
			}
		})
	}
}

// A role's guard file can't be in a write path.
func TestGuardFileInAWritePathIsRefused(t *testing.T) {
	t.Parallel()
	freehand := func(at string) ManifestRuntime {
		return ManifestRuntime{Command: "freehand", Freehand: &FreehandRuntime{Guard: at}}
	}
	for name, set := range map[string]func(r *scopeRig, m *Manifest, at string) []Team{
		"this apply's role": func(_ *scopeRig, m *Manifest, at string) []Team {
			m.Teams[0].Roles[0].Runtime = freehand(at)
			return nil
		},
		"another role of this apply": func(r *scopeRig, m *Manifest, at string) []Team {
			m.Teams[0].Roles = append(m.Teams[0].Roles, ManifestRole{Name: "second", Replicas: 1, WorkDir: r.work, Runtime: freehand(at)})
			return nil
		},
		"a stored role": func(_ *scopeRig, _ *Manifest, at string) []Team {
			return []Team{{Workspace: "w", Name: "kept", Roles: []Role{{Name: "other", Runtime: Runtime{Name: "freehand", Freehand: &FreehandRuntime{Guard: at}}}}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			at := filepath.Join(r.work, "out", "guard")
			r.write(at)
			m := r.manifest("out")
			r.refused(m, set(r, m, at), "guard file")
		})
	}
}
