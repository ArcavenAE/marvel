package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type scopeRig struct {
	t    *testing.T
	host ScopeHost
	root string // a real folder holding everything
	work string
}

func newScopeRig(t *testing.T) *scopeRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &scopeRig{t: t, root: root, work: filepath.Join(root, "work")}
	r.host = ScopeHost{GOOS: "darwin", Home: filepath.Join(root, "home"), MarvelHome: filepath.Join(root, "home", ".marvel")}
	for _, d := range []string{r.work, r.host.MarvelHome, filepath.Join(r.work, "out")} {
		r.mkdir(d)
	}
	r.write(filepath.Join(r.work, "notes.md"))
	return r
}

func (r *scopeRig) mkdir(p string) {
	r.t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		r.t.Fatal(err)
	}
}

func (r *scopeRig) write(p string) {
	r.t.Helper()
	r.mkdir(filepath.Dir(p))
	if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *scopeRig) link(target, at string) {
	r.t.Helper()
	if err := os.Symlink(target, at); err != nil {
		r.t.Fatal(err)
	}
}

// manifest is one team "squad" with one role "seat" of one replica.
func (r *scopeRig) manifest(paths ...string) *Manifest {
	p := append([]string{}, paths...)
	return &Manifest{
		Workspace: ManifestWorkspace{Name: "w", Root: r.work},
		Teams: []ManifestTeam{{Name: "squad", Roles: []ManifestRole{{
			Name: "seat", Replicas: 1, WorkDir: r.work, WritePaths: &p,
			Runtime: ManifestRuntime{Command: "/bin/sh", Image: "generic"},
		}}}},
	}
}

func (r *scopeRig) refused(m *Manifest, existing []Team, want string) {
	r.t.Helper()
	err := m.RecordWriteScopes(r.host, existing)
	if err == nil {
		r.t.Errorf("applied, want a refusal naming %q", want)
		return
	}
	if !strings.Contains(err.Error(), want) {
		r.t.Errorf("refusal %q does not name %q", err, want)
	}
}

// applied records the scopes and applies, returning the stored team.
func (r *scopeRig) applied(m *Manifest) (Team, Role) {
	r.t.Helper()
	if err := m.RecordWriteScopes(r.host, nil); err != nil {
		r.t.Fatalf("record: %v", err)
	}
	store := NewStore()
	if err := m.Apply(store); err != nil {
		r.t.Fatal(err)
	}
	team, err := store.GetTeam("w/squad")
	if err != nil {
		r.t.Fatal(err)
	}
	role := team.Roles[0]
	if role.WriteScope == nil {
		r.t.Fatal("apply recorded no write scope")
	}
	return team, role
}

func TestWritePathsRefusals(t *testing.T) {
	t.Parallel()
	no := false
	cases := map[string]struct {
		set  func(r *scopeRig, m *Manifest)
		want string
	}{
		"not darwin":     {func(r *scopeRig, _ *Manifest) { r.host.GOOS = "linux" }, "macOS"},
		"tcc_deny false": {func(_ *scopeRig, m *Manifest) { m.Teams[0].Roles[0].TCCDeny = &no }, "tcc_deny"},
		"codex permissions": {func(_ *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Runtime.Image = "codex"
			m.Teams[0].Roles[0].Permissions = "auto"
		}, "permissions"},
		"codex override": {func(r *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Runtime.Image = "codex"
			r.host.CodexOverride = func([]string) string { return "-s" }
		}, "-s"},
		"container": {func(_ *scopeRig, m *Manifest) { m.Workspace.Placement = string(PlacementContainer) }, "container"},
		"missing":   {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{"absent"} }, "absent"},
		"not clean": {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{"out/../out"} }, "clean"},
		"quote":     {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{`o"ut`} }, "quote"},
		"two links": {func(r *scopeRig, m *Manifest) {
			if err := os.Link(filepath.Join(r.work, "notes.md"), filepath.Join(r.root, "second")); err != nil {
				r.t.Fatal(err)
			}
			m.Teams[0].Roles[0].WritePaths = &[]string{"notes.md"}
		}, "hard link"},
		"protected": {func(r *scopeRig, m *Manifest) {
			r.mkdir(filepath.Join(r.work, ".Codex", "x"))
			m.Teams[0].Roles[0].WritePaths = &[]string{".", ".Codex/x"}
		}, "protected"},
		"the home":   {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{r.host.Home} }, "home"},
		"above home": {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{r.root} }, "home"},
		"root":       {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{"/"} }, "/"},
		"inside marvel's home": {func(r *scopeRig, m *Manifest) {
			r.mkdir(filepath.Join(r.host.MarvelHome, "h"))
			m.Teams[0].Roles[0].WritePaths = &[]string{filepath.Join(r.host.MarvelHome, "h")}
		}, "marvel"},
		"marvel home in another case": {func(r *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].WritePaths = &[]string{filepath.Join(r.host.Home, ".Marvel")}
		}, ".marvel"},
		"marvel home is a link, named by its real place": {func(r *scopeRig, m *Manifest) {
			real := filepath.Join(r.root, "kept")
			r.mkdir(real)
			r.host.MarvelHome = filepath.Join(r.root, "linked")
			r.link(real, r.host.MarvelHome)
			m.Teams[0].Roles[0].WritePaths = &[]string{real}
		}, "marvel"},
		"handoff folder is the home": {func(r *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Shift = &ManifestShift{Handoff: r.host.MarvelHome + "/{session}/handoff.md", HandoffMarker: "X"}
		}, "handoff"},
		"handoff outside the scope": {func(r *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Shift = &ManifestShift{Handoff: r.root + "/h/{session}.md", HandoffMarker: "X"}
		}, "handoff"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			m := r.manifest()
			c.set(r, m)
			r.refused(m, nil, c.want)
		})
	}
}

