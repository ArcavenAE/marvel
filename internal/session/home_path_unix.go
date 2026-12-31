//go:build unix

package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// homePathLinkLimit bounds the links followed on one path, so a loop ends.
const homePathLinkLimit = 40

// homePathRefusal says why the absolute path to a private home could be led
// somewhere else by an account other than euid or root, or "" when it cannot.
// Every directory a name is looked up in, links followed one at a time, must be
// owned by euid or root and not be writable by its group or by others unless it
// is sticky. Every name passed through must be owned by euid or root too, which
// is what makes a sticky directory safe to pass. It reads modes and owners, not
// access control lists.
func homePathRefusal(path string, euid int) string {
	trusted := func(fi os.FileInfo) (uid int, ok bool) {
		st, isStat := fi.Sys().(*syscall.Stat_t)
		if !isStat {
			return -1, false
		}
		uid = int(st.Uid)
		return uid, uid == 0 || uid == euid
	}
	sep := string(filepath.Separator)
	dir, names, links := sep, strings.Split(path, sep), 0
	for len(names) > 0 {
		name := names[0]
		names = names[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		fi, err := os.Stat(dir)
		if err != nil {
			return fmt.Sprintf("cannot stat %s: %v", dir, err)
		}
		if uid, ok := trusted(fi); !ok {
			return fmt.Sprintf("directory %s is owned by uid %d, not by this user or root", dir, uid)
		}
		if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0 {
			return fmt.Sprintf("directory %s (mode %v) is writable by its group or by others and is not sticky", dir, fi.Mode())
		}
		next := filepath.Join(dir, name)
		entry, err := os.Lstat(next)
		if err != nil {
			return fmt.Sprintf("cannot stat %s: %v", next, err)
		}
		if uid, ok := trusted(entry); !ok {
			return fmt.Sprintf("%s is owned by uid %d, not by this user or root", next, uid)
		}
		if entry.Mode()&os.ModeSymlink == 0 {
			dir = next
			continue
		}
		if links++; links > homePathLinkLimit {
			return fmt.Sprintf("more than %d links on the way to %s", homePathLinkLimit, path)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return fmt.Sprintf("cannot read the link %s: %v", next, err)
		}
		if filepath.IsAbs(target) {
			dir = sep
		}
		names = append(strings.Split(target, sep), names...)
	}
	return ""
}
