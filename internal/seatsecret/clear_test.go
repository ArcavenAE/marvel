package seatsecret

import (
	"bytes"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Deliver's own copy of the value is cleared once the value is handed over.
// The capacity is checked too: a buffer built by appending can leave a first
// array holding the value, which is never given to write and so cannot be
// seen. One array of exactly the line's length leaves no such copy. 16 and 32
// fill a size class, where an appended newline needs a second array.
// Not parallel: it replaces the write call.
func TestDeliverClearsItsCopyOfTheValue(t *testing.T) {
	for _, n := range []int{11, 16, 32} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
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
			value := []byte(strings.Repeat("x", n))
			out := filepath.Join(t.TempDir(), "out")
			runPane(t, h, 10*time.Second, out)

			if err := h.Deliver(value, 10*time.Second); err != nil {
				t.Fatalf("Deliver: %v", err)
			}

			if got := readOut(t, out); got != sum(string(value)) {
				t.Fatalf("the pane received the wrong value (hash %s)", got)
			}
			if len(buf) != n+1 {
				t.Fatalf("first write was given %d bytes, want %d", len(buf), n+1)
			}
			if cap(buf) != n+1 {
				t.Errorf("the buffer's capacity is %d, want %d, one allocation", cap(buf), n+1)
			}
			if !bytes.Equal(buf, make([]byte, len(buf))) {
				t.Errorf("the buffer still holds %d non-zero bytes after Deliver", len(buf)-bytes.Count(buf, []byte{0}))
			}
		})
	}
}

// A write that fails half way leaves nothing of the value behind either.
func TestDeliverClearsItsCopyWhenAWriteFailsHalfWay(t *testing.T) {
	h, err := Prepare(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var buf []byte
	old := write
	t.Cleanup(func() { write = old })
	write = func(_ int, p []byte) (int, error) {
		if buf == nil {
			buf = p
			return 5, nil
		}
		return 0, unix.EPIPE
	}
	value := []byte("mxfake-0042")
	runPane(t, h, 10*time.Second, filepath.Join(t.TempDir(), "out"))

	if err := h.Deliver(value, 10*time.Second); !errors.Is(err, unix.EPIPE) {
		t.Fatalf("Deliver = %v, want the failed write", err)
	}

	if len(buf) != len(value)+1 {
		t.Fatalf("first write was given %d bytes, want %d", len(buf), len(value)+1)
	}
	if !bytes.Equal(buf, make([]byte, len(buf))) {
		t.Errorf("the buffer still holds %d non-zero bytes after a failed write", len(buf)-bytes.Count(buf, []byte{0}))
	}
}
