//go:build darwin || linux

package proctable

import (
	"context"
	"time"
)

const (
	settleTries = 5
	settleGap   = 10 * time.Millisecond
)

// readArgsSettled reads a process's arguments through read, trying a few times
// while the process is still coming or going: one that has just forked, or is
// exiting and not yet reaped, has no readable argument list for a few
// milliseconds, and a retry keeps that from reading as an outage. It stops at
// once when gone says the process is gone, and when ctx ends. gap is the pause
// between tries.
func readArgsSettled(ctx context.Context, pid int, read func(int) ([]string, error), gone func(int) bool, gap time.Duration) ([]string, error) {
	var (
		args []string
		err  error
	)
	for i := 0; i < settleTries; i++ {
		// Check first: with a gap of 0 both select cases below can be ready,
		// and the choice between them is random.
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		if args, err = read(pid); err == nil {
			return args, nil
		}
		if gone(pid) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(gap):
		}
	}
	return nil, err
}
