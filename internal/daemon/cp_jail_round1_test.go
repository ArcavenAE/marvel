package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round 1 of the jail's review: the C12 walk follows a root's real path, the C5
// check is tied to the open, C13's mode and owner come from the open descriptor,
// the reserved check refuses when it cannot ask who owns the directory, and the
// guard refuses when no list of marvel's own roots is wired. Every directory
// here is under the test's own scratch directory; the real marvel home is never
// touched.

// A root that is a link into the jail is held by the jail, however it is
// spelled: the walk goes up from where the root really is.
func TestCPJailHoldsARootReachedThroughALink(t *testing.T) {
	for name, setup := range map[string]func(f *jailFixture) string{
		"the root's last component is a link into the jail": func(f *jailFixture) string {
			f.must(os.Mkdir(filepath.Join(f.jail, "m"), 0o755))
			home := filepath.Join(f.base, "home")
			f.must(os.Symlink(filepath.Join(f.jail, "m"), home))
			return home
		},
		"a middle component is a link into a directory inside the jail": func(f *jailFixture) string {
			f.must(os.MkdirAll(filepath.Join(f.jail, "m", "n", "child"), 0o755))
			via := filepath.Join(f.base, "via")
			f.must(os.Symlink(filepath.Join(f.jail, "m", "n"), via))
			return filepath.Join(via, "child")
		},
		"a chain of links ends inside the jail": func(f *jailFixture) string {
			f.must(os.Mkdir(filepath.Join(f.jail, "m"), 0o755))
			hop := filepath.Join(f.base, "hop")
			f.must(os.Symlink(filepath.Join(f.jail, "m"), hop))
			home := filepath.Join(f.base, "home")
			f.must(os.Symlink(hop, home))
			return home
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newJailFixture(t)
			f.roots = []cpRoot{{Class: "marvel home", Path: setup(f)}}
			_, err := f.open()
			r := wantRule(t, err, "C12")
			if !strings.Contains(r.Detail, "marvel home") || !strings.Contains(r.Detail, "holds") {
				t.Errorf("detail %q, want the class and holds", r.Detail)
			}
			noPathText(t, "refusal", r.Error(), f.base)
		})
	}
}

// A root that is a link to a directory outside the jail does not touch it.
func TestCPJailRootLinkedOutsideIsNotRefused(t *testing.T) {
	f := newJailFixture(t)
	home := filepath.Join(f.base, "home")
	f.must(os.Symlink(f.outside, home))
	f.roots = []cpRoot{{Class: "marvel home", Path: home}}
	f.mustOpen()
}

// C5: the configured path must be its own real path at the open, not only at the
// earlier name lookup. A rename and a link put in its place between the two
// reach the same directory, so the identity check alone does not see it.
func TestCPJailRefusedWhenTheConfiguredPathBecomesALinkAtTheOpen(t *testing.T) {
	f := newJailFixture(t)
	f.hook = func(stage string) {
		if stage == "jail-checked" {
			moved := filepath.Join(f.base, "moved")
			f.must(os.Rename(f.jail, moved))
			f.must(os.Symlink(moved, f.jail))
		}
	}
	j, err := f.open()
	if j != nil {
		t.Fatal("a jail came back for a path swapped for a link at the open")
	}
	r := wantRule(t, err, "C5")
	noPathText(t, "refusal", r.Error(), f.base)
}

// C13: mode and owner are read from the open descriptor. A chmod or chown
// between the lstat and the open keeps the inode, so the identity check passes
// and only a read of the descriptor sees it.
func TestCPJailReservedModeChangedAfterTheLstat(t *testing.T) {
	f := newJailFixture(t)
	j := f.mustOpen()
	d, err := j.Reserved()
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	f.hook = func(stage string) {
		if stage == "reserved-lstat" {
			f.must(os.Chmod(filepath.Join(f.jail, ".marvel-cp-tmp"), 0o755))
		}
	}
	d, err = j.Reserved()
	if d != nil {
		_ = d.Close()
		t.Fatal("a descriptor came back for a directory whose mode changed after the lstat")
	}
	wantRule(t, err, "C13")
}

func TestCPJailReservedOwnerChangedAfterTheLstat(t *testing.T) {
	f := newJailFixture(t)
	changed := false
	real := f.env.OwnerOf
	f.env.OwnerOf = func(fi os.FileInfo) int {
		if changed {
			return os.Geteuid() + 1
		}
		return real(fi)
	}
	j := f.mustOpen()
	d, err := j.Reserved()
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	f.hook = func(stage string) {
		if stage == "reserved-lstat" {
			changed = true
		}
	}
	d, err = j.Reserved()
	if d != nil {
		_ = d.Close()
		t.Fatal("a descriptor came back for a directory whose owner changed after the lstat")
	}
	wantRule(t, err, "C13")
}

// A jail built without a way to ask who owns the directory refuses: the check is
// part of C13 and does not pass by being absent.
func TestCPJailReservedRefusesWithoutTheOwnerSeams(t *testing.T) {
	for name, strip := range map[string]func(e *cpJailEnv){
		"no owner lookup": func(e *cpJailEnv) { e.OwnerOf = nil },
		"no daemon uid":   func(e *cpJailEnv) { e.UID = nil },
		"neither":         func(e *cpJailEnv) { e.OwnerOf, e.UID = nil, nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := newJailFixture(t)
			strip(&f.env)
			j := f.mustOpen()
			d, err := j.Reserved()
			if d != nil {
				_ = d.Close()
				t.Fatal("a descriptor came back with no way to check the owner")
			}
			wantRule(t, err, "C13")
		})
	}
}

// The guard refuses to open a jail when no list of marvel's own roots is wired:
// a jail checked against nothing would pass C12 by silence. The refusal is
// audited like any other.
func TestCPGuardOpenJailRefusesWhenNoRootsAreWired(t *testing.T) {
	f := newCPFixture(t)
	adm, err := f.guard.Admit(f.call("file.put", "a.txt"))
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	f.env.Roots = nil
	f.rebuild()
	j, err := f.guard.OpenJail(f.call("file.put", "a.txt"), adm)
	if j != nil {
		_ = j.Close()
		t.Fatal("a jail opened with no roots wired")
	}
	r := wantCPRefusal(t, err, "C12")
	if r.Check != "roots" {
		t.Errorf("refused by check %q, want roots", r.Check)
	}
	lines := f.auditLines()
	if len(lines) == 0 || lines[len(lines)-1]["rule"] != "C12" || lines[len(lines)-1]["outcome"] != "refused" {
		t.Errorf("audit lines %v lack the C12 refusal", lines)
	}
}
