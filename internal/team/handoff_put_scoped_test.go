package team

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// handoff.put is the daemon's own write: a role's write_paths does not change
// it, and a link the seat left at the file's name is still refused.
func TestScopedHandoffPut(t *testing.T) {
	scoped := func() *putFixture {
		f := newPutFixture(t, true)
		if err := f.store.UpdateTeam(f.sess.Workspace+"/"+f.sess.Team, func(tm *api.Team) error {
			paths := []string{}
			for i := range tm.Roles {
				tm.Roles[i].WritePaths = &paths
				tm.Roles[i].WriteScope = &api.WriteScope{}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := scoped()
	if _, err := f.ctrl.PutHandoff(f.token, "notes"); err != nil {
		t.Fatalf("PutHandoff: %v", err)
	}
	f = scoped()
	victim := filepath.Join(realTempDir(t), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, f.path()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ctrl.PutHandoff(f.token, "notes"); !errors.Is(err, ErrHandoffDir) {
		t.Fatalf("err = %v, want ErrHandoffDir", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("the link's target was written through: %q", b)
	}
}
