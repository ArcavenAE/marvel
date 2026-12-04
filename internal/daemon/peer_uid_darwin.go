package daemon

import "golang.org/x/sys/unix"

// socketPeerUID reads the peer's uid with LOCAL_PEERCRED.
func socketPeerUID(fd int) (uint32, bool) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, false
	}
	return cred.Uid, true
}
