package daemon

import (
	"net"
	"os"
)

// The peer uid of a local socket connection. A verb that may be called only by
// a process of the daemon's own user (aae-orc-s8wy1, the reading poster) asks
// sameUserLocal. The kernel's record of the peer is the only identity the
// daemon can trust on a unix socket; it says which user, not which seat, since
// every seat on a host runs as the same user.

// peerUID is the effective uid of the process on the other end of a unix
// socket connection, and false where it cannot be read: a connection that is
// not a unix socket, a platform with no peer credential here, or a failed read.
func peerUID(conn net.Conn) (uint32, bool) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, false
	}
	var uid uint32
	var read bool
	if err := raw.Control(func(fd uintptr) { uid, read = socketPeerUID(int(fd)) }); err != nil {
		return 0, false
	}
	return uid, read
}

// localCallerFor is the caller of a connection the daemon accepted on its own
// unix socket, carrying the peer uid where it can be read.
func localCallerFor(conn net.Conn) caller {
	c := localCaller()
	if uid, ok := peerUID(conn); ok {
		c.peerUID, c.peerKnown = uid, true
	}
	c.peer = tracePeer(conn)
	return c
}

// sameUserLocal reports whether the caller came in on the daemon's own unix
// socket from a process with the daemon's own uid. An unknown peer is refused,
// never read as uid zero.
func (c caller) sameUserLocal() bool {
	return c.local && c.peerKnown && c.peerUID == uint32(os.Geteuid())
}
