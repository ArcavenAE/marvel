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
	// The test's own temporary folder carries the subtest name, which would
	// satisfy a match on any refusal that quotes a path.
	tmp, err := os.MkdirTemp("", "ws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	root, err := filepath.EvalSymlinks(tmp)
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
		"not darwin":          {func(r *scopeRig, _ *Manifest) { r.host.GOOS = "linux" }, "works on macOS only"},
		"marvel home unknown": {func(r *scopeRig, _ *Manifest) { r.host.MarvelHome = "" }, "is not known"},
		"tcc_deny false":      {func(_ *scopeRig, m *Manifest) { m.Teams[0].Roles[0].TCCDeny = &no }, "tcc_deny = false cannot be used"},
		"codex permissions": {func(_ *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Runtime.Image = "codex"
			m.Teams[0].Roles[0].Permissions = "auto"
		}, "cannot also set permissions"},
		"codex override": {func(r *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Runtime.Image = "codex"
			r.host.CodexOverride = func([]string) string { return "-s" }
		}, "cannot also pass -s"},
		"container": {func(_ *scopeRig, m *Manifest) { m.Workspace.Placement = string(PlacementContainer) }, "container placement"},
		"missing":   {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{"absent"} }, "does not exist or cannot be opened"},
		"not clean": {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{"out/../out"} }, "is not a clean path"},
		"quote":     {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{`o"ut`} }, "holds a quote, a backslash or a control character"},
		"two links": {func(r *scopeRig, m *Manifest) {
			if err := os.Link(filepath.Join(r.work, "notes.md"), filepath.Join(r.root, "second")); err != nil {
				r.t.Fatal(err)
			}
			m.Teams[0].Roles[0].WritePaths = &[]string{"notes.md"}
		}, "has more than one hard link"},
		"protected": {func(r *scopeRig, m *Manifest) {
			r.mkdir(filepath.Join(r.work, ".Codex", "x"))
			m.Teams[0].Roles[0].WritePaths = &[]string{".", ".Codex/x"}
		}, "is in a protected path of"},
		"the home":   {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{r.host.Home} }, "is, or contains, the home"},
		"above home": {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{r.root} }, "is, or contains, the home"},
		"root":       {func(r *scopeRig, m *Manifest) { m.Teams[0].Roles[0].WritePaths = &[]string{"/"} }, "cannot be a write path"},
		"inside marvel's home": {func(r *scopeRig, m *Manifest) {
			r.mkdir(filepath.Join(r.host.MarvelHome, "h"))
			m.Teams[0].Roles[0].WritePaths = &[]string{filepath.Join(r.host.MarvelHome, "h")}
		}, "lies inside marvel's home"},
		"marvel home is a link, named by its real place": {func(r *scopeRig, m *Manifest) {
			real := filepath.Join(r.root, "kept")
			r.mkdir(real)
			r.host.MarvelHome = filepath.Join(r.root, "linked")
			r.link(real, r.host.MarvelHome)
			m.Teams[0].Roles[0].WritePaths = &[]string{real}
		}, "lies inside marvel's home"},
		"handoff folder is the home": {func(r *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Shift = &ManifestShift{Handoff: r.host.MarvelHome + "/{session}/handoff.md", HandoffMarker: "X"}
		}, "lies inside marvel's home"},
		"handoff outside the scope": {func(r *scopeRig, m *Manifest) {
			m.Teams[0].Roles[0].Shift = &ManifestShift{Handoff: r.root + "/h/{session}.md", HandoffMarker: "X"}
		}, "write_paths does not cover it"},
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
		want   string
	}{
		"folder entry becomes a link": {[]string{"out"}, func(r *scopeRig) { swap(r, filepath.Join(r.work, "out")) }, "is not written as its real path"},
		"file entry becomes a link":   {[]string{"notes.md"}, func(r *scopeRig) { swap(r, filepath.Join(r.work, "notes.md")) }, "is not written as its real path"},
		"folder becomes a file": {[]string{"out"}, func(r *scopeRig) {
			p := filepath.Join(r.work, "out")
			if err := os.Rename(p, p+".was"); err != nil {
				r.t.Fatal(err)
			}
			r.write(p)
		}, "is no longer the kind apply recorded"},
		"workdir becomes a link": {[]string{}, func(r *scopeRig) { swap(r, r.work) }, "the working directory:"},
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
			err := CheckScopeAtStart(r.host, team, role, []Team{team})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("held for %v, want %q", err, c.want)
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
			m.Teams[0].Roles[0].WritePaths = &[]string{g}
			return nil
		}, "only the .git folder of the role's own clone can be listed"},
		"two replicas": {func(_ *scopeRig, _ string, m *Manifest) []Team { m.Teams[0].Roles[0].Replicas = 2; return nil }, "has one replica"},
		"another in it": {func(r *scopeRig, _ string, _ *Manifest) []Team {
			return []Team{other("o", filepath.Join(r.work, "out"))}
		}, "the other role w/o/other"},
		"another is it":    {func(r *scopeRig, _ string, _ *Manifest) []Team { return []Team{other("o", r.work)} }, "the other role w/o/other"},
		"another holds it": {func(r *scopeRig, _ string, _ *Manifest) []Team { return []Team{other("o", r.root)} }, "the other role w/o/other"},
		"another role of the same apply": {func(r *scopeRig, _ string, m *Manifest) []Team {
			m.Teams[0].Roles = append(m.Teams[0].Roles, ManifestRole{Name: "second", Replicas: 1, WorkDir: r.work, Runtime: ManifestRuntime{Command: "/bin/sh"}})
			return nil
		}, "the other role w/squad/second"},
		"a worktree": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.mkdir(filepath.Join(g, "worktrees", "a"))
			return nil
		}, "has worktrees"},
		"alternates": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.write(filepath.Join(g, "objects/info/alternates"))
			return nil
		}, "uses alternates"},
		"shared object": {func(r *scopeRig, g string, _ *Manifest) []Team {
			if err := os.Link(filepath.Join(g, "objects/ab/cd"), filepath.Join(r.root, "second")); err != nil {
				r.t.Fatal(err)
			}
			return nil
		}, "has more than one hard link"},
		"a link at a granted name": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.link("/etc/hosts", filepath.Join(g, "index"))
			return nil
		}, "index\" is a symbolic link"},
		"a link in a granted folder": {func(r *scopeRig, g string, _ *Manifest) []Team {
			r.link("/etc/hosts", filepath.Join(g, "refs/heads/x"))
			return nil
		}, "refs/heads/x\" is a symbolic link"},
		"shallow":  {func(r *scopeRig, g string, _ *Manifest) []Team { r.write(filepath.Join(g, "shallow")); return nil }, "is shallow"},
		"reftable": {func(r *scopeRig, g string, _ *Manifest) []Team { r.mkdir(filepath.Join(g, "reftable")); return nil }, "uses reftable"},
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

