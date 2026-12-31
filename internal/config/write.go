package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// renameFile is os.Rename; a test makes it fail.
var renameFile = os.Rename

// writeWhole replaces the file at path with data, or leaves it as it was: the
// bytes go to a new file beside it, which is then renamed over it, so the
// folder must be writable. A config that is a symbolic link keeps its link,
// since the file the link names is the one replaced. A hard link is broken by
// the rename: the other name keeps the old bytes. An
// existing file keeps its mode, a read-only one is refused, and a new one is
// the user's alone.
func writeWhole(path string, data []byte) error {
	target, err := linkTarget(path)
	if err != nil {
		return err
	}
	if err := ownedByCaller(target); err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	switch fi, err := os.Stat(target); {
	case err == nil:
		mode = fi.Mode().Perm()
		// The rename asks only the folder, and a file made read-only is
		// meant to stay.
		if mode&0o200 == 0 {
			return fmt.Errorf("%s is read-only, so it is left as it was", target)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*")
	if err != nil {
		return err
	}
	// After the rename there is nothing under this name, so this only clears
	// a write that did not get that far.
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Chmod(mode), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return renameFile(tmp.Name(), target)
}

// linkTarget follows path while it is a symbolic link, also to a target that
// does not exist yet.
func linkTarget(path string) (string, error) {
	for range 40 {
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			return path, nil
		}
		next, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(next) {
			// A relative link is read from the folder the link is really in,
			// which is not the one in its path when that folder is a link.
			if next, err = inFolder(filepath.Dir(path), next); err != nil {
				return "", err
			}
		}
		path = next
	}
	return "", fmt.Errorf("%s: too many levels of symbolic links", path)
}

// inFolder is the path rel names from the folder dir, with the links of both
// folders resolved before any ".." is applied.
func inFolder(dir, rel string) (string, error) {
	folder, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	parent, base := filepath.Split(folder + string(filepath.Separator) + rel)
	switch resolved, err := filepath.EvalSymlinks(parent); {
	case err == nil:
		parent = resolved
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}
	return filepath.Join(parent, base), nil
}
