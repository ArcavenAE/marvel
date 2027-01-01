package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// cpMaxLinks bounds the links one walk follows, as the kernel bounds a lookup.
const cpMaxLinks = 40

// cpDir is one directory the walk holds, with the name it was entered by.
type cpDir struct {
	fd   int
	name string
}

// walkSource opens the file local names by a walk from the root. A relative
// path is walked from the root too, behind the physical path of the working
// directory (the getcwd answer, which holds no link), so the names K1 judges are
// the whole path the file was reached by and a ".." above the working directory
// drops a name like any other. A working directory that getcwd cannot name
// refuses the push. Every component is opened relative to
// the descriptor of the one before it, with no link followed by the kernel, so
// a rename of any directory on the path cannot change which file is reached.
// A link is read and its target walked in turn. The returned name is the
// slash-separated path of the components walked. taken is every name the walk
// took to get there, in order: links, the parts of their targets, and folders a
// later ".." left. K1 judges taken.
func walkSource(local string) (file *os.File, name string, taken []string, err error) {
	var stack []cpDir
	defer func() {
		for _, d := range stack {
			_ = unix.Close(d.fd)
		}
	}()
	fail := func(err error) (*os.File, string, []string, error) {
		return nil, "", nil, &fs.PathError{Op: "open", Path: local, Err: err}
	}
	start := func(path string) error {
		for _, d := range stack {
			_ = unix.Close(d.fd)
		}
		stack = stack[:0]
		fd, err := unix.Openat(unix.AT_FDCWD, path, cpDirFlags|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		stack = append(stack, cpDir{fd: fd})
		return nil
	}
	path := local
	if !strings.HasPrefix(path, "/") {
		cwd, err := unix.Getwd()
		if err != nil {
			return fail(err)
		}
		path = cwd + "/" + path
	}
	rest := strings.Split(path, "/")
	if err := start("/"); err != nil {
		return fail(err)
	}
	links := 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		last := !slicesHasName(rest)
		switch name {
		case "", ".":
			continue
		case "..":
			if len(stack) > 1 {
				_ = unix.Close(stack[len(stack)-1].fd)
				stack = stack[:len(stack)-1]
				continue
			}
			// Above the root, which is its own parent.
			fd, err := unix.Openat(stack[0].fd, "..", cpDirFlags|unix.O_CLOEXEC, 0)
			if err != nil {
				return fail(err)
			}
			_ = unix.Close(stack[0].fd)
			stack[0].fd = fd
			continue
		}
		taken = append(taken, name)
		parent := stack[len(stack)-1].fd
		var st unix.Stat_t
		if err := unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fail(err)
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFLNK:
			links++
			if links > cpMaxLinks {
				return fail(syscall.ELOOP)
			}
			buf := make([]byte, 4096)
			n, err := unix.Readlinkat(parent, name, buf)
			if err != nil {
				return fail(err)
			}
			target := string(buf[:n])
			if strings.HasPrefix(target, "/") {
				if err := start("/"); err != nil {
					return fail(err)
				}
			}
			rest = append(strings.Split(target, "/"), rest...)
		case unix.S_IFDIR:
			fd, err := unix.Openat(parent, name, cpDirFlags|unix.O_CLOEXEC, 0)
			if err != nil {
				return fail(err)
			}
			if last {
				_ = unix.Close(fd)
				return fail(errors.New("is not a regular file"))
			}
			stack = append(stack, cpDir{fd: fd, name: name})
		default:
			if !last {
				return fail(syscall.ENOTDIR)
			}
			// A pipe put here would hold the open, so it is not waited for.
			fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				return fail(err)
			}
			names := make([]string, 0, len(stack))
			for _, d := range stack[1:] {
				names = append(names, d.name)
			}
			names = append(names, name)
			return os.NewFile(uintptr(fd), local), "/" + strings.Join(names, "/"), taken, nil
		}
	}
	return fail(errors.New("is not a regular file"))
}

// slicesHasName reports whether a component that names something is left.
func slicesHasName(rest []string) bool {
	for _, c := range rest {
		if c != "" && c != "." {
			return true
		}
	}
	return false
}

// readWalked reads the file local names through walkSource and returns, with the
// bytes, the names the walk took as one slash-separated path for K1 to judge. The file is read from the one descriptor the
// walk returned, and its size and modification time are the same before and
// after the read, so the bytes are those of one file at one moment.
func readWalked(local string) (string, []byte, error) {
	f, _, taken, err := walkSource(local)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !before.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s is not a regular file", local)
	}
	cpPushStep("resolved")
	content, err := io.ReadAll(f)
	if err != nil {
		return "", nil, err
	}
	cpPushStep("read")
	after, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || int64(len(content)) != after.Size() {
		return "", nil, fmt.Errorf("%s changed while it was read; nothing was sent", local)
	}
	return strings.Join(taken, "/"), content, nil
}
