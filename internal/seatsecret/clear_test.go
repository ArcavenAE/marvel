package seatsecret

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"
)

// Deliver's own copy of the value is cleared once the value is handed over.
// Not parallel: it replaces the write call.
func TestDeliverClearsItsCopyOfTheValue(t *testing.T) {
	h, err := Prepare(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var buf []byte
	old := write
	t.Cleanup(func() { write = old })
	write = func(fd int, p []byte) (int, error) {
		if buf == nil {
			buf = p
		}
		return old(fd, p)
	}
	value := []byte("mxfake-0042")
	out := filepath.Join(t.TempDir(), "out")
	runPane(t, h, 10*time.Second, out)

	if err := h.Deliver(value, 10*time.Second); err != nil {
		t.Fatalf("Deliver: %v", err)
	}

	if got := readOut(t, out); got != sum(string(value)) {
		t.Fatalf("the pane received the wrong value (hash %s)", got)
	}
	if len(buf) != len(value)+1 {
		t.Fatalf("first write was given %d bytes, want %d", len(buf), len(value)+1)
	}
	if !bytes.Equal(buf, make([]byte, len(buf))) {
		t.Errorf("the buffer still holds %d non-zero bytes after Deliver", len(buf)-bytes.Count(buf, []byte{0}))
	}
}
