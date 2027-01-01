package api

import (
	"time"

	"golang.org/x/sys/unix"
)

// Uptime is the time since the host booted, sleep included, which no setting
// of the wall clock moves. On macOS it is CLOCK_MONOTONIC, which keeps
// counting while the host sleeps (CLOCK_UPTIME_RAW does not). Zero means the
// clock could not be read.
func Uptime() time.Duration { return readUptime(unix.CLOCK_MONOTONIC) }
