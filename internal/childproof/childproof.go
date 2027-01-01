// Package childproof holds the one way to signal a managed child: through a
// Child whose identity was read from the kernel and matched. A pid on its own
// names whichever process holds it now, so a recorded pid is never signalled;
// a Child is (pid, start time, executable, arguments) read and compared, and
// Signal reads it again before every signal (docs/design/bus-pidfile-identity.md
// section 4.5, requirement MS-9).
//
// The types keep their fields unexported so that code outside this package can
// build a Child only through Prove and Spawned, and a Prober only through
// New and NewForTest. The platform readers sit in build-tagged files beside
// this one.
package childproof

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// identifyWindow bounds how long Identify retries a failed read. A variable so
// a test can shorten it.
var identifyWindow = time.Second

// errNoSeams is what a Prober without both seams answers. A wiring mistake
// leaves the daemon up with the child unproven, never panicking.
var errNoSeams = errors.New("childproof: prober has no read or kill seam")

// ErrUnsignalable is returned by Signal for a Child it will not signal: the
// zero Child, a pid at or below 1, or one built by another Prober.
var ErrUnsignalable = errors.New("childproof: not a child this prober proved")

// MismatchError says why a pid is not the process that was recorded. Reason
// is one of dead, start, exe or argv.
type MismatchError struct {
	Pid    int
	Reason string
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("childproof: pid %d is not the recorded process (%s)", e.Pid, e.Reason)
}

// DarwinStart is Identity.Start for a darwin p_starttime.
func DarwinStart(sec int64, usec int32) string { return fmt.Sprintf("darwin:%d.%06d", sec, usec) }

// LinuxStart is Identity.Start for a boot id and a stat start time in ticks.
func LinuxStart(bootID string, ticks uint64) string {
	return fmt.Sprintf("linux:%s:%d", strings.TrimSpace(bootID), ticks)
}

// Identity is what the kernel says about a process now.
type Identity struct {
	// Start is platform-tagged and compared as a string: darwin:<sec>.<usec>
	// from p_starttime, linux:<boot_id>:<ticks> from stat field 22. A state
	// directory copied between systems never matches.
	Start string
	// Exe is the executable the kernel reports for the running process.
	Exe  string
	Argv []string
	// Pgid is the process group, read live and never recorded.
	Pgid int
	// Ppid is the parent, read live and never recorded.
	Ppid int
}

// Child is a process whose identity was read and matched. Its fields are
// unexported, so only Prove and Spawned build one. It records the Prober
// that built it. The zero value has pid 0 and no Prober, and Signal refuses it.
type Child struct {
	pid int
	id  Identity
	by  *Prober
}

// Identity returns what the proof read, so the caller can write the sidecar.
func (c Child) Identity() Identity { return c.id }

// Pid returns the proven pid, for logs and status.
func (c Child) Pid() int { return c.pid }

// Prober holds the two seams. Both are unexported, so code outside this
// package cannot build a Prober whose read lies or whose kill is real by
// accident; it gets one from New or NewForTest.
type Prober struct {
	read func(pid int) (Identity, error)
	kill func(pid int, sig syscall.Signal) error
}

// New returns the production Prober: the platform reader and syscall.Kill.
func New() *Prober { return &Prober{read: readIdentity, kill: syscall.Kill} }

// NewForTest returns a Prober with the given seams. It refuses unless the
// binary is a test binary, and refuses a nil seam, so a test cannot get the
// real kill by leaving one unset. testing.Testing() is also true for non-test
// code linked into a test binary, so a source test fails on any reference to
// NewForTest outside a _test.go file.
func NewForTest(read func(int) (Identity, error), kill func(int, syscall.Signal) error) (*Prober, error) {
	if !testing.Testing() {
		return nil, errors.New("childproof: NewForTest outside a test binary")
	}
	if read == nil || kill == nil {
		return nil, errNoSeams
	}
	return &Prober{read: read, kill: kill}, nil
}

func (p *Prober) wired() bool { return p != nil && p.read != nil && p.kill != nil }

// CheckPid refuses a pid that names no single recorded process: 1 or below
// (kill(0) is the caller's group and kill(-1) is everything), or past 32 bits,
// which darwin's kill and sysctl take as a 32-bit pid and so act on the process
// whose low 32 bits match.
func CheckPid(pid int) error {
	if pid <= 1 || pid > math.MaxInt32 {
		return fmt.Errorf("childproof: pid %d names no single process", pid)
	}
	return nil
}

