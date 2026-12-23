//go:build unix

package freehand

import (
	"os"
	"syscall"
)

// ownedByMe reports whether fi's owner is the current user.
func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
