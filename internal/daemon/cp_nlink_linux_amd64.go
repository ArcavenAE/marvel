package daemon

import "syscall"

// cpNlink returns the link count of a stat result. Nlink is a uint64 on
// linux/amd64, so no conversion is needed (and unconvert flags one). The other
// targets are in cp_nlink_other.go.
func cpNlink(st *syscall.Stat_t) uint64 { return st.Nlink }
