package daemon

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The jail (docs/design/marvel-cp.md, section 3): every file operation of a cp
// call goes through one os.Root opened on the jail, links are refused where a
// walk finds them, an identity check holds the file that was looked at, and the
// jail itself is refused when it is, holds or sits inside a directory marvel
// owns. The tests build real directories and swap files in the hook the code
// calls between a check and its use.

type jailFixture struct {
	t       *testing.T
	base    string // a real path: no link in it
	jail    string
	outside string
	roots   []cpRoot
	env     cpJailEnv
	hook    func(stage string)
}

func newJailFixture(t *testing.T) *jailFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &jailFixture{t: t, base: base, jail: filepath.Join(base, "jail"), outside: filepath.Join(base, "outside")}
	for _, d := range []string{f.jail, f.outside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.env = cpJailEnv{
		Roots:   func() []cpRoot { return f.roots },
		UID:     os.Geteuid,
		OwnerOf: defaultCPEnv().OwnerOf,
		Hook: func(stage string) {
			if f.hook != nil {
				f.hook(stage)
			}
		},
	}
	return f
}

func (f *jailFixture) open(listed ...string) (*cpJail, error) {
	f.t.Helper()
	j, err := openCPJail(f.jail, listed, f.env)
	if j != nil {
		f.t.Cleanup(func() { _ = j.Close() })
	}
	return j, err
}

func (f *jailFixture) mustOpen() *cpJail {
	f.t.Helper()
	j, err := f.open()
	if err != nil || j == nil {
		f.t.Fatalf("open the jail: %v", err)
	}
	return j
}

func (f *jailFixture) write(path, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *jailFixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func wantRule(t *testing.T, err error, rule string) cpRefusal {
	t.Helper()
	return wantCPRefusal(t, err, rule)
}

func TestCPJailOpensARealDirectoryAndTakesFiles(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "d", "a.txt"), "hello")
	j := f.mustOpen()
	if err := j.CheckParents("d/a.txt"); err != nil {
		t.Fatalf("parents of an existing file: %v", err)
	}
	fh, fi, err := j.OpenRead("d/a.txt")
	if err != nil || fh == nil {
		t.Fatalf("open a regular file: %v", err)
	}
	defer func() { _ = fh.Close() }()
	b, _ := io.ReadAll(fh)
	if string(b) != "hello" || fi.Size() != 5 {
		t.Errorf("read %q, size %d, want hello and 5", b, fi.Size())
	}
}

// C5: the jail root is a directory, not a link, and the configured path is its
// own real path.
func TestCPJailRootMustBeARealDirectory(t *testing.T) {
	f := newJailFixture(t)
	file := filepath.Join(f.base, "file")
	f.write(file, "x")
	link := filepath.Join(f.base, "link")
	f.must(os.Symlink(f.jail, link))
	f.must(os.Mkdir(filepath.Join(f.outside, "inner"), 0o755))
	viaLink := link + "/../jail" // not clean: Join would clean it away
	for name, path := range map[string]string{
		"a file":                    file,
		"a link to a directory":     link,
		"a link in an ancestor":     filepath.Join(f.base, "link", "x"),
		"an absent directory":       filepath.Join(f.base, "absent"),
		"a path that is not clean":  viaLink,
		"a relative path":           "jail",
		"a path with a dot element": f.jail + "/./",
	} {
		_, err := openCPJail(path, nil, f.env)
		if err == nil {
			t.Errorf("%s: opened", name)
			continue
		}
		wantRule(t, err, "C5")
	}
}

// C12: the jail is refused when it is, holds or sits inside a root marvel owns,
// compared by file identity, and the refusal names the class and not the path.
func TestCPJailRefusedWhenItMeetsAMarvelRoot(t *testing.T) {
	for _, class := range []string{"marvel home", "company store", "sessions directory", "session working copy", "seat workdir"} {
		t.Run(class, func(t *testing.T) {
			f := newJailFixture(t)
			root := filepath.Join(f.base, "owned")
			f.must(os.MkdirAll(filepath.Join(root, "sub", "deep"), 0o755))
			f.roots = []cpRoot{{Class: class, Path: root}}
			for rel, relation := range map[string]string{".": "is", "sub/deep": "sits inside"} {
				f.jail = filepath.Join(root, rel)
				_, err := f.open()
				r := wantRule(t, err, "C12")
				if !strings.Contains(r.Detail, class) || !strings.Contains(r.Detail, relation) {
					t.Errorf("jail at %q: detail %q, want the class %q and %q", rel, r.Detail, class, relation)
				}
				noPathText(t, "refusal", r.Error(), f.base, root)
			}
			f.jail = f.base // holds the root
			_, err := f.open()
			r := wantRule(t, err, "C12")
			if !strings.Contains(r.Detail, class) || !strings.Contains(r.Detail, "holds") {
				t.Errorf("a jail above the root: detail %q, want the class and holds", r.Detail)
			}
		})
	}
}

