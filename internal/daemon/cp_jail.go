package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// cpRoot is a directory a cp jail may not be, hold or sit inside (C12).
type cpRoot struct {
	Class string
	Path  string
	// MustExist makes an absent root a refusal: a root the owner listed could
	// be created inside the jail after the check.
	MustExist bool
}

// cpJailEnv holds the jail's seams to the host.
type cpJailEnv struct {
	Roots   func() []cpRoot
	UID     func() int
	OwnerOf func(fi os.FileInfo) int
	// Hook is called between a check and the use of its result, so a test can
	// swap a file there. It is nil outside tests.
	Hook func(stage string)
}

func (e cpJailEnv) hook(stage string) {
	if e.Hook != nil {
		e.Hook(stage)
	}
}

// cpJail is one call's open jail (C4). Every operation after the open goes
// through the os.Root, which resolves each name against the opened directory
// and refuses any resolution that leaves it, so a link swapped in after a check
// cannot take an operation outside.
type cpJail struct {
	root *os.Root
	env  cpJailEnv
}

// openCPJail checks the jail root (C5), refuses it when it is, holds or sits
// inside a root marvel owns or one the owner listed (C12), and opens it (C4).
func openCPJail(path string, listed []string, env cpJailEnv) (*cpJail, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, cpRefuse("C5", "the jail path is not absolute and clean")
	}
	fi, err := os.Lstat(path)
	switch {
	case err != nil:
		return nil, cpRefuse("C5", "the jail cannot be read")
	case !fi.IsDir():
		return nil, cpRefuse("C5", "the jail is not a directory, or is a link")
	}
	if real, err := filepath.EvalSymlinks(path); err != nil || real != path {
		return nil, cpRefuse("C5", "the jail path is not its own real path")
	}
	roots := []cpRoot{}
	if env.Roots != nil {
		roots = append(roots, env.Roots()...)
	}
	for _, l := range listed {
		roots = append(roots, cpRoot{Class: "owner-listed root", Path: l, MustExist: true})
	}
	if err := checkCPRoots(path, fi, roots); err != nil {
		return nil, err
	}
	env.hook("jail-checked")
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, cpRefuse("C5", "the jail cannot be opened")
	}
	// The jail the root holds is the one that was checked.
	rfi, err := root.Stat(".")
	if err != nil || !os.SameFile(rfi, fi) {
		_ = root.Close()
		return nil, cpRefuse("C5", "the jail changed while it was opened")
	}
	// The configured path must still be the jail's own real path now that the
	// directory is open. A rename and a link put in its place before the open
	// reach the same directory, so identity alone does not see it; the name is
	// read again against the open descriptor.
	if lfi, err := os.Lstat(path); err != nil || !lfi.IsDir() || !os.SameFile(lfi, rfi) {
		_ = root.Close()
		return nil, cpRefuse("C5", "the jail path is not its own real path at the open")
	}
	if real, err := filepath.EvalSymlinks(path); err != nil || real != path {
		_ = root.Close()
		return nil, cpRefuse("C5", "the jail path is not its own real path at the open")
	}
	return &cpJail{root: root, env: env}, nil
}

// checkCPRoots compares the jail with every root by file identity, never by
// string, since the default macOS volume ignores case.
func checkCPRoots(jail string, jfi os.FileInfo, roots []cpRoot) error {
	for _, r := range roots {
		// A relative root stays relative through EvalSymlinks, so the walk over
		// its ancestors would end at "." and match nothing. Refuse it first.
		if !filepath.IsAbs(r.Path) {
			return cpRefuse("C12", "the "+r.Class+" is not absolute, so the jail cannot be compared with it")
		}
		// A root is compared where it really is. Its spelled ancestors are not
		// its real ancestors when a component is a link, so a marvel home that
		// links into the jail would pass a walk up the spelled path.
		real, err := filepath.EvalSymlinks(r.Path)
		var rfi os.FileInfo
		if err == nil {
			rfi, err = os.Stat(real)
		}
		if err != nil {
			if r.MustExist {
				return cpRefuse("C12", "the "+r.Class+" does not exist, so the jail cannot be compared with it")
			}
			continue
		}
		if os.SameFile(rfi, jfi) {
			return cpRefuse("C12", "the jail is the "+r.Class)
		}
		if cpAncestorIs(jail, rfi) {
			return cpRefuse("C12", "the jail sits inside the "+r.Class)
		}
		if cpAncestorIs(real, jfi) {
			return cpRefuse("C12", "the jail holds the "+r.Class)
		}
	}
	return nil
}

// cpAncestorIs reports whether a directory above path is the file fi.
func cpAncestorIs(path string, fi os.FileInfo) bool {
	for dir := filepath.Dir(path); ; {
		if di, err := os.Stat(dir); err == nil && os.SameFile(di, fi) {
			return true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false
		}
		dir = up
	}
}

// cpMarvelRoots lists the directories of marvel's own that no jail may meet
// (C12): its home, the company store, the sessions directory, each session's
// working copy and every seat's workdir. A root that does not exist is skipped
// by the check, so a host that has none of them still opens a jail.
func cpMarvelRoots(home, runDir, companyStore string, workdirs []string) []cpRoot {
	sessions := filepath.Join(runDir, "sessions")
	roots := []cpRoot{
		{Class: "marvel home", Path: home},
		{Class: "company store", Path: companyStore},
		{Class: "sessions directory", Path: sessions},
	}
	if entries, err := os.ReadDir(sessions); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				roots = append(roots, cpRoot{Class: "session working copy", Path: filepath.Join(sessions, e.Name(), "company")})
			}
		}
	}
	for _, w := range workdirs {
		roots = append(roots, cpRoot{Class: "seat workdir", Path: w})
	}
	return roots
}

