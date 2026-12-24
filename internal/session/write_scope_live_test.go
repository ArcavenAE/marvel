package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// Checks compare with what each live seat was started with.

// liveRig can start panes, with a scoped role "seat" in w/squad.
func liveRig(t *testing.T) *sandboxSpawnRig {
	t.Helper()
	r := newSandboxSpawnRig(t)
	r.mgr.TCCDeny = true
	r.mgr.NetMounts = func() []string { return nil }
	r.setRole(t, "w/squad", func(role *api.Role) {
		role.SandboxProfile = ""
		role.WritePaths = &[]string{"."}
		role.WriteScope = &api.WriteScope{WorkDir: r.work, Entries: []api.ScopeEntry{{Path: r.work, Folder: true}}}
	})
	return r
}

func (r *sandboxSpawnRig) setRole(t *testing.T, team string, f func(*api.Role)) {
	t.Helper()
	if err := r.store.UpdateTeam(team, func(tm *api.Team) error { f(&tm.Roles[0]); return nil }); err != nil {
		t.Fatal(err)
	}
}

func (r *sandboxSpawnRig) removeRoles(t *testing.T, team string) {
	t.Helper()
	if err := r.store.UpdateTeam(team, func(tm *api.Team) error { tm.Roles = nil; return nil }); err != nil {
		t.Fatal(err)
	}
}

// startBeside starts a seat of a second role, with no write_paths.
func (r *sandboxSpawnRig) startBeside(t *testing.T, workspace, workDir string, shift *api.ShiftPolicy) {
	t.Helper()
	if _, err := r.store.GetWorkspace(workspace); err != nil {
		if err := r.store.CreateWorkspace(&api.Workspace{Name: workspace, Placement: api.PlacementLocalhost, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.mgr.CleanupWorkspace(workspace) })
	}
	role := api.Role{Name: "seat", Shift: shift, WorkDir: workDir, Runtime: api.Runtime{Command: r.harness}}
	if err := r.store.CreateTeam(&api.Team{
		Name: "beside", Workspace: workspace, Generation: 1, Roles: []api.Role{role},
		ConvergencePosture: api.PostureConverge, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	s := r.session()
	s.Workspace, s.Team, s.WorkDir = workspace, "beside", workDir
	if workspace == "w" {
		s.Name = "beside-g1-0"
	}
	if err := r.mgr.Create(s); err != nil {
		t.Fatalf("start the seat beside: %v", err)
	}
}

func perSession(t *testing.T) func(sub string) *api.ShiftPolicy {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return func(sub string) *api.ShiftPolicy {
		return &api.ShiftPolicy{Handoff: root + "/" + sub + "/{session}/handoff.md", HandoffMarker: "X"}
	}
}

func TestLiveSeatKeepsItsHandoffFolder(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, r *sandboxSpawnRig, moved *api.ShiftPolicy){
		"its role is removed": func(t *testing.T, r *sandboxSpawnRig, _ *api.ShiftPolicy) { r.removeRoles(t, "other/beside") },
		"its template changes": func(t *testing.T, r *sandboxSpawnRig, moved *api.ShiftPolicy) {
			r.setRole(t, "other/beside", func(role *api.Role) { role.Shift = moved })
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := liveRig(t)
			policy := perSession(t)
			r.startBeside(t, "other", r.work, policy("a"))
			change(t, r, policy("b"))
			r.setRole(t, "w/squad", func(role *api.Role) { role.Shift = policy("a") })
			if _, why := started(r.sandboxRig, r.session()); !strings.Contains(why, "another live session has the same handoff folder") {
				t.Errorf("held for %q, want the live seat's folder refused", why)
			}
		})
	}
}