func TestCPJailSiblingWithACommonPrefixIsNotRefused(t *testing.T) {
	f := newJailFixture(t)
	sibling := f.jail + "2"
	f.must(os.Mkdir(sibling, 0o755))
	f.roots = []cpRoot{{Class: "marvel home", Path: sibling}}
	f.mustOpen() // a string prefix is not a containment test
	// The other way round: the root's name is a prefix of the jail's name.
	f.jail = sibling
	f.roots = []cpRoot{{Class: "marvel home", Path: filepath.Join(f.base, "jail")}}
	f.mustOpen()
}

// A root spelled in another case from the jail's real path still holds it, on a
// volume that ignores case.
func TestCPJailInsideARootSpelledInAnotherCase(t *testing.T) {
	f := newJailFixture(t)
	f.must(os.Mkdir(filepath.Join(f.jail, "sub"), 0o755))
	upper := filepath.Join(f.base, "JAIL")
	if fi, err := os.Stat(upper); err != nil {
		t.Skip("this volume is case-sensitive")
	} else if jfi, _ := os.Stat(f.jail); !os.SameFile(fi, jfi) {
		t.Skip("this volume is case-sensitive")
	}
	f.jail = filepath.Join(f.jail, "sub")
	f.roots = []cpRoot{{Class: "marvel home", Path: upper}}
	_, err := f.open()
	wantRule(t, err, "C12")
}

// A root listed by a symlink is the same directory: identity, not spelling.
func TestCPJailRootIsComparedByIdentity(t *testing.T) {
	f := newJailFixture(t)
	alias := filepath.Join(f.base, "alias")
	f.must(os.Symlink(f.jail, alias))
	f.roots = []cpRoot{{Class: "seat workdir", Path: alias}}
	_, err := f.open()
	wantRule(t, err, "C12")
}

// The default macOS volume ignores case, so a jail spelled in another case from
// a seat's workdir is the same directory.
func TestCPJailSpelledInAnotherCaseFromAWorkdir(t *testing.T) {
	f := newJailFixture(t)
	other := filepath.Join(f.base, "JAIL")
	if fi, err := os.Stat(other); err != nil {
		t.Skip("this volume is case-sensitive")
	} else if jfi, _ := os.Stat(f.jail); !os.SameFile(fi, jfi) {
		t.Skip("this volume is case-sensitive")
	}
	f.roots = []cpRoot{{Class: "seat workdir", Path: other}}
	_, err := f.open()
	wantRule(t, err, "C12")
}

// An owner-listed root can add refusals. One that does not exist refuses the
// jail, since it could be created inside the jail after the check.
func TestCPJailOwnerListedRoots(t *testing.T) {
	f := newJailFixture(t)
	listed := filepath.Join(f.base, "listed")
	f.must(os.MkdirAll(filepath.Join(listed, "in"), 0o755))
	if _, err := f.open(listed); err != nil {
		t.Fatalf("a listed root beside the jail refused it: %v", err)
	}
	for _, jail := range []string{listed, filepath.Join(listed, "in"), f.base} {
		f.jail = jail
		_, err := f.open(listed)
		r := wantRule(t, err, "C12")
		if !strings.Contains(r.Detail, "owner-listed") {
			t.Errorf("detail %q does not name the owner-listed class", r.Detail)
		}
	}
	f.jail = filepath.Join(f.base, "jail")
	_, err := f.open(filepath.Join(f.base, "no-such-root"))
	r := wantRule(t, err, "C12")
	if !strings.Contains(r.Detail, "does not exist") {
		t.Errorf("detail %q does not say the listed root is absent", r.Detail)
	}
	noPathText(t, "refusal", r.Error(), f.base, "no-such-root")
}

