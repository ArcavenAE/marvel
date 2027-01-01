//go:build darwin || linux

package api

import (
	"time"

	"golang.org/x/sys/unix"
)

// ArrivalUnreadable marks a beat that came while Uptime could not be read, so
// its age cannot be told.
const ArrivalUnreadable time.Duration = -1

func readUptime(clock int32) time.Duration {
	var ts unix.Timespec
	if err := unix.ClockGettime(clock, &ts); err != nil {
		return 0
	}
	return time.Duration(ts.Nano())
}

// arrivalNow is the mark a beat that arrives now is given.
func arrivalNow() time.Duration {
	if up := Uptime(); up > 0 {
		return up
	}
	return ArrivalUnreadable
}
