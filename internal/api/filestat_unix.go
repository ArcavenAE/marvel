//go:build darwin || linux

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
		Dev:     uint64(st.Dev), //nolint:unconvert // Dev is int32 on darwin and uint64 on linux
		Ino:     uint64(st.Ino), //nolint:unconvert // Ino is uint64 on darwin and linux, but other unix targets differ
		Size:    st.Size,
		Mode:    uint32(st.Mode), //nolint:unconvert // Mode is uint16 on darwin and uint32 on linux
		UID:     st.Uid,
		MtimeNs: fi.ModTime().UnixNano(),
		CtimeNs: ctimeNs(st),
	}, true
}
