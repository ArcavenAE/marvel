//go:build !linux

package session

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// waitExited returns once pid has exited, leaving it unreaped, so its process
// group number cannot be given to another group.
func waitExited(pid int) error {
	kq, err := unix.Kqueue()
	if err != nil {
		return fmt.Errorf("watch the check: %w", err)
	}
	defer func() { _ = unix.Close(kq) }()
	var watch unix.Kevent_t
	unix.SetKevent(&watch, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	watch.Fflags = unix.NOTE_EXIT
	changes, out := []unix.Kevent_t{watch}, make([]unix.Kevent_t, 1)
	for {
		n, err := unix.Kevent(kq, changes, out, nil)
		switch {
		case errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.ESRCH):
			// It had exited before the watch was set.
			return nil
		case err != nil:
			return fmt.Errorf("watch the check: %w", err)
		case n > 0:
			if out[0].Flags&unix.EV_ERROR != 0 && unix.Errno(out[0].Data) != unix.ESRCH {
				return fmt.Errorf("watch the check: %w", unix.Errno(out[0].Data))
			}
			return nil
		}
	}
}