// Spawned returns the Child for a process this caller just started through
// cmd. Its identity is read for up to identifyWindow while the process settles:
// on linux /proc/<pid>/cmdline is empty for a moment after exec. It is the one
// constructor without a record, and it takes the *exec.Cmd, not a pid, so a pid
// read from a file cannot reach it; cmd must have been started and not yet
// waited for, and the kernel must name this process as its parent: the handle
// alone cannot be trusted, since a caller can build one for any pid.
func (p *Prober) Spawned(cmd *exec.Cmd) (Child, error) {
	if !p.wired() {
		return Child{}, errNoSeams
	}
	if cmd == nil || cmd.Process == nil || cmd.ProcessState != nil {
		return Child{}, errors.New("childproof: Spawned needs a command that is started and not yet waited for")
	}
	pid := cmd.Process.Pid
	if err := CheckPid(pid); err != nil {
		return Child{}, err
	}
	self := os.Getpid()
	deadline := time.Now().Add(identifyWindow)
	for {
		id, err := p.read(pid)
		if err == nil {
			// exec.Cmd.Process and os.Process.Pid are exported, so a handle
			// proves nothing about the pid in it; the kernel's parent does.
			if id.Ppid != self {
				return Child{}, fmt.Errorf("childproof: pid %d is not a child of this process (its parent is %d)", pid, id.Ppid)
			}
			return Child{pid: pid, id: id, by: p}, nil
		}
		if !time.Now().Before(deadline) {
			return Child{}, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ReadIdentityForTest is the production reader for a test that wraps it and
// fakes only the pids it plants. It refuses outside a test binary, and a
// source test fails on any reference to it outside a _test.go file.
func ReadIdentityForTest(pid int) (Identity, error) {
	if !testing.Testing() {
		return Identity{}, errors.New("childproof: ReadIdentityForTest outside a test binary")
	}
	return readIdentity(pid)
}

// Identify reads pid's live identity, for a caller that records a process
// before it signals it. It refuses a pid CheckPid refuses and a Prober without
// seams.
func (p *Prober) Identify(pid int) (Identity, error) {
	if !p.wired() {
		return Identity{}, errNoSeams
	}
	if err := CheckPid(pid); err != nil {
		return Identity{}, err
	}
	return p.read(pid)
}

// Prove reads pid's live identity and returns a Child when it equals want:
// the same start time, executable and arguments (design section 4.1, rules 2
// to 5). A pid of 1 or below, an empty want and a Prober without seams are
// refused.
func (p *Prober) Prove(pid int, want Identity) (Child, error) {
	if !p.wired() {
		return Child{}, errNoSeams
	}
	if err := CheckPid(pid); err != nil {
		return Child{}, err
	}
	if want.Start == "" {
		return Child{}, errors.New("childproof: no recorded start time to prove against")
	}
	live, err := p.read(pid)
	if err != nil {
		// A process of another user shows no executable or arguments (EPERM)
		// but still shows its start time. A start that differs proves it is
		// not the one recorded, whatever else cannot be read.
		if live.Start != "" && live.Start != want.Start {
			return Child{}, &MismatchError{Pid: pid, Reason: "start"}
		}
		return Child{}, &MismatchError{Pid: pid, Reason: "dead"}
	}
	switch {
	case live.Start != want.Start:
		return Child{}, &MismatchError{Pid: pid, Reason: "start"}
	case live.Exe != want.Exe:
		return Child{}, &MismatchError{Pid: pid, Reason: "exe"}
	case !slices.Equal(live.Argv, want.Argv):
		return Child{}, &MismatchError{Pid: pid, Reason: "argv"}
	}
	return Child{pid: pid, id: live, by: p}, nil
}

// ProveStart is Prove for a pid that another program recorded: the record
// holds the pid and its start time, with no executable or arguments to match.
// It reads pid's live identity and returns a Child when the start time equals
// wantStart and one whole argument equals arg, so a reused pid, or a live
// process that is not that program's, is refused. Signal then holds the child
// to the identity this proof read. The same refusals as Prove apply.
func (p *Prober) ProveStart(pid int, wantStart, arg string) (Child, error) {
	if !p.wired() {
		return Child{}, errNoSeams
	}
	if err := CheckPid(pid); err != nil {
		return Child{}, err
	}
	if wantStart == "" || arg == "" {
		return Child{}, errors.New("childproof: no recorded start time or argument to prove against")
	}
	live, err := p.read(pid)
	if err != nil {
		if live.Start != "" && live.Start != wantStart {
			return Child{}, &MismatchError{Pid: pid, Reason: "start"}
		}
		return Child{}, &MismatchError{Pid: pid, Reason: "dead"}
	}
	switch {
	case live.Start != wantStart:
		return Child{}, &MismatchError{Pid: pid, Reason: "start"}
	case !slices.Contains(live.Argv, arg):
		return Child{}, &MismatchError{Pid: pid, Reason: "argv"}
	}
	return Child{pid: pid, id: live, by: p}, nil
}

// Same reports whether c's process is still the one that was proven: the same
// start time, executable and arguments. It is the "is it still alive" check
// that cannot be fooled by a reused pid.
func (p *Prober) Same(c Child) bool {
	if !p.wired() || c.by != p || CheckPid(c.pid) != nil {
		return false
	}
	live, err := p.read(c.pid)
	return err == nil && sameIdentity(live, c.id)
}

func sameIdentity(a, b Identity) bool {
	return a.Start == b.Start && a.Exe == b.Exe && slices.Equal(a.Argv, b.Argv)
}

// Signal sends sig to c after reading its identity again, so a pid reused since
// the proof is never signalled. It refuses a nil Prober, a nil seam, a Child
// built by another Prober, the zero Child, and pid 1 or below, for every
// signal: kill(0, sig) signals the caller's own group and kill(-1, sig) every
// process. With group set it signals -pid, but only when the live process
// leads its own group (pgid == pid); a proven process that does not is signalled
// alone.
func (p *Prober) Signal(c Child, sig syscall.Signal, group bool) error {
	if !p.wired() {
		return errNoSeams
	}
	if c.by != p || CheckPid(c.pid) != nil {
		return ErrUnsignalable
	}
	live, err := p.read(c.pid)
	if err != nil {
		return &MismatchError{Pid: c.pid, Reason: "dead"}
	}
	if !sameIdentity(live, c.id) {
		return &MismatchError{Pid: c.pid, Reason: reasonOf(live, c.id)}
	}
	target := c.pid
	if group && live.Pgid == c.pid {
		target = -c.pid
	}
	if err := p.kill(target, sig); err != nil {
		return fmt.Errorf("childproof: signal %d to %d: %w", sig, target, err)
	}
	return nil
}

// Exists reports whether a process with this pid exists, by kill(pid, 0): only
// ESRCH means it does not, and EPERM means it does but is not ours to signal.
// Any other failure is returned and says nothing about the process. It reads
// no identity, so a true answer is not a proof of which process it is. It
// refuses pid 1 or below and a pid past 32 bits, as Signal does.
func (p *Prober) Exists(pid int) (bool, error) {
	if !p.wired() {
		return false, errNoSeams
	}
	if err := CheckPid(pid); err != nil {
		return false, err
	}
	switch err := p.kill(pid, 0); {
	case err == nil, errors.Is(err, syscall.EPERM):
		return true, nil
	case errors.Is(err, syscall.ESRCH):
		return false, nil
	default:
		return false, fmt.Errorf("childproof: probe pid %d: %w", pid, err)
	}
}

func reasonOf(live, want Identity) string {
	switch {
	case live.Start != want.Start:
		return "start"
	case live.Exe != want.Exe:
		return "exe"
	default:
		return "argv"
	}
}

// parseStat reads /proc/<pid>/stat: field 4 (the parent), field 5 (the process group) and field 22
// (the start time in clock ticks since boot). The command name is field 2 and
// may hold spaces and parentheses, so fields are counted from the last ')'.
func parseStat(b []byte) (ppid, pgrp int, startTicks uint64, err error) {
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, 0, 0, errors.New("childproof: stat has no command field")
	}
	f := strings.Fields(s[i+1:])
	// f[0] is field 3 (state); field n is f[n-3].
	if len(f) < 20 {
		return 0, 0, 0, fmt.Errorf("childproof: stat has %d fields after the command, want 20 or more", len(f))
	}
	if _, err := fmt.Sscanf(f[1], "%d", &ppid); err != nil {
		return 0, 0, 0, fmt.Errorf("childproof: stat parent %q: %w", f[1], err)
	}
	if _, err := fmt.Sscanf(f[2], "%d", &pgrp); err != nil {
		return 0, 0, 0, fmt.Errorf("childproof: stat process group %q: %w", f[2], err)
	}
	if _, err := fmt.Sscanf(f[19], "%d", &startTicks); err != nil {
		return 0, 0, 0, fmt.Errorf("childproof: stat start time %q: %w", f[19], err)
	}
	return ppid, pgrp, startTicks, nil
}
