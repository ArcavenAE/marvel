//go:build darwin || linux

package proctable

import (
	"context"
	"errors"
	"testing"
)

var errEmpty = errors.New("empty cmdline")

func TestReadArgsSettledRetriesAReaderThatFailsTwice(t *testing.T) {
	calls := 0
	read := func(int) ([]string, error) {
		calls++
		if calls <= 2 {
			return nil, errEmpty
		}
		return []string{"tmux", "-L", "x"}, nil
	}
	args, err := readArgsSettled(context.Background(), 7, read, func(int) bool { return false }, 0)
	if err != nil || len(args) != 3 || args[0] != "tmux" {
		t.Fatalf("readArgsSettled = %v, %v; want the arguments after two failed reads", args, err)
	}
	if calls != 3 {
		t.Errorf("the reader was called %d times, want 3", calls)
	}
}

func TestReadArgsSettledGivesUpAfterItsTries(t *testing.T) {
	calls := 0
	read := func(int) ([]string, error) { calls++; return nil, errEmpty }
	if _, err := readArgsSettled(context.Background(), 7, read, func(int) bool { return false }, 0); !errors.Is(err, errEmpty) {
		t.Fatalf("err = %v, want the reader's error for a process that stays unreadable", err)
	}
	if calls != settleTries {
		t.Errorf("the reader was called %d times, want %d", calls, settleTries)
	}
}

func TestReadArgsSettledStopsAtOnceForAProcessThatIsGone(t *testing.T) {
	calls := 0
	read := func(int) ([]string, error) { calls++; return nil, errEmpty }
	if _, err := readArgsSettled(context.Background(), 7, read, func(int) bool { return true }, 0); err == nil {
		t.Fatal("no error for a gone process")
	}
	if calls != 1 {
		t.Errorf("the reader was called %d times for a gone process, want 1", calls)
	}
}

func TestReadArgsSettledStopsForACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	read := func(int) ([]string, error) { return nil, errEmpty }
	if _, err := readArgsSettled(ctx, 7, read, func(int) bool { return false }, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
