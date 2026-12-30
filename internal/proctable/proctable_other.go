//go:build !darwin && !linux

package proctable

import "context"

func list() ([]Proc, error) { return nil, ErrUnsupported }

func argsLines(ctx context.Context, match func(comm string) bool) ([]byte, error) {
	return nil, ErrUnsupported
}

func ttyOf(path string) (uint64, error) { return 0, ErrUnsupported }
