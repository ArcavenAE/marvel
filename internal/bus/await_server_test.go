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
	select {
	case <-exited:
		_ = log() // read and not yet acted on: the next commit does
	default:
	}
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		if cond() {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("not within %s", bound)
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
