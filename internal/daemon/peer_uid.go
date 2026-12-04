package daemon

import "net"

// The peer uid of a local socket connection. A verb that may be called only by
// a process of the daemon's own user (aae-orc-s8wy1, the reading poster) asks
// sameUserLocal. Declaration only: no behavior yet.

// peerUID is the effective uid of the process on the other end of a unix
// socket connection, and false where it cannot be read.
func peerUID(_ net.Conn) (uint32, bool) { return 0, false }

// localCallerFor is the caller of a connection the daemon accepted on its own
// unix socket, carrying the peer uid where it can be read.
func localCallerFor(_ net.Conn) caller { return localCaller() }

// sameUserLocal reports whether the caller came in on the daemon's own unix
// socket from a process with the daemon's own uid.
func (c caller) sameUserLocal() bool { return false }