func TestCPJailMarvelRootsAreBuiltFromTheLayout(t *testing.T) {
	f := newJailFixture(t)
	home := filepath.Join(f.base, "mhome")
	runDir := filepath.Join(home, "run")
	store := filepath.Join(f.base, "share", "companies")
	work := filepath.Join(f.base, "work")
	copyDir := filepath.Join(runDir, "sessions", "s1", "company")
	f.must(os.MkdirAll(copyDir, 0o755))
	f.must(os.MkdirAll(filepath.Join(home, "keys"), 0o755))
	f.must(os.MkdirAll(work, 0o755))
	got := map[string]bool{}
	for _, r := range cpMarvelRoots(home, runDir, store, []string{work, filepath.Join(f.base, "gone")}) {
		got[r.Class+"|"+r.Path] = true
	}
	for class, path := range map[string]string{
		"marvel home": home, "sessions directory": filepath.Join(runDir, "sessions"),
		"session working copy": copyDir, "seat workdir": work, "company store": store,
	} {
		if !got[class+"|"+path] {
			t.Errorf("no root of class %q at %q (all: %v)", class, path, got)
		}
	}
	// One in marvel's own keys directory sits inside the home.
	f.roots = cpMarvelRoots(home, runDir, store, nil)
	f.jail = filepath.Join(home, "keys")
	_, err := f.open()
	wantRule(t, err, "C12")
	f.jail = copyDir
	_, err = f.open()
	wantRule(t, err, "C12")
}

// C7: parents must exist, and C6: a link the walk finds on the path is refused.
func TestCPJailParentsMustExistAndBeDirectories(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "file"), "x")
	f.must(os.Symlink(f.outside, filepath.Join(f.jail, "outlink")))
	f.must(os.Mkdir(filepath.Join(f.jail, "real"), 0o755))
	f.must(os.Symlink(filepath.Join(f.jail, "real"), filepath.Join(f.jail, "inlink")))
	j := f.mustOpen()
	for path, rule := range map[string]string{
		"missing/a":        "C7",
		"real/missing/a":   "C7",
		"file/a":           "C7",
		"outlink/a":        "C6",
		"inlink/a":         "C6",
		"real/../inlink/a": "C2",
	} {
		if rule == "C2" {
			continue // string rules run before the jail is asked
		}
		err := j.CheckParents(path)
		r := wantRule(t, err, rule)
		if rule == "C7" && !strings.Contains(r.Detail, "a parent") {
			t.Errorf("%s: detail %q does not say a parent is the problem", path, r.Detail)
		}
	}
	if err := j.CheckParents("real/a"); err != nil {
		t.Errorf("an existing parent: %v", err)
	}
	if err := j.CheckParents("a"); err != nil {
		t.Errorf("no parents: %v", err)
	}
}

// C6, C8, C10 on a read.
func TestCPJailReadRefusesWhatIsNotOneRegularFile(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "ok"), "ok")
	f.write(filepath.Join(f.outside, "secret"), "outside")
	f.must(os.Symlink(filepath.Join(f.jail, "ok"), filepath.Join(f.jail, "inlink")))
	f.must(os.Symlink(filepath.Join(f.outside, "secret"), filepath.Join(f.jail, "outlink")))
	f.must(os.Mkdir(filepath.Join(f.jail, "dir"), 0o755))
	f.must(syscall.Mkfifo(filepath.Join(f.jail, "fifo"), 0o644))
	f.must(os.Link(filepath.Join(f.outside, "secret"), filepath.Join(f.jail, "hard-to-outside")))
	f.must(os.Link(filepath.Join(f.jail, "ok"), filepath.Join(f.jail, "second-name")))
	j := f.mustOpen()
	for name, rule := range map[string]string{
		"inlink": "C6", "outlink": "C6", "dir": "C8", "fifo": "C8", "absent": "C8",
		"hard-to-outside": "C10", "second-name": "C10", "ok": "C10",
	} {
		fh, _, err := j.OpenRead(name)
		if fh != nil {
			_ = fh.Close()
		}
		if name == "ok" {
			// "ok" now has a second name (second-name), so it is refused too.
			wantRule(t, err, rule)
			continue
		}
		r := wantRule(t, err, rule)
		noPathText(t, "refusal", r.Error(), f.base, "secret")
		if fh != nil {
			t.Errorf("%s: a file came back with the refusal", name)
		}
	}
	if err := os.Remove(filepath.Join(f.jail, "second-name")); err != nil {
		t.Fatal(err)
	}
	fh, _, err := j.OpenRead("ok")
	if err != nil || fh == nil {
		t.Fatalf("a regular file with one name: %v", err)
	}
	_ = fh.Close()
}

