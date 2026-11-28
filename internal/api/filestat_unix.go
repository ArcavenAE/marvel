//go:build unix

package api

import (
	"os"
	"syscall"
)

// FingerprintOf reads the fingerprint of a file from its lstat result. It
// reports false when the platform gave no stat record.
func FingerprintOf(fi os.FileInfo) (FileStat, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return FileStat{}, false
	}
	return FileStat{
		Dev:     uint64(st.Dev), //nolint:unconvert // the width differs by platform
		Ino:     uint64(st.Ino), //nolint:unconvert
		Size:    st.Size,
		Mode:    uint32(st.Mode), //nolint:unconvert
		UID:     st.Uid,
		MtimeNs: fi.ModTime().UnixNano(),
		CtimeNs: ctimeNs(st),
	}, true
}
