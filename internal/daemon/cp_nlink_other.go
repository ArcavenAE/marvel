//go:build !(linux && amd64)

package daemon

import "syscall"

// cpNlink returns the link count of a stat result. Nlink is a uint32 on
// linux/arm64 and a uint16 on darwin, so the conversion is needed on every
// target this file builds for. linux/amd64 has its own file, where it is not.
func cpNlink(st *syscall.Stat_t) uint64 { return uint64(st.Nlink) }
