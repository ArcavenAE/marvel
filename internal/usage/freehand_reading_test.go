//go:build unix

package usage

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A second reading replaces the first, and the same count of model calls is
// read once.
func TestFreehandSecondReading(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		calls, in, requests int
	}{
		"a new count of calls": {calls: 9, in: 4000, requests: 2},
		"the same count":       {calls: 2, in: 3400, requests: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, _, _ := newTestAccountant(t, Table{})
			freehandSteps(t, a, func(dir string) []streamStep {
				freehandMeta(t, dir, map[string]any{"model_calls": 2})
				return []streamStep{{line: `{"type": "model_call", "turn": 2}` + "\n", before: func() {
					freehandMeta(t, dir, map[string]any{"model_calls": tt.calls, "input_tokens": 4000})
				}}}
			})
			if sp, _ := a.SessionSpend(testCoords.AgentID); sp.In != tt.in || sp.Requests != tt.requests {
				t.Errorf("in %d over %d readings, want %d over %d", sp.In, sp.Requests, tt.in, tt.requests)
			}
		})
	}
}

// A meta.json that is too large, is not a plain file or holds a negative total
// records nothing.
func TestFreehandRefusedMeta(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, dir string){
		"over 1 MiB": func(t *testing.T, dir string) {
			freehandMeta(t, dir, map[string]any{"pad": strings.Repeat("x", 1<<20)})
		},
		"a negative total": func(t *testing.T, dir string) {
			freehandMeta(t, dir, map[string]any{"input_tokens": -1})
		},
		"a fifo with no writer": func(t *testing.T, dir string) {
			state := filepath.Join(dir, ".state")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(state, "meta.json"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := privateDir(t)
			dir := filepath.Join(home, "sessions", "s1")
			spoil(t, dir)
			done := make(chan *recordSink, 1)
			go func() {
				_, sink := freehandRun(t, home, dir, "")
				done <- sink
			}()
			select {
			case sink := <-done:
				if _, ok := sink.get(testCoords.AgentID); ok {
					t.Error("a reading was recorded")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("reading meta.json held the stream")
			}
		})
	}
}