// The one place in marvel's home a handoff may be: <marvel home>/seats/{session}/.
func TestHandoffFolderInMarvelHome(t *testing.T) {
	t.Parallel()
	with := func(r *scopeRig, handoff string) *Manifest {
		m := r.manifest()
		m.Teams[0].Roles[0].Shift = &ManifestShift{Handoff: handoff, HandoffMarker: "X"}
		return m
	}
	t.Run("accepted", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		if err := with(r, r.host.MarvelHome+"/seats/{session}/handoff.md").RecordWriteScopes(r.host, nil); err != nil {
			t.Errorf("refused: %v", err)
		}
	})
	t.Run("accepted under another marvel home", func(t *testing.T) {
		t.Parallel()
		r := newScopeRig(t)
		r.host.MarvelHome = filepath.Join(r.root, "elsewhere")
		r.mkdir(r.host.MarvelHome)
		if err := with(r, r.host.MarvelHome+"/seats/{session}/handoff.md").RecordWriteScopes(r.host, nil); err != nil {
			t.Errorf("refused: %v", err)
		}
	})
	for _, rest := range []string{
		"{session}/h.md", "seats/h.md", "seats/x/{session}/h.md", "seats/{session}/x/h.md",
		"seats/a-{session}/h.md", "run/{session}/h.md", "state/seats/{session}/h.md", "seats/fixed/h.md",
	} {
		t.Run("refused "+strings.ReplaceAll(rest, "/", " "), func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			r.refused(with(r, r.host.MarvelHome+"/"+rest), nil, "only seats/{session}/ may hold a handoff there")
		})
	}
	for _, rest := range []string{"seats", "seats/seat-g1-0"} {
		t.Run("refused as an entry "+strings.ReplaceAll(rest, "/", " "), func(t *testing.T) {
			t.Parallel()
			r := newScopeRig(t)
			p := filepath.Join(r.host.MarvelHome, rest)
			r.mkdir(p)
			r.refused(r.manifest(p), nil, "lies inside marvel's home")
		})
	}
}
