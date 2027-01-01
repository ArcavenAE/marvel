package session

import (
	"errors"

	"golang.org/x/sys/unix"
)

// waitExited returns once pid has exited, leaving it unreaped, so its process
// group number cannot be given to another group.
func waitExited(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
