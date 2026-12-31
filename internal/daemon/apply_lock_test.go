package daemon

import (
	"testing"
	"time"
)

// An apply waits for a launch that is past its last library check.
func TestTheDaemonsApplyWaitsForTheLaunchLock(t *testing.T) {
	d := newHandlerDaemon(t)
	in, release, held := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		_ = d.sessMgr.WithApplyLock(func() error { close(in); <-release; return nil })
		close(held)
	}()
	<-in
	done := make(chan string, 1)
	go func() { done <- applyManifest(t, d, heldManifest).Error }()
	select {
	case <-done:
		t.Error("the apply did not wait for the lock")
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	<-held
	select {
	case e := <-done:
		if e != "" {
			t.Errorf("apply: %s", e)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the apply never finished")
	}
}
