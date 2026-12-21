//go:build !darwin && !linux

package main

import "golang.org/x/sys/unix"

// cpDirFlags opens a directory without following a link. Where the system has
// no search-only open, a directory with no read bit is refused.
const cpDirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW
