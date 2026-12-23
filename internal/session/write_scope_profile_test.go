package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A run uses the profile the seat started with.
func TestRunUsesTheProfileTheSeatStartedWith(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, true)
	writeFile(t, r.profile, "(version 1)\n(allow default)\n(deny file-read* (literal \"/at-start\"))\n", 0o644)
	if _, why := started(r, sess); why != "" {
		t.Fatal(why)
	}
	plan, err := r.mgr.PrepareRun(*sess, "(version 1)\n(allow default)\n(allow file-write-data (literal \"/later\"))\n", api.RunSandboxedRequest{Argv: []string{"/bin/true"}})
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if !strings.Contains(plan.Composed, "/at-start") || strings.Contains(plan.Composed, "/later") {
		t.Errorf("the run does not carry the profile of the start:\n%s", plan.Composed)
	}
}

// With no profile on record, a run checks the one it is given as a start does.
func TestRunWithNoRecordedProfileIsChecked(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, true)
	if _, why := started(r, sess); why != "" {
		t.Fatal(why)
	}
	sess.Started = nil
	_, err := r.mgr.PrepareRun(*sess, "(version 1)\n(allow default)\n(allow file-write-data (literal \"/later\"))\n", api.RunSandboxedRequest{Argv: []string{"/bin/true"}})
	if err == nil || !strings.Contains(err.Error(), "narrower file-write allow") {
		t.Errorf("PrepareRun = %v, want the profile refused", err)
	}
}

// A role's own profile file can't be in a write path.
func TestProfileFileInAWritePathHoldsTheStart(t *testing.T) {
	for name, place := range map[string]func(t *testing.T, r *sandboxRig) string{
		"in a folder entry": func(_ *testing.T, r *sandboxRig) string { return filepath.Join(r.work, "p.sb") },
		"a link in a folder entry": func(t *testing.T, r *sandboxRig) string {
			at := filepath.Join(r.work, "p.sb")
			mustLink(t, r.profile, at)
			return at
		},
		"in the handoff folder": func(t *testing.T, r *sandboxRig) string {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := r.store.UpdateTeam("w/squad", func(tm *api.Team) error {
				tm.Roles[0].Shift = &api.ShiftPolicy{Handoff: root + "/{session}/handoff.md", HandoffMarker: "X"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			mustDir(t, filepath.Join(root, "seat-g1-0"))
			return filepath.Join(root, "seat-g1-0", "p.sb")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, sess := scopeLaunch(t, false)
			at := place(t, r)
			if _, err := os.Lstat(at); err != nil {
				writeFile(t, at, "(version 1)\n(allow default)\n", 0o644)
			}
			if err := r.store.CreateTeam(&api.Team{Workspace: "other", Name: "squad", Roles: []api.Role{{Name: "seat", SandboxProfile: at}}}); err != nil {
				t.Fatal(err)
			}
			if _, why := started(r, sess); !strings.Contains(why, "sandbox profile") || !strings.Contains(why, "other/squad/seat") {
				t.Errorf("held for %q, want the role's profile file named", why)
			}
		})
	}
}

// The login file has a rule of its own against being linked.
func TestLoginFileCannotBeLinked(t *testing.T) {
	t.Parallel()
	block, err := writeBlock(writeRule{HarnessHome: "/h", LoginFile: "/login/auth.json", Scope: api.WriteScope{WorkDir: "/w"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(block, `(deny file-link (literal "/login/auth.json"))`) {
		t.Errorf("no rule against linking the login file:\n%s", block)
	}
	without, err := writeBlock(writeRule{HarnessHome: "/h", Scope: api.WriteScope{WorkDir: "/w"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without, "file-link") {
		t.Errorf("a link rule with no login file:\n%s", without)
	}
}

// The same walk holds a start.
func TestLinkOnTheWayToAProfileFileHoldsTheStart(t *testing.T) {
	for name, place := range map[string]func(t *testing.T, r *sandboxRig, away string) string{
		"a folder link in the entry": func(t *testing.T, r *sandboxRig, away string) string {
			mustLink(t, away, filepath.Join(r.work, "profiles"))
			return filepath.Join(r.work, "profiles", "p.sb")
		},
		"a link outside, through a link in the entry": func(t *testing.T, r *sandboxRig, away string) string {
			mustLink(t, away, filepath.Join(r.work, "mid"))
			first := filepath.Join(away, "first")
			mustLink(t, filepath.Join(r.work, "mid"), first)
			return filepath.Join(first, "p.sb")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, sess := scopeLaunch(t, false)
			away, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(away, "p.sb"), "(version 1)\n(allow default)\n", 0o644)
			at := place(t, r, away)
			if err := r.store.CreateTeam(&api.Team{Workspace: "other", Name: "squad", Roles: []api.Role{{Name: "seat", SandboxProfile: at}}}); err != nil {
				t.Fatal(err)
			}
			if _, why := started(r, sess); !strings.Contains(why, "sandbox profile") || !strings.Contains(why, "other/squad/seat") {
				t.Errorf("held for %q, want the role's profile file named", why)
			}
		})
	}
}
