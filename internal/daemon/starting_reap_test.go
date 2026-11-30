package daemon

import (
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The transcript scripts wait for the daemon with `marvel reap`, because the
// daemon holds it while it adopts tmux state and answers `get` during adoption.
// This pins the two facts that choice rests on.
func TestReapIsHeldWhileAdoptingAndGetIsNot(t *testing.T) {
	if methodTable[daemonrpc.MethodReap].Starting {
		t.Error("reap answers while the daemon is adopting, so a wait on it ends too early")
	}
	if !methodTable[daemonrpc.MethodGet].Starting {
		t.Error("get is held while the daemon is adopting, so the scripts could wait on get sessions")
	}
}
