//go:build linux

package proctable

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/procargs"
)

// procRoot is a variable so a test can point the walk at a fixture tree.
var procRoot = "/proc"

func list() ([]Proc, error) {
	dir, err := os.Open(procRoot)
	if err != nil {
		return nil, fmt.Errorf("proctable: open %s: %w", procRoot, err)
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("proctable: read %s: %w", procRoot, err)
	}
	procs := make([]Proc, 0, len(names))
	for _, name := range names {
		pid, cerr := strconv.Atoi(name)
		if cerr != nil {
			continue
		}
		// A process that exits mid-walk is skipped, as in any scan of a live table.
		raw, rerr := os.ReadFile(procRoot + "/" + name + "/stat")
		if rerr != nil {
			continue
		}
		p, perr := parseStat(string(raw))
		if perr != nil {
			continue
		}
		p.Pid = pid
		if fi, serr := os.Stat(procRoot + "/" + name); serr == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				p.UID = st.Uid
			}
		}
		procs = append(procs, p)
	}
	return procs, nil
}

// parseStat reads the fields of one /proc/<pid>/stat that Proc holds: comm
// (between the first "(" and the last ")", since a name can hold both), state
// (field 3), ppid, pgrp, tty_nr and tpgid (fields 4, 5, 7 and 8).
func parseStat(data string) (Proc, error) {
	open, end := strings.Index(data, "("), strings.LastIndex(data, ")")
	if open < 0 || end < open {
		return Proc{}, fmt.Errorf("proctable: no comm field")
	}
	f := strings.Fields(data[end+1:])
	// Index 0 is state (field 3), so tpgid (field 8) is index 5.
	if len(f) < 6 {
		return Proc{}, fmt.Errorf("proctable: short stat line (%d fields after comm)", len(f))
	}
	ints := make([]int, 6)
	for i := 1; i < 6; i++ {
		if i == 4 {
			continue
		}
		n, err := strconv.Atoi(f[i])
		if err != nil {
			return Proc{}, fmt.Errorf("proctable: stat field %d: %w", i+3, err)
		}
		ints[i] = n
	}
	// tty_nr is printed as a signed 32-bit int; parse it at that width and
	// reinterpret the bits, so the conversion below cannot truncate.
	tty, err := strconv.ParseInt(f[4], 10, 32)
	if err != nil {
		return Proc{}, fmt.Errorf("proctable: stat field 7: %w", err)
	}
	return Proc{
		Ppid:    ints[1],
		Pgid:    ints[2],
		Tpgid:   ints[5],
		Tty:     decodeTTYNr(uint64(uint32(tty))),
		Comm:    data[open+1 : end],
		Stopped: f[0] == "T",
	}, nil
}

// decodeTTYNr turns the kernel's tty_nr, which packs the major in bits 8 to 19
// and the minor in the low byte and bits 20 and up, into the device number
// stat reports, so it compares with TTYOf. 0 means no terminal.
func decodeTTYNr(n uint64) uint64 {
	if n == 0 {
		return 0
	}
	major := uint32((n >> 8) & 0xfff)
	minor := uint32(n&0xff | (n>>12)&0xfff00)
	return unix.Mkdev(major, minor)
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
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if p.UID != uid || !match(p.Comm) {
			continue
		}
		args, err := readArgsSettled(ctx, p.Pid, procargs.Read, processGone, settleGap)
		if err != nil {
			// A process that exits between the table read and this read is
			// skipped. One still in the table that cannot be read is unknown,
			// not gone, so the caller must not read it as absent.
			if processGone(p.Pid) {
				continue
			}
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

// processGone says the kernel no longer has pid, or holds it only as an exited
// process not yet reaped.
func processGone(pid int) bool {
	raw, err := os.ReadFile(procRoot + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
	}
	data := string(raw)
	end := strings.LastIndex(data, ")")
	if end < 0 {
		return false
	}
	f := strings.Fields(data[end+1:])
	return len(f) > 0 && (f[0] == "Z" || f[0] == "X")
}

func ttyOf(path string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFCHR {
		return 0, fmt.Errorf("proctable: %s is not a terminal device", path)
	}
	return st.Rdev, nil
}
