package session

import (
	"fmt"
	"testing"
	"time"
)

// onStep replaces the step hook for one test.
func onStep(t *testing.T, then func(step string)) {
	t.Helper()
	was := preflightStep
	t.Cleanup(func() { preflightStep = was })
	preflightStep = then
}

// When StopChecks returns no file written for a check is left, whether the stop
// came between the write and the start or as the check passed.
func TestPreflightStopReturnsWithNoPasswordFileLeft(t *testing.T) {
	for name, at := range map[string]string{
		"between the write and the start": "written",
		"as the check passes":             "ran",
	} {
		t.Run(name, func(t *testing.T) {
			f := passFixture(t, "exit 0", "5s")
			left := make(chan []string, 1)
			returned := make(chan struct{})
			onStep(t, func(step string) {
				if step != at {
					return
				}
				go func() {
					f.mgr.StopChecks()
					left <- f.passwordFiles(t)
					close(returned)
				}()
				// A stop that waits for this check cannot return yet.
				select {
				case <-returned:
				case <-time.After(500 * time.Millisecond):
				}
			})
			_ = f.mgr.Create(builderSession())
			select {
			case got := <-left:
				if len(got) != 0 {
					t.Errorf("files holding the password when the stop returned: %v", got)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the stop did not return")
			}
		})
	}
}

// A stop while the command runs returns only after the file is removed.
func TestPreflightStopWhileTheCommandRunsLeavesNoPasswordFile(t *testing.T) {
	f := passFixture(t, "exit 0", "1m")
	writeStub(t, f.stub, f.out, fmt.Sprintf("/bin/sleep 30 &\necho $! > '%s/child'\nwait", f.out))
	// Widens the moment between the command's end and what follows it.
	onStep(t, func(step string) {
		if step == "ran" {
			time.Sleep(300 * time.Millisecond)
		}
	})
	t.Cleanup(f.mgr.StopChecks)
	_ = f.mgr.Create(builderSession())
	f.childPID(t)
	f.mgr.StopChecks()
	if got := f.passwordFiles(t); len(got) != 0 {
		t.Errorf("files holding the password when the stop returned: %v", got)
	}
}

// Once a stop has begun no password file is written.
func TestPreflightWritesNoPasswordFileAfterAStop(t *testing.T) {
	f := passFixture(t, "exit 0", "5s")
	wrote := make(chan struct{}, 1)
	onStep(t, func(step string) {
		if step == "written" {
			wrote <- struct{}{}
		}
	})
	f.mgr.StopChecks()
	_ = f.mgr.Create(builderSession())
	checkEnded(t, f.mgr)
	select {
	case <-wrote:
		t.Error("a check wrote its password file after the stop")
	default:
	}
	f.notRun(t)
}