// A live seat with no record of its start holds a new per-session folder
// only when the folder could be its own, and the refusal says why. The two
// "goes on" cases are controls.
func TestLiveSeatWithNoRecordHoldsTheStart(t *testing.T) {
	policy := perSession(t)
	role := func(shift *api.ShiftPolicy) *api.Role { return &api.Role{Name: "seat", Shift: shift} }
	for name, c := range map[string]struct {
		seat   string    // the unrecorded seat's name
		theirs *api.Role // its role as stored today, nil when gone
		want   string    // the refusal's reason, "" when the start goes on
	}{
		"the folder carries its name": {"seat-g1-0", role(policy("b")), "carries its name"},
		"its role's template gives the folder": {"old-g1-0", role(&api.ShiftPolicy{
			Handoff: strings.Replace(policy("a").Handoff, "{session}", "seat-g1-0", 1), HandoffMarker: "X",
		}), "template gives this folder"},
		"its role is gone":                     {"old-g1-0", nil, "role is gone"},
		"its template cannot be read":          {"old-g1-0", role(&api.ShiftPolicy{Handoff: "state/{session}/h.md", HandoffMarker: "X"}), "cannot be read"},
		"goes on: its role has another folder": {"old-g1-0", role(policy("b")), ""},
		"goes on: its role has no handoff":     {"old-g1-0", role(nil), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := liveRig(t)
			r.setRole(t, "w/squad", func(role *api.Role) { role.Shift = policy("a") })
			if c.theirs != nil {
				if err := r.store.CreateTeam(&api.Team{Workspace: "other", Name: "squad", Roles: []api.Role{*c.theirs}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.store.CreateSession(&api.Session{
				Name: c.seat, Workspace: "other", Team: "squad", Role: "seat",
				State: api.SessionRunning, PaneID: "%999", CreatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			_, why := started(r.sandboxRig, r.session())
			if c.want == "" {
				if why != "" {
					t.Errorf("held for %q, want the start to go on", why)
				}
				return
			}
			for _, part := range []string{"other/" + c.seat, "no record of its start", c.want, "restart it"} {
				if !strings.Contains(why, part) {
					t.Errorf("held for %q, want it to say %q", why, part)
				}
			}
		})
	}
}

// A seat with no record of its start makes no claim on a clone.
func TestLiveSeatWithNoRecordClaimsNoClone(t *testing.T) {
	r := liveRig(t)
	mustDir(t, filepath.Join(r.work, ".git"))
	inside := filepath.Join(r.work, "out")
	mustDir(t, inside)
	if err := r.store.CreateSession(&api.Session{
		Name: "old-g1-0", Workspace: "other", Team: "gone", Role: "seat", WorkDir: inside,
		State: api.SessionRunning, PaneID: "%999", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	m := oneRole("squad", r.work, r.work, &[]string{".", ".git"})
	if err := m.RecordWriteScopes(r.mgr.ScopeHost(), r.store.ListTeams()); err != nil {
		t.Errorf("refused: %v", err)
	}
}

// gitSeat starts the seat of w/squad with its clone's git folder listed.
func gitSeat(t *testing.T) *sandboxSpawnRig {
	t.Helper()
	r := liveRig(t)
	git := filepath.Join(r.work, ".git")
	mustDir(t, git)
	r.setRole(t, "w/squad", func(role *api.Role) { role.WriteScope.GitDir = git })
	if err := r.mgr.Create(r.session()); err != nil {
		t.Fatalf("start the owner: %v", err)
	}
	return r
}

func oneRole(team, root, work string, paths *[]string) *api.Manifest {
	return &api.Manifest{
		Workspace: api.ManifestWorkspace{Name: "w", Root: root},
		Teams: []api.ManifestTeam{{Name: team, Roles: []api.ManifestRole{{
			Name: "seat", Replicas: 1, WorkDir: work, WritePaths: paths,
			Runtime: api.ManifestRuntime{Command: "/bin/sh", Image: "generic"},
		}}}},
	}
}

func TestLiveSeatKeepsItsClone(t *testing.T) {
	refused := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "is in the clone of") {
			t.Errorf("err = %v, want the live seat's clone refused", err)
		}
	}
	t.Run("an apply that moves the owner and takes the clone", func(t *testing.T) {
		r := gitSeat(t)
		apart, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		m := oneRole("squad", r.work, apart, nil)
		m.Teams = append(m.Teams, oneRole("second", r.work, r.work, nil).Teams...)
		refused(t, m.RecordWriteScopes(r.mgr.ScopeHost(), r.store.ListTeams()))
		// The owner's own role applies again as it was.
		same := oneRole("squad", r.work, r.work, &[]string{".", ".git"})
		if err := same.RecordWriteScopes(r.mgr.ScopeHost(), r.store.ListTeams()); err != nil {
			t.Errorf("the owner's own role is refused: %v", err)
		}
	})
	t.Run("a run after the role is removed", func(t *testing.T) {
		r := gitSeat(t)
		r.removeRoles(t, "w/squad")
		refused(t, api.CheckStoredGit(r.mgr.ScopeHost(), []string{r.work}, r.store.ListTeams(), nil))
	})
	t.Run("a start after the role is replaced", func(t *testing.T) {
		r := gitSeat(t)
		r.removeRoles(t, "w/squad")
		if err := r.store.CreateTeam(&api.Team{
			Name: "second", Workspace: "w", Generation: 1, CreatedAt: time.Now().UTC(),
			Roles: []api.Role{{
				Name: "seat", WritePaths: &[]string{"."}, Runtime: api.Runtime{Command: r.harness},
				WriteScope: &api.WriteScope{WorkDir: r.work, Entries: []api.ScopeEntry{{Path: r.work, Folder: true}}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		s := r.session()
		s.Name, s.Team = "second-g1-0", "second"
		if _, why := started(r.sandboxRig, s); !strings.Contains(why, "is in the clone of") {
			t.Errorf("held for %q, want the live seat's clone refused", why)
		}
	})
}

func TestLiveSeatInACloneBlocksListingItsGitFolder(t *testing.T) {
	r := liveRig(t)
	mustDir(t, filepath.Join(r.work, ".git"))
	inside := filepath.Join(r.work, "out")
	mustDir(t, inside)
	r.startBeside(t, "w", inside, nil)
	r.removeRoles(t, "w/beside")
	m := oneRole("squad", r.work, r.work, &[]string{".", ".git"})
	err := m.RecordWriteScopes(r.mgr.ScopeHost(), r.store.ListTeams())
	if err == nil || !strings.Contains(err.Error(), "live session w/beside-g1-0") {
		t.Errorf("err = %v, want the live seat named", err)
	}
}

// The seat's home is checked again as the last act before the launch.
func TestHomeCheckedBeforeTheLaunch(t *testing.T) {
	for name, move := range map[string]func(t *testing.T, parent, home string){
		"another folder at its path": func(t *testing.T, _, home string) {
			if err := os.Rename(home, home+".was"); err != nil {
				t.Fatal(err)
			}
			mustDir(t, home)
		},
		"a link above it": func(t *testing.T, parent, _ string) {
			if err := os.Rename(parent, parent+".was"); err != nil {
				t.Fatal(err)
			}
			mustLink(t, parent+".was", parent)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := liveRig(t)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(root, "p")
			home := filepath.Join(parent, "home")
			mustDir(t, home)
			r.mgr.SpawnGate = func() string { move(t, parent, home); return "" }
			s := r.session()
			s.HarnessHome = home
			err = r.mgr.Create(s)
			if err == nil || !strings.Contains(err.Error(), "harness home") {
				t.Errorf("Create = %v, want a refusal naming the harness home", err)
			}
		})
	}
}

// With nothing recorded of the prepared home, the check does not pass.
func TestHomeWithNoSnapshotIsNotTheSame(t *testing.T) {
	if samePreparedHome(t.TempDir(), nil) {
		t.Error("a home with no snapshot passed the check")
	}
}

// A seat's record is stored before it starts.
func TestTheRecordIsStoredBeforeTheSeatStarts(t *testing.T) {
	r := liveRig(t)
	s := r.session()
	var at *api.StartRecord
	r.mgr.SpawnGate = func() string {
		if got, err := r.store.GetSession(s.Key()); err == nil {
			at = got.Started
		}
		return ""
	}
	if err := r.mgr.Create(s); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if at == nil || at.Scope == nil || at.Scope.WorkDir != r.work {
		t.Errorf("record before the start = %+v, want the staged scope", at)
	}
}

// When the record cannot be written, the start stops and no seat runs.
func TestAFailedRecordWriteStopsTheStart(t *testing.T) {
	r := liveRig(t)
	s := r.session()
	// The seat's row goes while the start is staged, so the write has nowhere
	// to land.
	r.mgr.NetMounts = func() []string {
		_ = r.store.DeleteSession(s.Key())
		return nil
	}
	if err := r.mgr.Create(s); err == nil || !strings.Contains(err.Error(), "record") {
		t.Errorf("Create = %v, want the failed record write", err)
	}
	// Long enough that a pane made anyway would have run.
	time.Sleep(700 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(r.out, "ran")); err == nil {
		t.Error("the seat ran")
	}
}
