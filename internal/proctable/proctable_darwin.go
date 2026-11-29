//go:build darwin

package proctable

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/procargs"
)

// sSTOP and sZOMB are the kernel's process states for a process stopped by a
// signal and for an exited process not yet reaped.
const (
	sSTOP = 4
	sZOMB = 5
)

func list() ([]Proc, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("proctable: kern.proc.all: %w", err)
	}
	procs := make([]Proc, 0, len(kps))
	for _, k := range kps {
		p := Proc{
			Pid:     int(k.Proc.P_pid),
			Ppid:    int(k.Eproc.Ppid),
			Pgid:    int(k.Eproc.Pgid),
			Tpgid:   int(k.Eproc.Tpgid),
			Comm:    commName(k.Proc.P_comm[:]),
			UID:     k.Eproc.Ucred.Uid,
			Stopped: k.Proc.P_stat == sSTOP,
		}
		// No controlling terminal reads as NODEV (-1).
		if k.Eproc.Tdev != -1 {
			p.Tty = uint64(uint32(k.Eproc.Tdev))
		}
		procs = append(procs, p)
	}
	return procs, nil
}

// commName is the NUL-terminated executable name in a kinfo_proc.
func commName(c []byte) string {
	if i := bytes.IndexByte(c, 0); i >= 0 {
		c = c[:i]
	}
	return string(c)
}

func argsLines(ctx context.Context, match func(comm string) bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	procs, err := list()
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Geteuid())
	var b bytes.Buffer
	for _, p := range procs {
		// Another account's process has an argument list the kernel refuses.
		if p.UID != uid || !match(p.Comm) {
			continue
		}
		args, err := readArgsSettled(ctx, p.Pid)
		if err != nil {
			if processGone(p.Pid) {
				continue
			}
			// Still in the table, so a live process that cannot be read is
			// unknown, not gone.
			return nil, fmt.Errorf("proctable: arguments of pid %d: %w", p.Pid, err)
		}
		if len(args) == 0 {
			continue
		}
		b.WriteString(strconv.Itoa(p.Pid))
		for _, a := range args {
			b.WriteByte(' ')
			b.WriteString(a)
		}
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}

// readArgsSettled reads a process's arguments, trying a few times while the
// process is still coming or going: one that has just forked, or has exited and
// not yet been reaped, has no readable argument list for a few milliseconds.
func readArgsSettled(ctx context.Context, pid int) ([]string, error) {
	var (
		args []string
		err  error
	)
	for i := 0; i < 5; i++ {
		if args, err = procargs.Read(pid); err == nil {
			return args, nil
		}
		if processGone(pid) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return nil, err
}

// processGone says the kernel no longer has pid, or holds it only as an exited
// process waiting to be reaped. Any other answer, a refusal included, counts as
// still there, so an unreadable process is never taken for a gone one.
func processGone(pid int) bool {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return errors.Is(err, unix.ESRCH) || errors.Is(err, unix.EIO)
	}
	return k.Proc.P_stat == sZOMB
}

func ttyOf(path string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFCHR {
		return 0, fmt.Errorf("proctable: %s is not a terminal device", path)
	}
	return uint64(uint32(st.Rdev)), nil
}
