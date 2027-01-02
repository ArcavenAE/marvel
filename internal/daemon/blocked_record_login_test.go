package daemon

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestTheLoginReaderDoesNotWaitOnAPipe(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "record.jsonl")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readTranscriptTail(pipe, 0); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pipe was read as a record")
		}
	case <-time.After(5 * time.Second):
		if f, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
		t.Log(<-done)
		t.Fatal("the read waited on a pipe")
	}
}
