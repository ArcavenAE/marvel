package session

import (
	"testing"
	"time"
)

// An ad-hoc run launches without the controller's lock, so a launch check can
// run beside an apply that clears a role's refusals.
func TestClearingARefusalBesideACheckDoesNotLockUp(t *testing.T) {
	host, _ := newHost(t, "ratified")
	mgr := libManager(t, host, libName)
	wantRefused(t, settled(t, mgr), notYet)
	done := make(chan struct{}, 2)
	go func() {
		for i := 0; i < 20000; i++ {
			_ = start(mgr, "builder")
		}
		done <- struct{}{}
	}()
	go func() {
		for i := 0; i < 20000; i++ {
			mgr.ClearPlacementRefusal("acme", "squad", "other")
		}
		done <- struct{}{}
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("a check and a clear hold each other's lock")
		}
	}
}
