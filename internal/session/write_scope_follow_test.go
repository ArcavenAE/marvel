package session

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

func otherRole(t *testing.T, r *sandboxRig, role api.Role) {
	t.Helper()
	role.Name = "seat"
	if err := r.store.CreateTeam(&api.Team{Workspace: "other", Name: "squad", Roles: []api.Role{role}}); err != nil {
		t.Fatal(err)
	}
}

func TestProfilePathThatCannotBeFollowedHoldsTheStart(t *testing.T) {
	for name, place := range map[string]func(t *testing.T, r *sandboxRig, away string) string{
		"a longer chain than the walk follows": func(t *testing.T, _ *sandboxRig, away string) string {
			to := filepath.Join(away, "p.sb")
			for i := 20; i >= 1; i-- {
				at := filepath.Join(away, "l"+strconv.Itoa(i))
				mustLink(t, to, at)
				to = at
			}
			if _, err := os.Stat(to); err != nil {
				t.Fatalf("the system cannot open the chain: %v", err)
			}
			return to
		},
		"a link to a name that does not exist yet": func(t *testing.T, r *sandboxRig, away string) string {
			mustLink(t, filepath.Join(r.work, "mid"), filepath.Join(away, "first"))
			return filepath.Join(away, "first", "p.sb")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, sess := scopeLaunch(t, false)
			away, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(away, "p.sb"), "(version 1)\n(allow default)\n", 0o644)
			otherRole(t, r, api.Role{SandboxProfile: place(t, r, away)})
			if _, why := started(r, sess); !strings.Contains(why, "cannot be followed to its end") || !strings.Contains(why, "other/squad/seat") {
				t.Errorf("held for %q, want the path that cannot be followed", why)
			}
		})
	}
}

func TestGuardFileInAWritePathHoldsTheStart(t *testing.T) {
	r, sess := scopeLaunch(t, false)
	at := filepath.Join(r.work, "guard")
	writeFile(t, at, "#!/bin/sh\nexit 0\n", 0o755)
	otherRole(t, r, api.Role{Runtime: api.Runtime{Name: "freehand", Freehand: &api.FreehandRuntime{Guard: at}}})
	if _, why := started(r, sess); !strings.Contains(why, "guard file") || !strings.Contains(why, "other/squad/seat") {
		t.Errorf("held for %q, want the role's guard file named", why)
	}
}

// A freehand seat takes write_paths as a codex seat does.
func TestFreehandSeatWithWritePaths(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, false)
	guard := filepath.Join(t.TempDir(), "guard")
	writeFile(t, guard, "#!/bin/sh\nexit 0\n", 0o755)
	sess.Runtime = api.Runtime{
		Name: "freehand", Command: "freehand", Mode: api.RuntimeModeHeadless, Prompt: "review",
		Freehand: &api.FreehandRuntime{Guard: guard},
	}
	r.mgr.StreamDir = t.TempDir()
	if err := os.Chmod(r.mgr.StreamDir, 0o700); err != nil {
		t.Fatal(err)
	}
	plan, why := started(r, sess)
	if why != "" || plan.homeRefusal != "" {
		t.Fatalf("held: %q %q", why, plan.homeRefusal)
	}
	if text := staged(t, plan); !strings.Contains(text, writeBlockHeader) {
		t.Errorf("no write block:\n%s", text)
	}
	// A refused launch is a stub with no prompt in it.
	if !strings.Contains(plan.command, "review") {
		t.Errorf("the adapter refused the launch: %s", plan.command)
	}
}

// A role that names freehand by its command path is held for that, not for a
// change under it.
func TestFreehandByCommandPathIsHeldForTheAdaptersReason(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, false)
	sess.Runtime = api.Runtime{Name: "/opt/tools/freehand", Command: "/opt/tools/freehand"}
	plan := r.mgr.planLaunch(sess)
	fail := plan.sandboxFail
	if fail == nil {
		fail = r.mgr.unwrappedProfiledLaunch(sess, true, plan)
	}
	if fail == nil {
		t.Fatalf("not held: %s", plan.command)
	}
	if !strings.Contains(fail.msg, "no-adapter") || strings.Contains(fail.msg, "changed before") {
		t.Errorf("held for %q, want the adapter's reason", fail.msg)
	}
}

// When the record cannot be written and the row cannot be removed either, the
// failed removal is logged and a later pass removes the row.
func TestAPendingRowThatCouldNotBeRemovedIsDroppedLater(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r := liveRig(t)
	s := r.session()
	r.mgr.startRecordPut = func(string, *api.StartRecord) error { return errors.New("made-up write fault") }
	r.mgr.pendingRowDrop = func(string) error { return errors.New("made-up delete fault") }
	if err := r.mgr.Create(s); err == nil {
		t.Fatal("the start went on with no record")
	}
	if !strings.Contains(out.String(), "made-up delete fault") {
		t.Errorf("the failed removal is not logged: %s", out.String())
	}
	if _, err := r.store.GetSession(s.Key()); err != nil {
		t.Fatalf("the row is already gone: %v", err)
	}
	r.mgr.pendingRowDrop = nil
	r.mgr.ReapDead()
	if _, err := r.store.GetSession(s.Key()); err == nil {
		t.Error("the pending row with no pane is still there after a later pass")
	}
}

// The later pass removes only the row whose removal failed, not another start's
// row under the same key.
func TestALaterPassSparesAnotherRowUnderTheSameKey(t *testing.T) {
	r := liveRig(t)
	s := r.session()
	r.mgr.startRecordPut = func(string, *api.StartRecord) error { return errors.New("made-up write fault") }
	r.mgr.pendingRowDrop = func(string) error { return errors.New("made-up delete fault") }
	if err := r.mgr.Create(s); err == nil {
		t.Fatal("the start went on with no record")
	}
	r.mgr.pendingRowDrop = nil
	// Something else removes the row, and a new start makes its own.
	if err := r.store.DeleteSession(s.Key()); err != nil {
		t.Fatal(err)
	}
	next := r.session()
	next.State, next.CreatedAt = api.SessionPending, s.CreatedAt.Add(time.Second)
	if err := r.store.CreateSession(next); err != nil {
		t.Fatal(err)
	}
	r.mgr.ReapDead()
	if _, err := r.store.GetSession(s.Key()); err != nil {
		t.Errorf("the new start's row was removed: %v", err)
	}
}