// On darwin the data volume has a second spelling of every path.
func TestWritePathsRefusesTheDataVolumeSpelling(t *testing.T) {
	t.Parallel()
	r := newScopeRig(t)
	long := "/System/Volumes/Data" + r.host.Home
	if _, err := os.Stat(long); err != nil {
		t.Skip("no data volume spelling on this host")
	}
	r.refused(r.manifest(long), nil, r.host.Home)
}

func TestApplyFollowsNoLink(t *testing.T) {
	t.Parallel()
	t.Run("a new entry", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		r.link(filepath.Join(r.work, "out"), filepath.Join(r.work, "ln"))
		r.refused(r.manifest(".", "ln"), nil, filepath.Join(r.work, "out"))
	})
	t.Run("a part of the path", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		r.mkdir(filepath.Join(r.root, "other", "sub"))
		r.link(filepath.Join(r.root, "other"), filepath.Join(r.work, "ln"))
		r.refused(r.manifest("ln/sub"), nil, filepath.Join(r.root, "other", "sub"))
	})
	t.Run("the same manifest twice with a link put between", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		m := r.manifest(".", "out")
		if err := m.RecordWriteScopes(r.host, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(r.work, "out"), filepath.Join(r.root, "moved")); err != nil {
			t.Fatal(err)
		}
		r.link(filepath.Join(r.root, "moved"), filepath.Join(r.work, "out"))
		r.refused(r.manifest(".", "out"), nil, filepath.Join(r.root, "moved"))
	})
}

func TestScopeRecordedAtApply(t *testing.T) {
	t.Parallel()
	swap := func(r *scopeRig, p string) {
		moved := p + ".was"
		if err := os.Rename(p, moved); err != nil {
			r.t.Fatal(err)
		}
		r.link(moved, p)
	}
	cases := map[string]struct {
		paths  []string
		break_ func(r *scopeRig)
	}{
		"folder entry becomes a link": {[]string{"out"}, func(r *scopeRig) { swap(r, filepath.Join(r.work, "out")) }},
		"file entry becomes a link":   {[]string{"notes.md"}, func(r *scopeRig) { swap(r, filepath.Join(r.work, "notes.md")) }},
		"folder becomes a file": {[]string{"out"}, func(r *scopeRig) {
			p := filepath.Join(r.work, "out")
			if err := os.Rename(p, p+".was"); err != nil {
				r.t.Fatal(err)
			}
			r.write(p)
		}},
		"workdir becomes a link": {[]string{}, func(r *scopeRig) { swap(r, r.work) }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			team, role := r.applied(r.manifest(c.paths...))
			if err := CheckScopeAtStart(r.host, team, role, []Team{team}); err != nil {
				t.Fatalf("held before anything changed: %v", err)
			}
			c.break_(r)
			if err := CheckScopeAtStart(r.host, team, role, []Team{team}); err == nil {
				t.Error("started, want held")
			}
		})
	}
}

