package session

import (
	"errors"
	"os"
	"testing"
	"time"
)

// A stop that lands once the pane is up, and before the seat is recorded, waits:
// returning there would leave a teardown with no pane to end and files to remove
// under a running one. It returns once the record write has been tried, whether
// or not the write took.
func TestPreflightStopWaitsUntilTheSeatCanBeFound(t *testing.T) {
	full := func() error { return errors.New("the disk is full") }
	for _, tc := range []struct {
		name     string
		fault    func(*preFixture)
		recorded bool // the row in memory names the pane
	}{
		{"the record is written", func(*preFixture) {}, true},
		{"the update is refused", func(f *preFixture) { f.mgr.store.SessionUpdateFault = full }, false},
		{"the write fails", func(f *preFixture) { f.mgr.store.SessionPersistFault = full }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := passFixture(t, "exit 0", loadedStartLimit)
			_ = f.mgr.Create(builderSession())
			checkEnded(t, f.mgr)
			path := f.passPath(t)
			key := builderSession().Key()

			type seen struct{ attached, recorded bool }
			stopped := make(chan seen, 1)
			early := false
			f.mgr.PreflightHook = func(call string) {
				if call != "attach" {
					return
				}
				// Set once the pane is up: a write that fails before it makes no pane.
				tc.fault(f)
				go func() {
					f.mgr.StopChecks()
					var s seen
					f.mgr.imu.Lock()
					s.attached = f.mgr.instances[key] != nil
					f.mgr.imu.Unlock()
					row, err := f.mgr.store.GetSession(key)
					s.recorded = err == nil && row.PaneID != ""
					stopped <- s
				}()
				select {
				case s := <-stopped:
					early = true
					stopped <- s
				case <-time.After(300 * time.Millisecond):
				}
			}
			err := f.mgr.Create(builderSession())
			if failed := tc.name != "the record is written"; failed != (err != nil) {
				t.Fatalf("the start returned %v", err)
			}
			if early {
				t.Error("the stop returned before the pane was attached")
			}
			select {
			case s := <-stopped:
				if !s.attached || s.recorded != tc.recorded {
					t.Errorf("when the stop returned, attached %v and recorded %v; want true and %v",
						s.attached, s.recorded, tc.recorded)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the stop did not return once the launch was over")
			}
			if _, err := os.Stat(path); err != nil {
				t.Errorf("the running seat's password file is gone: %v", err)
			}
			if _, err := os.Stat(f.mgr.launchDir(key)); err != nil {
				t.Errorf("the running seat's launch files are gone: %v", err)
			}
			// What a teardown does next: it finds the pane, and only then do
			// the files go.
			f.mgr.store.SessionUpdateFault, f.mgr.store.SessionPersistFault = nil, nil
			if err := f.mgr.Delete(key); err != nil {
				t.Fatalf("the teardown failed: %v", err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("the password file outlived its pane: %v", err)
			}
		})
	}
}
