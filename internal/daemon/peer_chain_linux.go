package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/childproof"
)

// socketPeerPID reads the peer's pid with SO_PEERCRED, fixed when the
// connection was made.
func socketPeerPID(fd int) (int, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, err
	}
	return int(cred.Pid), nil
}

// clockTicks is USER_HZ, the unit of the start time in /proc/<pid>/stat.
const clockTicks = 100

// startClockNow is now on the clock stat start times count on, time since boot.
// A failed read gives zero, which leaves every caller unknown.
func startClockNow() time.Duration {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return 0
	}
	return time.Duration(ts.Nano())
}

// ptsMajor is the first of the eight device majors of /dev/pts.
const ptsMajor, ptsMajors = 136, 8

// readProc reads one process from /proc/<pid>/stat.
func readProc(pid int) (procInfo, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procInfo{}, err
	}
	// The command name is in parentheses and may hold spaces and parentheses,
	// so the fields are counted from the last one.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return procInfo{}, errors.New("stat has no command name")
	}
	f := strings.Fields(string(stat[end+1:]))
	if len(f) < 20 {
		return procInfo{}, errors.New("stat is short")
	}
	ppid, err := strconv.Atoi(f[1])
	if err != nil {
		return procInfo{}, err
	}
	dev, err := strconv.Atoi(f[4])
	if err != nil {
		return procInfo{}, err
	}
	ticks, err := strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return procInfo{}, err
	}
	const tick = time.Second / clockTicks
	if ticks < 0 || ticks > math.MaxInt64/int64(tick) {
		return procInfo{}, errors.New("stat start time is out of range")
	}
	booted, err := boot.time()
	if err != nil {
		return procInfo{}, err
	}
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return procInfo{}, err
	}
	since := time.Duration(ticks) * tick
	p := procInfo{
		pid: pid, ppid: ppid, start: booted.Add(since),
		started: childproof.LinuxStart(string(bootID), uint64(ticks)),
		mark:    since,
	}
	if dev != 0 {
		major, minor := unix.Major(uint64(dev)), unix.Minor(uint64(dev))
		if major >= ptsMajor && major < ptsMajor+ptsMajors {
			p.tty = fmt.Sprintf("pts/%d", (major-ptsMajor)*256+minor)
		} else {
			p.tty = fmt.Sprintf("%d:%d", major, minor)
		}
	}
	return p, nil
}

// bootClock holds one reading of the boot time for one run of the daemon. The kernel derives btime from
// the realtime clock, so it moves when that clock is stepped. Two readings
// would give a parent and child started close together different bases, and
// could put the parent after the child. A failed read is not kept.
type bootClock struct {
	mu   sync.Mutex
	at   time.Time
	read func() (time.Time, error)
}

var boot = bootClock{read: procStatBootTime}

func (b *bootClock) time() (time.Time, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.at.IsZero() {
		return b.at, nil
	}
	at, err := b.read()
	if err != nil {
		return time.Time{}, err
	}
	b.at = at
	return at, nil
}

// procStatBootTime is the btime line of /proc/stat.
func procStatBootTime() (time.Time, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			sec, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, err
			}
			return time.Unix(sec, 0).UTC(), nil
		}
	}
	return time.Time{}, errors.New("/proc/stat has no btime")
}
