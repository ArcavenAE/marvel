//go:build !linux

package daemon

import "syscall"

// cpNlink returns the link count of a stat result. Nlink is a uint16 on darwin
// and a different width elsewhere, so the conversion is needed off linux.
func cpNlink(st *syscall.Stat_t) uint64 { return uint64(st.Nlink) }