// C6: a file swapped at the final name between the Lstat and the open is caught
// by comparing the open file with the one the Lstat saw.
func TestCPJailReadCatchesAFileSwappedAfterTheLstat(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "a"), "first")
	f.write(filepath.Join(f.jail, "b"), "second")
	j := f.mustOpen()
	f.hook = func(stage string) {
		if stage == "lstat" {
			f.must(os.Rename(filepath.Join(f.jail, "b"), filepath.Join(f.jail, "a")))
		}
	}
	fh, _, err := j.OpenRead("a")
	if fh != nil {
		b, _ := io.ReadAll(fh)
		_ = fh.Close()
		t.Fatalf("read %q after a swap", b)
	}
	wantRule(t, err, "C6")
}

func TestCPJailReadCatchesALinkSwappedInAtTheFinalName(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "a"), "first")
	f.write(filepath.Join(f.jail, "other"), "other")
	j := f.mustOpen()
	f.hook = func(stage string) {
		if stage == "lstat" {
			f.must(os.Remove(filepath.Join(f.jail, "a")))
			f.must(os.Symlink(filepath.Join(f.jail, "other"), filepath.Join(f.jail, "a")))
		}
	}
	fh, _, err := j.OpenRead("a")
	if fh != nil {
		_ = fh.Close()
		t.Fatal("a file came back through a swapped link")
	}
	if err == nil {
		t.Fatal("no refusal for a link swapped in at the final name")
	}
	var r *cpRefusal
	if !errors.As(err, &r) || (r.Rule != "C6" && r.Rule != "C4") {
		t.Errorf("refused as %v, want C6 or C4", err)
	}
}

// C4: a link swapped into a parent after the walk cannot take the read outside
// the jail, because the open resolves each name against the jail's directory.
func TestCPJailContainsAParentSwappedForALinkOutside(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "d", "f"), "inside")
	f.write(filepath.Join(f.outside, "f"), "OUTSIDE-SECRET")
	j := f.mustOpen()
	f.hook = func(stage string) {
		if stage == "walk" {
			f.must(os.Rename(filepath.Join(f.jail, "d"), filepath.Join(f.jail, "d-moved")))
			f.must(os.Symlink(f.outside, filepath.Join(f.jail, "d")))
		}
	}
	fh, _, err := j.OpenRead("d/f")
	if fh != nil {
		b, _ := io.ReadAll(fh)
		_ = fh.Close()
		t.Fatalf("read %q through a parent swapped for a link", b)
	}
	r := wantRule(t, err, "C4")
	noPathText(t, "refusal", r.Error(), f.base, "OUTSIDE")
}

// A link swapped into a parent that points at another place inside the jail
// stays inside: containment holds, and the read is of a file in the jail.
func TestCPJailParentSwappedForAnInsideLinkStaysInside(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "d", "f"), "d")
	f.write(filepath.Join(f.jail, "e", "f"), "e")
	j := f.mustOpen()
	f.hook = func(stage string) {
		if stage == "walk" {
			f.must(os.Rename(filepath.Join(f.jail, "d"), filepath.Join(f.jail, "d-moved")))
			f.must(os.Symlink(filepath.Join(f.jail, "e"), filepath.Join(f.jail, "d")))
		}
	}
	fh, _, err := j.OpenRead("d/f")
	if err != nil {
		return // refused is fine too: nothing left the jail
	}
	defer func() { _ = fh.Close() }()
	if b, _ := io.ReadAll(fh); string(b) != "e" {
		t.Errorf("read %q, want a file from inside the jail", b)
	}
}

