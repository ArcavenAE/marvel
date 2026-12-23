package bus

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// awaitServer polls cond, which a server the test started is to satisfy, until
// it holds or bound passes. exited is closed when that server's process ends,
// and log returns what it wrote.
func awaitServer(exited <-chan struct{}, log func() string, cond func() bool, bound time.Duration) error {
	deadline := time.Now().Add(bound)
	for {
		select {
		case <-exited:
			return fmt.Errorf("the server exited; its log:\n%s", log())
		default:
		}
		if cond() {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("not within %s", bound)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAwaitServerFailsAtOnceWithTheLogWhenTheServerExited(t *testing.T) {
	exited := make(chan struct{})
	close(exited)
	log := func() string { return "Error listening on port: address already in use" }
	start := time.Now()
	err := awaitServer(exited, log, func() bool { return false }, 2*time.Second)
	took := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "exited") || !strings.Contains(err.Error(), log()) {
		t.Errorf("awaitServer = %v, want it to say the server exited and to carry its log", err)
	}
	if took >= time.Second {
		t.Errorf("awaitServer took %s for a server that had already exited, want it at once", took)
	}
}

// The failure this came from: the server is up when the wait starts and exits
// during it.
func TestAwaitServerSeesAServerExitDuringTheWait(t *testing.T) {
	exited := make(chan struct{})
	polls := 0
	cond := func() bool {
		if polls++; polls == 3 {
			close(exited)
		}
		return false
	}
	err := awaitServer(exited, func() string { return "boom" }, cond, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited") {
		t.Errorf("awaitServer = %v, want it to say the server exited", err)
	}
}