// Close releases the jail's directory.
func (j *cpJail) Close() error { return j.root.Close() }

// cpJailError turns an error from an os.Root call into a refusal. A name that
// is missing is the caller's to name; a link loop is C6; a component that is
// not a directory is C7; anything else, including the root's refusal of a
// resolution that leaves the jail, is C4.
func cpJailError(err error, missing error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missing
	case errors.Is(err, syscall.ELOOP):
		return cpRefuse("C6", "a link is on the path")
	case errors.Is(err, syscall.ENOTDIR):
		return cpRefuse("C7", "a parent is not a directory")
	}
	return cpRefuse("C4", "the path does not resolve inside the jail")
}

// CheckParents lstats each parent of rel through the root (C6, C7): a link is
// refused, a missing or non-directory parent is refused. The detail is fixed text
// and does not repeat the parent's name (the cpRefusal contract).
func (j *cpJail) CheckParents(rel string) error {
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		name := strings.Join(parts[:i], "/")
		fi, err := j.root.Lstat(name)
		if err != nil {
			return cpJailError(err, cpRefuse("C7", "a parent does not exist"))
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			return cpRefuse("C6", "a parent is a link")
		case !fi.IsDir():
			return cpRefuse("C7", "a parent is not a directory")
		}
	}
	return nil
}

func cpLinkCount(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return cpNlink(st)
	}
	return 0
}

// OpenRead opens a regular file with one name for reading (C6, C8, C10). It
// lstats the name through the root, opens it, and requires the open file to be
// the one the lstat saw, so a swap between the two is refused.
func (j *cpJail) OpenRead(rel string) (*os.File, os.FileInfo, error) {
	if err := j.CheckParents(rel); err != nil {
		return nil, nil, err
	}
	j.env.hook("walk")
	lfi, err := j.root.Lstat(rel)
	if err != nil {
		return nil, nil, cpJailError(err, cpRefuse("C8", "the name is not a regular file"))
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return nil, nil, cpRefuse("C6", "the name is a link")
	}
	if !lfi.Mode().IsRegular() {
		return nil, nil, cpRefuse("C8", "the name is not a regular file")
	}
	j.env.hook("lstat")
	f, err := j.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, cpJailError(err, cpRefuse("C6", "the file changed after it was checked"))
	}
	ofi, err := f.Stat()
	switch {
	case err != nil:
		_ = f.Close()
		return nil, nil, cpRefuse("C8", "the open file cannot be read")
	case !os.SameFile(lfi, ofi):
		_ = f.Close()
		return nil, nil, cpRefuse("C6", "the file changed after it was checked")
	case !ofi.Mode().IsRegular():
		_ = f.Close()
		return nil, nil, cpRefuse("C8", "the name is not a regular file")
	case cpLinkCount(ofi) > 1:
		_ = f.Close()
		return nil, nil, cpRefuse("C10", "the file has more than one name")
	}
	return f, ofi, nil
}

// StatTarget reports whether a placement target exists (C9, C10). An absent
// name returns exists false; one that exists must be a regular file with one
// name.
func (j *cpJail) StatTarget(rel string) (os.FileInfo, bool, error) {
	if err := j.CheckParents(rel); err != nil {
		return nil, false, err
	}
	fi, err := j.root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, cpJailError(err, nil)
	}
	if !fi.Mode().IsRegular() {
		return nil, false, cpRefuse("C9", "the target exists and is not a regular file")
	}
	if cpLinkCount(fi) > 1 {
		return nil, false, cpRefuse("C10", "the target has more than one name")
	}
	return fi, true, nil
}

// Reserved opens the reserved directory for a use (C13), creating it with mode
// 0700 when it is absent. It must be a directory owned by the daemon's user
// with mode 0700, and the open descriptor must be the file the lstat saw,
// because os.Root follows a link in a parent component when the target stays
// inside the jail.
func (j *cpJail) Reserved() (*os.File, error) {
	fi, err := j.root.Lstat(cpReservedDir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := j.root.Mkdir(cpReservedDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, cpRefuse("C13", "the reserved directory cannot be created")
		}
		fi, err = j.root.Lstat(cpReservedDir)
	}
	if err != nil {
		return nil, cpRefuse("C13", "the reserved directory cannot be read")
	}
	if !fi.IsDir() {
		return nil, cpRefuse("C13", "the reserved name is not a directory")
	}
	j.env.hook("reserved-lstat")
	d, err := j.root.Open(cpReservedDir)
	if err != nil {
		return nil, cpRefuse("C13", "the reserved directory cannot be opened")
	}
	// Kind, mode and owner are read from the open descriptor, so the directory
	// the caller gets is the one that was checked: a chmod or chown after the
	// lstat keeps the inode, and only the descriptor shows it.
	dfi, err := d.Stat()
	switch {
	case err != nil || !os.SameFile(fi, dfi):
		_ = d.Close()
		return nil, cpRefuse("C13", "the reserved directory changed after it was checked")
	case !dfi.IsDir():
		_ = d.Close()
		return nil, cpRefuse("C13", "the reserved name is not a directory")
	case dfi.Mode().Perm() != 0o700:
		_ = d.Close()
		return nil, cpRefuse("C13", "the reserved directory does not have mode 0700")
	case j.env.OwnerOf == nil || j.env.UID == nil:
		_ = d.Close()
		return nil, cpRefuse("C13", "the reserved directory's owner cannot be checked")
	case j.env.OwnerOf(dfi) != j.env.UID():
		_ = d.Close()
		return nil, cpRefuse("C13", "the reserved directory is not owned by the daemon's user")
	}
	return d, nil
}
