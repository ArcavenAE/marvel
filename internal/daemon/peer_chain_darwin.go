package daemon

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/childproof"
)

// socketPeerPID reads the peer's pid with LOCAL_PEERPID. darwin names the
// process that last used the socket, and gives nothing once it has gone, so
// the daemon asks at accept.
func socketPeerPID(fd int) (int, error) {
	return unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
}

// startClockNow is now on the clock p_starttime is read on, the wall clock.
func startClockNow() time.Duration { return time.Duration(time.Now().UnixNano()) }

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
	at := time.Unix(started.Sec, int64(started.Usec)*int64(time.Microsecond)).UTC()
	p := procInfo{
		pid:     pid,
		ppid:    int(ki.Eproc.Ppid),
		start:   at,
		started: childproof.DarwinStart(started.Sec, started.Usec),
		mark:    time.Duration(at.UnixNano()),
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
