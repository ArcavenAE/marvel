package daemon

import "golang.org/x/sys/unix"

// socketPeerUID reads the peer's uid with SO_PEERCRED.
func socketPeerUID(fd int) (uint32, bool) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, false
	}
	return cred.Uid, true
}
