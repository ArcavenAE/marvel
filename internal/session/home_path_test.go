//go:build unix

package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// A private harness home is handed to a seat only when every directory the
// path goes through, links followed, can be changed by this user or root alone.
// A sticky directory counts, since only the owner of an entry can replace it.
func TestAHarnessHomeNeedsAPathOnlyItsOwnerCanChange(t *testing.T) {
	t.Parallel()
	needTrustedTempDir(t)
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
	needTrustedTempDir(t)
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

// needTrustedTempDir skips where the host's temp directory would itself be
// refused, since every layout built under it would be.
func needTrustedTempDir(t *testing.T) {
	t.Helper()
	if why := homePathRefusal(os.TempDir(), os.Geteuid()); why != "" {
		t.Skipf("the temp directory on this host can be changed by another account: %s", why)
	}
}

// A refused launch makes no home, however often it is tried, also for a harness
// that names a new home at each launch. The refusal says what to correct.
func TestARefusedHomePathLeavesNothingAndSaysWhatToCorrect(t *testing.T) {
	needTrustedTempDir(t)
	mgr, launch := freehandLaunch(t, fakeSecrets{}, time.Second)
	ring := events.NewRing(64)
	mgr.Events = ring
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(root, "open")
	base := filepath.Join(open, "h")
	for _, dir := range []string{open, base} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	mgr.HarnessHomeDir = base
	var why string
	for _, name := range []string{"a", "b", "a"} {
		if why = launch(name).homeRefusal; why == "" {
			t.Fatalf("launch %s was planned", name)
		}
	}
	left, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("%d directories were left by refused launches", len(left))
	}
	_ = mgr.refuseHarnessHome(&api.Session{Name: "a", Workspace: "w", Team: "squad", Role: "seat"}, why)
	evs := ring.Snapshot(events.Filter{}, 10)
	if len(evs) == 0 {
		t.Fatal("no refusal was recorded")
	}
	msg := evs[len(evs)-1].Message
	if !strings.Contains(msg, "correct its owner or mode") || strings.Contains(msg, "remove or fix") {
		t.Errorf("refusal = %q", msg)
	}
}
