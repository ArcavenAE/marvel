package daemon

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// socketPeerPID reads the peer's pid with LOCAL_PEERPID. darwin names the
// process that last used the socket, and gives nothing once it has gone, so
// the daemon asks at accept, before the caller has passed the socket on.
func socketPeerPID(fd int) (int, error) {
	return unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
}

// ptyMajor is the device major of /dev/ttys*.
const ptyMajor = 16

// readProc reads one process from kern.proc.pid, which answers for another
// user's process too.
func readProc(pid int) (procInfo, error) {
	ki, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return procInfo{}, err
	}
	started := ki.Proc.P_starttime
	p := procInfo{
		pid:   pid,
		ppid:  int(ki.Eproc.Ppid),
		start: time.Unix(started.Sec, int64(started.Usec)*int64(time.Microsecond)).UTC(),
	}
	if dev := ki.Eproc.Tdev; dev != -1 {
		major, minor := unix.Major(uint64(uint32(dev))), unix.Minor(uint64(uint32(dev)))
		if major == ptyMajor {
			p.tty = fmt.Sprintf("ttys%03d", minor)
		} else {
			p.tty = fmt.Sprintf("%d:%d", major, minor)
		}
	}
	return p, nil
}
