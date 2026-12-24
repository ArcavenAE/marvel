package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/paths"
)

// seatsLaunch is a scoped seat whose handoff is in marvel's home.
func seatsLaunch(t *testing.T) (*sandboxRig, *api.Session, string) {
	t.Helper()
	// Short, because a marvel home too long for its socket is not accepted.
	tmp, err := os.MkdirTemp("", "mh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	marvelHome, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(paths.HomeEnv, marvelHome)
	r, sess := scopeLaunch(t, false)
	if err := r.store.UpdateTeam("w/squad", func(tm *api.Team) error {
		tm.Roles[0].Shift = &api.ShiftPolicy{Handoff: marvelHome + "/seats/{session}/handoff.md", HandoffMarker: "X"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return r, sess, marvelHome
}

func otherSeat(t *testing.T, r *sandboxRig, state api.SessionState) {
	t.Helper()
	if err := r.store.CreateSession(&api.Session{
		Name: "seat-g1-0", Workspace: "other", Team: "squad", Role: "seat", State: state, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffFolderInMarvelHome(t *testing.T) {
	t.Run("the block names the seat's own folder", func(t *testing.T) {
		r, sess, mh := seatsLaunch(t)
		if _, why := started(r, sess); why != "" {
			t.Fatal(why)
		}
		folder := filepath.Join(mh, "seats", sess.Name)
		if n := strings.Count(sess.WriteBlock, `(subpath "`+folder+`")`); n != 1 {
			t.Errorf("the first rule names the folder %d times", n)
		}
		if n := strings.Count(sess.WriteBlock, `(literal "`+folder+`")`); n != 1 {
			t.Errorf("the third rule names the folder %d times", n)
		}
		if n := strings.Count(sess.WriteBlock, `"`+mh); n != 2 {
			t.Errorf("%d paths in marvel's home, want the folder's two:\n%s", n, sess.WriteBlock)
		}
		for _, d := range []string{filepath.Join(mh, "seats"), folder} {
			if fi, err := os.Lstat(d); err != nil || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v %v", d, fi, err)
			}
		}
	})
	held := func(t *testing.T, want string, prep func(r *sandboxRig, mh, name string)) {
		r, sess, mh := seatsLaunch(t)
		prep(r, mh, sess.Name)
		if _, why := started(r, sess); !strings.Contains(why, want) {
			t.Errorf("held for %q, want %q", why, want)
		}
	}
	link := func(t *testing.T, at string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), at); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the folder is a link", func(t *testing.T) {
		held(t, "is a link or not a folder", func(_ *sandboxRig, mh, name string) { link(t, filepath.Join(mh, "seats", name)) })
	})
	t.Run("seats is a link", func(t *testing.T) {
		held(t, "is a link or not a folder", func(_ *sandboxRig, mh, _ string) { link(t, filepath.Join(mh, "seats")) })
	})
	t.Run("the folder is a file", func(t *testing.T) {
		held(t, "is a link or not a folder", func(_ *sandboxRig, mh, name string) {
			if err := os.MkdirAll(filepath.Join(mh, "seats"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(mh, "seats", name), "x", 0o600)
		})
	})
	t.Run("a live namesake in another workspace", func(t *testing.T) {
		held(t, "another live session has the same handoff folder", func(r *sandboxRig, _, _ string) { otherSeat(t, r, api.SessionRunning) })
	})
	t.Run("a namesake that has ended", func(t *testing.T) {
		r, sess, _ := seatsLaunch(t)
		otherSeat(t, r, api.SessionFailed)
		if _, why := started(r, sess); why != "" {
			t.Errorf("held: %s", why)
		}
		if !strings.Contains(sess.WriteBlock, "/seats/"+sess.Name) {
			t.Error("no folder in the block")
		}
	})
}
