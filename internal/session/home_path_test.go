//go:build unix

package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A private harness home is handed to a seat only when every directory the
// path goes through, links followed, can be changed by this user or root alone.
// A sticky directory counts, since only the owner of an entry can replace it.
func TestAHarnessHomeNeedsAPathOnlyItsOwnerCanChange(t *testing.T) {
	t.Parallel()
	mkdir := func(t *testing.T, path string, mode os.FileMode) string {
		t.Helper()
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := func(t *testing.T, target, at string) string {
		t.Helper()
		if err := os.Symlink(target, at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	// Each case returns the home base it sets up under root.
	cases := []struct {
		name    string
		base    func(t *testing.T, root string) string
		refused bool
	}{
		{"owner only", func(t *testing.T, root string) string {
			return mkdir(t, filepath.Join(root, "h"), 0o700)
		}, false},
		{"others may write above", func(t *testing.T, root string) string {
			open := mkdir(t, filepath.Join(root, "open"), 0o777)
			return mkdir(t, filepath.Join(open, "h"), 0o700)
		}, true},
		{"group may write above", func(t *testing.T, root string) string {
			open := mkdir(t, filepath.Join(root, "open"), 0o770)
			return mkdir(t, filepath.Join(open, "h"), 0o700)
		}, true},
		{"sticky above", func(t *testing.T, root string) string {
			sticky := mkdir(t, filepath.Join(root, "sticky"), 0o777|os.ModeSticky)
			return mkdir(t, filepath.Join(sticky, "h"), 0o700)
		}, false},
		{"link to a sound tree", func(t *testing.T, root string) string {
			sound := mkdir(t, filepath.Join(root, "sound"), 0o700)
			mkdir(t, filepath.Join(sound, "h"), 0o700)
			return filepath.Join(link(t, sound, filepath.Join(root, "l")), "h")
		}, false},
		{"link kept in an open directory", func(t *testing.T, root string) string {
			sound := mkdir(t, filepath.Join(root, "sound"), 0o700)
			mkdir(t, filepath.Join(sound, "h"), 0o700)
			open := mkdir(t, filepath.Join(root, "open"), 0o777)
			return filepath.Join(link(t, sound, filepath.Join(open, "l")), "h")
		}, true},
		{"second link kept in an open directory", func(t *testing.T, root string) string {
			sound := mkdir(t, filepath.Join(root, "sound"), 0o700)
			mkdir(t, filepath.Join(sound, "h"), 0o700)
			open := mkdir(t, filepath.Join(root, "open"), 0o777)
			second := link(t, "../sound", filepath.Join(open, "l"))
			return filepath.Join(link(t, second, filepath.Join(root, "first")), "h")
		}, true},
		{"link into an open tree", func(t *testing.T, root string) string {
			open := mkdir(t, filepath.Join(root, "open"), 0o777)
			mkdir(t, filepath.Join(open, "h"), 0o700)
			return filepath.Join(link(t, open, filepath.Join(root, "l")), "h")
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newSandboxRig(t, api.Role{}, api.PlacementLocalhost)
			root := t.TempDir()
			if err := os.Chmod(root, 0o700); err != nil {
				t.Fatal(err)
			}
			r.mgr.HarnessHomeDir = c.base(t, root)
			sess := r.session()
			sess.HarnessHome = ""
			sess.Runtime = api.Runtime{Name: "any-name", Command: r.harness}
			plan := r.mgr.planLaunch(sess)
			switch {
			case c.refused && plan.homeRefusal == "":
				t.Errorf("launch planned with a home at %q, want a refusal", sess.HarnessHome)
			case !c.refused && plan.homeRefusal != "":
				t.Errorf("refused: %s", plan.homeRefusal)
			case !c.refused && sess.HarnessHome == "":
				t.Error("no private home was made")
			}
		})
	}
}

// The temp paths an operating system reaches through its own links pass.
func TestTheUsualSystemPathsAreTrustedForAHome(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"/tmp", "/var/tmp", os.TempDir(), t.TempDir()} {
		if why := homePathRefusal(p, os.Geteuid()); why != "" {
			t.Errorf("%s: %s", p, why)
		}
	}
}

// A directory or a name that belongs to another account is not passed through.
func TestAHomePathThroughAnotherAccountsDirectoryIsRefused(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root is trusted, so no other euid can stand in")
	}
	if why := homePathRefusal(t.TempDir(), os.Geteuid()+1); why == "" {
		t.Error("a path owned by another account was accepted")
	}
}
