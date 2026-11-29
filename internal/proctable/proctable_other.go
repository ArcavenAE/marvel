//go:build !darwin && !linux

package proctable

import "context"

func list() ([]Proc, error) { return nil, nil }

func argsLines(ctx context.Context, match func(comm string) bool) ([]byte, error) {
	return nil, nil
}

func ttyOf(path string) (uint64, error) { return 0, nil }
