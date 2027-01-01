package daemon

import (
	"errors"
	"net"
	"syscall"
	"time"

	"github.com/arcavenae/marvel/internal/procargs"
)

// procInfo is one process of a local caller's chain: the caller itself, then
// each parent up to pid 1.
type procInfo struct {
	pid, ppid int
	start     time.Time
	tty       string // empty when the process has no terminal
	// started is start in the form a session records it, and mark is the same
	// moment on the clock probe.now reads.
	started string
	mark    time.Duration
}

// peerTrace is what was read about a local caller when its connection was
// accepted. chain is nearest first and holds only links that were checked. why
// says why the chain stops short of pid 1, and is empty when it does not.
type peerTrace struct {
	chain       []procInfo
	claim       string // the caller's MARVEL_SESSION: what it says, never trusted
	claimUnread bool   // the environment could not be read, so claim says nothing
	claimEmpty  bool   // it was unread because it held nothing
	why         string
}

// maxChain bounds the walk to pid 1. Real chains are a handful of processes.
const maxChain = 64

// peerProbe is how the daemon reads a local caller, and where the line goes.
// Tests replace it, so they must not run in parallel with one another.
type peerProbe struct {
	pid    func(net.Conn) (int, error)
	proc   func(pid int) (procInfo, error)
	marker func(pid int) (procargs.Marker, error)
	line   func(string)
	now    func() time.Duration // the start-time clock, read at accept
}

var probe = peerProbe{
	pid:    peerPID,
	proc:   readProc,
	marker: procargs.ReadMarkerStrict,
	line:   writeRecordLine,
	now:    startClockNow,
}

// peerPID is the pid the kernel holds for the other end of a unix socket.
func peerPID(conn net.Conn) (int, error) {
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return 0, errors.New("not a unix socket")
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var readErr error
	if err := raw.Control(func(fd uintptr) { pid, readErr = socketPeerPID(int(fd)) }); err != nil {
		return 0, err
	}
	if readErr == nil && pid <= 0 {
		readErr = errors.New("the kernel gave no pid")
	}
	return pid, readErr
}

// tracePeer reads the caller's chain once, at accept. It runs before the
// request is read, outside the request's recovery, so it holds its own: a
// fault here leaves the caller unknown and the request served. Its reads have
// no time limit: they are kernel reads of one process each.
func tracePeer(conn net.Conn) (t peerTrace) {
	defer func() {
		if r := recover(); r != nil {
			t = peerTrace{why: "reader panicked"}
		}
	}()
	// Read before any process: one that started after this is not the caller.
	accepted := probe.now()
	pid, err := probe.pid(conn)
	if err != nil {
		return peerTrace{why: "peer pid unreadable"}
	}
	seen := map[int]bool{}
	for next := pid; ; {
		p, err := probe.proc(next)
		if err != nil {
			t.why = "process unreadable"
			break
		}
		if len(t.chain) == 0 && p.mark > accepted {
			t.why = "caller started after the connection"
			break
		}
		// A parent that started after its child is a pid used again.
		if n := len(t.chain); n > 0 && p.start.After(t.chain[n-1].start) {
			t.why = "parent younger than its child"
			break
		}
		t.chain = append(t.chain, p)
		seen[next] = true
		if p.pid == 1 {
			break
		}
		if p.ppid <= 0 {
			t.why = "chain ends before pid 1"
			break
		}
		if seen[p.ppid] || len(t.chain) >= maxChain {
			t.why = "parents do not reach pid 1"
			break
		}
		next = p.ppid
	}
	if len(t.chain) > 0 {
		m, err := probe.marker(pid)
		if err != nil {
			t.claimUnread = true
			t.claimEmpty = errors.Is(err, procargs.ErrEnvEmpty)
		}
		t.claim = m.Session
	}
	return t
}
