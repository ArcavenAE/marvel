package session

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/config"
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
			f := passFixture(t, "exit 0", loadedStartLimit)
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
			case <-time.After(45 * time.Second):
				t.Fatal("the stop did not return")
			}
			// The hook is put back only once nothing reads it.
			checkEnded(t, f.mgr)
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

// stuckReadHost holds a library read until it is released.
type stuckReadHost struct {
	*checkHost
	reading, release chan struct{}
	once             sync.Once
}

func (h *stuckReadHost) Accepted() ([]config.AcceptedLibrary, error) {
	h.once.Do(func() { close(h.reading); <-h.release })
	return h.checkHost.Accepted()
}

// A stop does not wait for a slow library read, and the check it leaves behind
// writes no password file.
func TestPreflightStopDoesNotWaitForALibraryRead(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
	host := &stuckReadHost{checkHost: f.host, reading: make(chan struct{}), release: make(chan struct{})}
	f.mgr.Libraries = host
	var wrote atomic.Bool
	onStep(t, func(step string) {
		if step == "written" {
			wrote.Store(true)
		}
	})
	release := sync.OnceFunc(func() { close(host.release) })
	t.Cleanup(release)
	_ = f.mgr.Create(builderSession())
	select {
	case <-host.reading:
	case <-time.After(5 * time.Second):
		t.Fatal("the check never read the accepted list")
	}
	returned := make(chan struct{})
	go func() { f.mgr.StopChecks(); close(returned) }()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop waited for the library read")
	}
	release()
	checkEnded(t, f.mgr)
	if wrote.Load() {
		t.Error("the check wrote its password file after the stop")
	}
	f.notRun(t)
}

// Once a stop has begun no password file is written.
func TestPreflightWritesNoPasswordFileAfterAStop(t *testing.T) {
	f := passFixture(t, "exit 0", loadedStartLimit)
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

// A shift asks for a verdict without starting anything. A check that a stop
// ended has none to give, while a start is still refused.
func TestPreflightStopLeavesAShiftsCheckUnanswered(t *testing.T) {
	f := passFixture(t, "exit 0", "1m")
	writeStub(t, f.stub, f.out, fmt.Sprintf("/bin/sleep 30 &\necho $! > '%s/child'\nwait", f.out))
	t.Cleanup(f.mgr.StopChecks)
	if _, pending := f.mgr.CheckStart(builderSession()); !pending {
		t.Fatal("control: the first ask was not left to a running check")
	}
	f.childPID(t)
	f.mgr.StopChecks()
	checkEnded(t, f.mgr)
	if refused, pending := f.mgr.CheckStart(builderSession()); refused || !pending {
		t.Errorf("after the stop, refused = %v, pending = %v, want still checking", refused, pending)
	}
	if err := f.mgr.Create(builderSession()); !errors.Is(err, ErrPlacementRefused) {
		t.Errorf("a start after the stop = %v, want refused", err)
	}
}