// C9, C10 on a placement target.
func TestCPJailTargetMustBeAbsentOrOneRegularFile(t *testing.T) {
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, "reg"), "x")
	f.write(filepath.Join(f.outside, "secret"), "outside")
	f.must(os.Mkdir(filepath.Join(f.jail, "dir"), 0o755))
	f.must(os.Symlink(filepath.Join(f.jail, "reg"), filepath.Join(f.jail, "link")))
	f.must(syscall.Mkfifo(filepath.Join(f.jail, "fifo"), 0o644))
	f.must(os.Link(filepath.Join(f.outside, "secret"), filepath.Join(f.jail, "hard")))
	j := f.mustOpen()
	fi, exists, err := j.StatTarget("absent")
	if err != nil || exists || fi != nil {
		t.Errorf("an absent target: %v, %v, %v", fi, exists, err)
	}
	fi, exists, err = j.StatTarget("reg")
	if err != nil || !exists || fi == nil || fi.Size() != 1 {
		t.Errorf("a regular target: %v, %v, %v", fi, exists, err)
	}
	for name, rule := range map[string]string{"dir": "C9", "link": "C9", "fifo": "C9", "hard": "C10"} {
		_, _, err := j.StatTarget(name)
		wantRule(t, err, rule)
	}
	for path, rule := range map[string]string{"missing/a": "C7", "reg/a": "C7"} {
		_, _, err := j.StatTarget(path)
		wantRule(t, err, rule)
	}
}

// C13: the reserved directory is verified before every use.
func TestCPJailReservedDirectoryIsCreatedAndVerified(t *testing.T) {
	f := newJailFixture(t)
	j := f.mustOpen()
	d, err := j.Reserved()
	if err != nil || d == nil {
		t.Fatalf("first use: %v", err)
	}
	_ = d.Close()
	fi, err := os.Lstat(filepath.Join(f.jail, ".marvel-cp-tmp"))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the reserved directory is %v, %v, want a directory with mode 0700", fi, err)
	}
	d, err = j.Reserved()
	if err != nil || d == nil {
		t.Fatalf("second use: %v", err)
	}
	_ = d.Close()
}

func TestCPJailReservedDirectoryRefusedWhenNotRight(t *testing.T) {
	for name, setup := range map[string]func(f *jailFixture, p string){
		"a regular file":              func(f *jailFixture, p string) { f.write(p, "x") },
		"a regular file of mode 0700": func(f *jailFixture, p string) { f.write(p, "x"); f.must(os.Chmod(p, 0o700)) },
		"a link to an inside dir": func(f *jailFixture, p string) {
			f.must(os.Mkdir(filepath.Join(f.jail, "real"), 0o700))
			f.must(os.Symlink(filepath.Join(f.jail, "real"), p))
		},
		"a link to an outside dir": func(f *jailFixture, p string) { f.must(os.Symlink(f.outside, p)) },
		"a directory of mode 0755": func(f *jailFixture, p string) { f.must(os.Mkdir(p, 0o755)); f.must(os.Chmod(p, 0o755)) },
		"a directory of mode 0770": func(f *jailFixture, p string) { f.must(os.Mkdir(p, 0o700)); f.must(os.Chmod(p, 0o770)) },
		"a directory of mode 0500": func(f *jailFixture, p string) { f.must(os.Mkdir(p, 0o700)); f.must(os.Chmod(p, 0o500)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newJailFixture(t)
			setup(f, filepath.Join(f.jail, ".marvel-cp-tmp"))
			j := f.mustOpen()
			d, err := j.Reserved()
			if d != nil {
				_ = d.Close()
				t.Fatal("a descriptor came back for a bad reserved directory")
			}
			wantRule(t, err, "C13")
		})
	}
}

func TestCPJailReservedDirectoryRefusedWhenOwnedByAnotherUser(t *testing.T) {
	f := newJailFixture(t)
	j := f.mustOpen()
	d, err := j.Reserved()
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	f.env.OwnerOf = func(os.FileInfo) int { return os.Geteuid() + 1 }
	j2 := f.mustOpen()
	if d, err := j2.Reserved(); d != nil {
		_ = d.Close()
		t.Fatalf("a descriptor came back for a directory of another owner")
	} else {
		wantRule(t, err, "C13")
	}
}

// C13: the directory swapped for a link between the Lstat and the open is
// caught by comparing the open descriptor with the Lstat.
func TestCPJailReservedDirectorySwappedAfterTheLstat(t *testing.T) {
	f := newJailFixture(t)
	j := f.mustOpen()
	d, err := j.Reserved()
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	other := filepath.Join(f.jail, "other")
	f.must(os.Mkdir(other, 0o700))
	f.hook = func(stage string) {
		if stage == "reserved-lstat" {
			f.must(os.Rename(filepath.Join(f.jail, ".marvel-cp-tmp"), filepath.Join(f.jail, "moved")))
			f.must(os.Symlink(other, filepath.Join(f.jail, ".marvel-cp-tmp")))
		}
	}
	d, err = j.Reserved()
	if d != nil {
		_ = d.Close()
		t.Fatal("a descriptor came back for a directory swapped for a link")
	}
	wantRule(t, err, "C13")
}

