package daemon

import "syscall"

// cpNlink returns the link count of a stat result. Nlink is a uint64 on linux.
func cpNlink(st *syscall.Stat_t) uint64 { return st.Nlink }
