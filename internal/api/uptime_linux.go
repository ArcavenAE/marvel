package api

import (
	"time"

	"golang.org/x/sys/unix"
)

// Uptime is the time since the host booted, sleep included, which no setting
// of the wall clock moves. On Linux it is CLOCK_BOOTTIME; CLOCK_MONOTONIC
// there stops while the host is suspended. Zero means the clock could not be
// read.
func Uptime() time.Duration { return readUptime(unix.CLOCK_BOOTTIME) }