func (r *scopeRig) clone() string {
	g := filepath.Join(r.work, ".git")
	for _, d := range []string{"objects/ab", "refs/heads", "logs", "hooks"} {
		r.mkdir(filepath.Join(g, d))
	}
	r.write(filepath.Join(g, "HEAD"))
	r.write(filepath.Join(g, "config"))
	r.write(filepath.Join(g, "objects/ab/cd"))
	return g
}

func TestListedGitFolder(t *testing.T) {
	t.Parallel()
	other := func(team, workdir string) Team {
		return Team{Name: team, Workspace: "w", Roles: []Role{{Name: "other", Replicas: 1, WorkDir: workdir}}, CreatedAt: time.Now()}
	}
	cases := map[string]struct {
		set  func(r *scopeRig, g string, m *Manifest) []Team
		want string
	}{
		"not the workdir's own": {func(r *scopeRig, g string, m *Manifest) []Team {
			m.Teams[0].Roles[0].WorkDir = filepath.Join(r.work, "out")
			return nil
		}, "own"},
		"two replicas": {func(_ *scopeRig, _ string, m *Manifest) []Team { m.Teams[0].Roles[0].Replicas = 2; return nil }, "replica"},
		"another in it": {func(r *scopeRig, _ string, _ *Manifest) []Team {
			return []Team{other("o", filepath.Join(r.work, "out"))}
		}, "other"},
		"another is it":    {func(r *scopeRig, _ string, _ *Manifest) []Team { return []Team{other("o", r.work)} }, "other"},
		"another holds it": {func(r *scopeRig, _ string, _ *Manifest) []Team { return []Team{other("o", r.root)} }, "other"},
		"another role of the same apply": {func(r *scopeRig, _ string, m *Manifest) []Team {
			m.Teams[0].Roles = append(m.Teams[0].Roles, ManifestRole{Name: "second", Replicas: 1, WorkDir: r.work, Runtime: ManifestRuntime{Command: "/bin/sh"}})
			return nil
		}, "second"},
		"a worktree": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.mkdir(filepath.Join(g, "worktrees", "a"))
			return nil
		}, "worktree"},
		"alternates": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.write(filepath.Join(g, "objects/info/alternates"))
			return nil
		}, "alternates"},
		"shared object": {func(r *scopeRig, g string, _ *Manifest) []Team {
			if err := os.Link(filepath.Join(g, "objects/ab/cd"), filepath.Join(r.root, "second")); err != nil {
				r.t.Fatal(err)
			}
			return nil
		}, "hard link"},
		"a link at a granted name": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.link("/etc/hosts", filepath.Join(g, "index"))
			return nil
		}, "link"},
		"a link in a granted folder": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.link("/etc/hosts", filepath.Join(g, "refs/heads/x"))
			return nil
		}, "link"},
		"shallow":  {func(r *scopeRig, g string, _ *Manifest) []Team { r.write(filepath.Join(g, "shallow")); return nil }, "shallow"},
		"reftable": {func(r *scopeRig, g string, _ *Manifest) []Team { r.mkdir(filepath.Join(g, "reftable")); return nil }, "reftable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			g := r.clone()
			m := r.manifest(".git")
			existing := c.set(r, g, m)
			r.refused(m, existing, c.want)
		})
	}
	t.Run("found at start", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		g := r.clone()
		team, role := r.applied(r.manifest(".", ".git"))
		if role.WriteScope.GitDir != g {
			t.Fatalf("recorded git folder %q, want %q", role.WriteScope.GitDir, g)
		}
		if err := CheckScopeAtStart(r.host, team, role, []Team{team}); err != nil {
			t.Fatalf("held a sound clone: %v", err)
		}
		if err := CheckScopeAtStart(r.host, team, role, []Team{team, other("o", r.root)}); err == nil {
			t.Error("another role holds the clone and the seat started")
		}
		r.link("/etc/hosts", filepath.Join(g, "refs/heads/x"))
		if err := CheckScopeAtStart(r.host, team, role, []Team{team}); err == nil {
			t.Error("a link under refs and the seat started")
		}
	})
}
