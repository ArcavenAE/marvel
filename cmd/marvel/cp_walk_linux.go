//go:build linux

package main

import "golang.org/x/sys/unix"

// cpDirFlags opens a directory only to search it, which a directory with no
// read bit allows, and without following a link.
const cpDirFlags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW
