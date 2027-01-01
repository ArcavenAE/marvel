//go:build !darwin && !linux

package daemon

import "errors"

// This platform has no reader, so every local caller is recorded as unknown.
var errNoPeerReader = errors.New("no process reader on this platform")

func socketPeerPID(int) (int, error) { return 0, errNoPeerReader }

func readProc(int) (procInfo, error) { return procInfo{}, errNoPeerReader }