// The guard opens the jail for an admitted call and audits a refusal.
func TestCPGuardOpenJailRefusesAndAudits(t *testing.T) {
	f := newCPFixture(t)
	adm, err := f.guard.Admit(f.call("file.put", "a.txt"))
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	f.env.Roots = func() []cpRoot { return []cpRoot{{Class: "marvel home", Path: f.jail}} }
	f.rebuild()
	j, err := f.guard.OpenJail(f.call("file.put", "a.txt"), adm)
	if j != nil {
		_ = j.Close()
		t.Fatal("a jail that is marvel's home was opened")
	}
	r := wantCPRefusal(t, err, "C12")
	lines := f.auditLines()
	if len(lines) == 0 || lines[len(lines)-1]["rule"] != "C12" || lines[len(lines)-1]["outcome"] != "refused" {
		t.Errorf("audit lines %v lack the C12 refusal", lines)
	}
	if lines[len(lines)-1]["detail"] != r.Detail {
		t.Errorf("audit detail %v differs from the refusal %q", lines[len(lines)-1]["detail"], r.Detail)
	}
	if got := len(f.events.all()); got == 0 {
		t.Error("no event for the jail refusal")
	}
	f.env.Roots = func() []cpRoot { return nil }
	f.rebuild()
	j, err = f.guard.OpenJail(f.call("file.put", "a.txt"), adm)
	if err != nil || j == nil {
		t.Fatalf("an unrelated jail: %v", err)
	}
	_ = j.Close()
}

// A root the owner listed in the policy reaches the jail check.
func TestCPGuardOpenJailHonoursTheOwnersRefusedRoots(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(strings.Replace(f.policyDoc(), "directions = [\"put\", \"get\"]\n\n[[", "directions = [\"put\", \"get\"]\nrefuse_roots = [\""+filepath.Dir(f.jail)+"\"]\n\n[[", 1))
	adm, err := f.guard.Admit(f.call("file.get", "a.txt"))
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	if len(adm.RefuseRoots) != 1 {
		t.Fatalf("the admission carries %v, want the listed root", adm.RefuseRoots)
	}
	j, err := f.guard.OpenJail(f.call("file.get", "a.txt"), adm)
	if j != nil {
		_ = j.Close()
		t.Fatal("a jail inside an owner-listed root was opened")
	}
	r := wantCPRefusal(t, err, "C12")
	noPathText(t, "refusal", r.Error(), f.root)
}

// A refusal's detail names the check and never the caller's path, or any part
// of it (the cpRefusal contract), so it can be audited and sent on the wire
// without the name a caller chose. Every jail refusal below is built from a
// path whose components carry a marker.
func TestCPJailRefusalsNeverCarryTheCallersPath(t *testing.T) {
	const m = "zq9marker"
	f := newJailFixture(t)
	f.write(filepath.Join(f.jail, m+"file"), "x")
	f.must(os.Symlink(f.outside, filepath.Join(f.jail, m+"link")))
	f.must(os.Mkdir(filepath.Join(f.jail, m+"dir"), 0o755))
	f.must(syscall.Mkfifo(filepath.Join(f.jail, m+"fifo"), 0o644))
	f.must(os.Link(filepath.Join(f.jail, m+"file"), filepath.Join(f.jail, m+"second")))
	j := f.mustOpen()
	var errs []error
	for _, p := range []string{
		m + "missing/a", m + "file/a", m + "link/a", m + "dir/" + m + "missing/a",
		m + "dir/" + m + "link/a",
	} {
		errs = append(errs, j.CheckParents(p))
		_, _, err := j.StatTarget(p)
		errs = append(errs, err)
		fh, _, err := j.OpenRead(p)
		if fh != nil {
			_ = fh.Close()
		}
		errs = append(errs, err)
	}
	for _, p := range []string{m + "link", m + "dir", m + "fifo", m + "file", m + "absent"} {
		fh, _, err := j.OpenRead(p)
		if fh != nil {
			_ = fh.Close()
		}
		errs = append(errs, err)
		_, _, err = j.StatTarget(p)
		errs = append(errs, err)
	}
	f.must(os.Symlink(f.outside, filepath.Join(f.jail, m+"dir", m+"link")))
	seen := 0
	for _, err := range errs {
		if err == nil {
			continue
		}
		seen++
		if r := wantRule(t, err, cpRuleOf(err)); strings.Contains(r.Detail, m) || strings.Contains(r.Error(), m) {
			t.Errorf("refusal %v carries the caller's path", r)
		}
	}
	if seen < 10 {
		t.Errorf("only %d refusals were produced; the test did not reach the checks", seen)
	}
}

