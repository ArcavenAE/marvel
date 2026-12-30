package session

import (
	"bytes"
	"log"
	"sync"
	"testing"
)

// lockedLog is a log capture a test can read while another goroutine is still
// writing to it. A secret hand-over started by an earlier test logs its timeout
// from its own goroutine, into whatever the standard logger points at by then.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (l *lockedLog) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Len()
}

// captureLog sends the standard logger to a buffer until the test ends.
func captureLog(t *testing.T) *lockedLog {
	t.Helper()
	l := &lockedLog{}
	prev := log.Writer()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(prev) })
	return l
}
