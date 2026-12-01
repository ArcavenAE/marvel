// Package proctable reads the process table from the kernel, with no ps. ps is
// setuid, and a sandbox profile can refuse to run it (sandbox-exec cannot run it
// even under a profile that allows everything), so every reader that needs only
// pids, parents, terminals, names, arguments or run state goes through here.
// CPU and RSS are not here: the darwin kernel table carries neither (see
// internal/procstat).
package proctable

import (
	"context"
	"errors"
)

// ErrUnsupported is returned where no kernel reader is built.
var ErrUnsupported = errors.New("proctable: unsupported platform")

// Proc is one process from the kernel table.
type Proc struct {
	Pid  int
	Ppid int
	Pgid int
	// Tpgid is the foreground process group of the controlling terminal, or 0
	// or -1 when there is none.
	Tpgid int
	// Tty is the controlling terminal's device in the encoding TTYOf uses, or 0
	// when the process has none.
	Tty uint64
	// Comm is the executable's own name, cut by the kernel (16 bytes on darwin).
	Comm string
	UID  uint32
	// Stopped is true while the process is stopped by a signal (SIGSTOP).
	Stopped bool
}

// List reads every process in the table.
func List() ([]Proc, error) {
	return list()
}

// ArgsLines lists, one per line as "<pid> <arg0> <arg1> ...", the processes of
// this user whose Comm match accepts, as `ps -axo pid,args` printed them. A
// process that exits between the table read and its argument read is skipped.
func ArgsLines(ctx context.Context, match func(comm string) bool) ([]byte, error) {
	return argsLines(ctx, match)
}

// TTYOf returns the device of a terminal path, in the encoding Proc.Tty uses.
func TTYOf(path string) (uint64, error) {
	return ttyOf(path)
}
