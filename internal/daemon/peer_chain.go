package daemon

import (
	"errors"
	"net"
	"time"

	"github.com/arcavenae/marvel/internal/procargs"
)

// procInfo is one process of a local caller's chain: the caller itself, then
// each parent up to pid 1.
type procInfo struct {
	pid, ppid int
	start     time.Time
	tty       string // empty when the process has no terminal
}

// peerTrace is what was read about a local caller when its connection was
// accepted. chain is nearest first. why says why the chain is not whole.
type peerTrace struct {
	chain []procInfo
	claim string // the caller's MARVEL_SESSION: what it says, never trusted
	why   string
}

var errPeerUnread = errors.New("not read on this build")

// peerProbe is how the daemon reads a local caller, and where the line goes.
// Tests replace it, so they must not run in parallel with one another.
type peerProbe struct {
	pid    func(net.Conn) (int, error)
	proc   func(pid int) (procInfo, error)
	marker func(pid int) (procargs.Marker, error)
	line   func(string)
}

var probe = peerProbe{
	pid:    func(net.Conn) (int, error) { return 0, errPeerUnread },
	proc:   func(int) (procInfo, error) { return procInfo{}, errPeerUnread },
	marker: procargs.ReadMarker,
	line:   func(string) {},
}

// tracePeer reads the caller's chain once, at accept.
func tracePeer(net.Conn) peerTrace { return peerTrace{} }