func cpRuleOf(err error) string {
	var r *cpRefusal
	if errors.As(err, &r) {
		return r.Rule
	}
	return ""
}

// A relative root stays relative through EvalSymlinks, so the walk over its
// ancestors would end at "." and match nothing. A root that is not absolute is
// refused as C12 before the walk, whether or not the owner or marvel listed it.
func TestCPJailRefusesARootThatIsNotAbsolute(t *testing.T) {
	for _, path := range []string{"owned", "./owned", "../owned", "."} {
		t.Run(path, func(t *testing.T) {
			f := newJailFixture(t)
			f.roots = []cpRoot{{Class: "seat workdir", Path: path}}
			_, err := f.open()
			r := wantRule(t, err, "C12")
			if !strings.Contains(r.Detail, "not absolute") || !strings.Contains(r.Detail, "seat workdir") {
				t.Errorf("detail %q does not name the class and say the root is not absolute", r.Detail)
			}
		})
	}
	f := newJailFixture(t)
	_, err := f.open("relative-root")
	r := wantRule(t, err, "C12")
	if !strings.Contains(r.Detail, "owner-listed") || !strings.Contains(r.Detail, "not absolute") {
		t.Errorf("detail %q does not name an owner-listed root that is not absolute", r.Detail)
	}
}

// cp never writes into a library folder: the company store, which marvel lists
// itself, or an installed library folder, which the owner lists. Both are kept
// out whether the jail or the folder is reached by path or through a link.
func TestCPJailKeepsOutOfLibraryFolders(t *testing.T) {
	kinds := map[string]func(f *jailFixture, library string) error{
		"company store": func(f *jailFixture, library string) error {
			f.roots = []cpRoot{{Class: "company store", Path: library}}
			_, err := f.open()
			return err
		},
		"installed library": func(f *jailFixture, library string) error {
			_, err := f.open(library)
			return err
		},
	}
	// Each case sets the jail and returns the folder as it is listed.
	cases := map[string]struct {
		rule  string
		setUp func(f *jailFixture, library string) string
	}{
		"the jail is inside the folder": {"C12", func(f *jailFixture, library string) string {
			f.jail = filepath.Join(library, "pack")
			return library
		}},
		"the jail holds the folder": {"C12", func(f *jailFixture, library string) string {
			f.jail = f.base
			return library
		}},
		"the jail is a link into the folder": {"C5", func(f *jailFixture, library string) string {
			f.jail = filepath.Join(f.base, "link")
			f.must(os.Symlink(filepath.Join(library, "pack"), f.jail))
			return library
		}},
		"the jail is under a link into the folder": {"C5", func(f *jailFixture, library string) string {
			alias := filepath.Join(f.base, "alias")
			f.must(os.Symlink(library, alias))
			f.jail = filepath.Join(alias, "pack")
			return library
		}},
		"the folder is a link to a directory inside the jail": {"C12", func(f *jailFixture, _ string) string {
			inside := filepath.Join(f.jail, "library")
			f.must(os.Mkdir(inside, 0o755))
			alias := filepath.Join(f.base, "alias")
			f.must(os.Symlink(inside, alias))
			return alias
		}},
		"the folder is a link to a directory holding the jail": {"C12", func(f *jailFixture, library string) string {
			f.jail = filepath.Join(library, "pack")
			alias := filepath.Join(f.base, "alias")
			f.must(os.Symlink(library, alias))
			return alias
		}},
	}
	for kind, open := range kinds {
		for name, c := range cases {
			t.Run(kind+"/"+name, func(t *testing.T) {
				f := newJailFixture(t)
				library := filepath.Join(f.base, "library")
				f.must(os.MkdirAll(filepath.Join(library, "pack"), 0o755))
				listed := c.setUp(f, library)
				wantRule(t, open(f, listed), c.rule)
			})
		}
	}
}
