//go:build darwin

package procstat

import (
	"errors"
	"fmt"
	"os/exec"
)

// runPS runs ps and returns its output. ps is the only darwin source for CPU
// and RSS (kinfo_proc carries neither, and proc_pidinfo needs cgo). Where ps
// cannot start, because it is not on PATH or a sandbox profile refuses it, the
// error wraps ErrUnsupported, so callers report CPU and RSS as unavailable and
// never as zero. A ps that starts and fails is a real error and does not.
func runPS(columns string) ([]byte, error) {
	out, err := exec.Command("ps", "-A", "-o", columns).Output()
	if err == nil {
		return out, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, fmt.Errorf("procstat: ps: %w", err)
	}
	return nil, fmt.Errorf("procstat: ps cannot start (%v): %w", err, ErrUnsupported)
}

// readProcesses shells out to ps once per pass. One exec for the whole
// table beats proc_pidinfo per pid: the syscall route needs cgo, and
// marvel samples every managed session on the same tick anyway.
//
// pcpu here is the kernel's own decaying-average utilization estimate,
// not a delta the sampler computes, so darwin readings are usable on
// the first pass.
func readProcesses() ([]entry, error) {
	out, err := runPS("pid=,ppid=,pcpu=,rss=")
	if err != nil {
		return nil, err
	}
	return parsePS(string(out)), nil
}

// readProcessesWide is readProcesses with three more columns: elapsed time,
// CPU time and the command name, in the same single ps. The name is ucomm, the
// executable's own name, and not comm: on macOS comm is argv[0], which any
// process can rewrite to carry arguments. ucomm is last because a name can hold
// spaces and the parser takes the rest of the line.
func readProcessesWide() ([]entry, []Proc, error) {
	out, err := runPS("pid=,ppid=,pcpu=,rss=,etime=,time=,ucomm=")
	if err != nil {
		return nil, nil, err
	}
	entries, procs := parsePSWide(string(out))
	return entries, procs, nil
}
