package usage

// How a freehand stream ends decides whether its total covers the run.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/runtime"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// failingReader serves its steps and then fails, as a broken pipe read does.
type failingReader struct {
	stepReader
	err error
}

func (r *failingReader) Read(p []byte) (int, error) {
	n, err := r.stepReader.Read(p)
	if errors.Is(err, io.EOF) {
		return n, r.err
	}
	return n, err
}

// parseFailing runs a seat whose stream fails after one good reading. cancel
// cancels the parser's context as the read fails.
func parseFailing(t *testing.T, a *Accountant, cancel bool) error {
	t.Helper()
	home := privateDir(t)
	dir := filepath.Join(home, "sessions", "s1")
	freehandMeta(t, dir, nil)
	a.Bind(testCoords, Bind{Harness: "freehand", Window: 200000})
	p, err := runtime.NewStreamParser(runtime.StreamFormatFreehandJSON, runtime.StreamParserConfig{
		AgentID: testCoords.AgentID, Workspace: testCoords.Workspace, Home: home,
	})
	if err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(map[string]any{"type": "session", "id": "s1", "path": dir, "resumed": false})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	last := streamStep{line: freehandCall}
	if cancel {
		last.before = stop
	}
	r := &failingReader{stepReader{[]streamStep{{line: string(line) + "\n"}, last}}, errors.New("read failed")}
	return p.Parse(ctx, r, func(e rtevents.Event) { a.Observe(testCoords, e) })
}

func TestFreehandStaleWhenTheReadFails(t *testing.T) {
	t.Parallel()
	a, _, _ := newTestAccountant(t, Table{})
	if err := parseFailing(t, a, false); err == nil {
		t.Fatal("control: the read error was not returned")
	}
	if !teamPartial(a) {
		t.Error("not partial after the stream could no longer be read")
	}
}

// A cancelled context is marvel taking the seat down; forgetting it marks the
// total then.
func TestFreehandCancelledStreamSaysNothing(t *testing.T) {
	t.Parallel()
	a, _, _ := newTestAccountant(t, Table{})
	if err := parseFailing(t, a, true); err == nil {
		t.Fatal("control: the parser did not stop")
	}
	if teamPartial(a) {
		t.Error("partial on a live seat whose parser was cancelled")
	}
	a.Forget(testCoords.AgentID)
	if !teamPartial(a) {
		t.Error("not partial after the seat was forgotten without a result")
	}
}

// freehandEnd is a result line with the given totals.
func freehandEnd(in, out int) streamStep {
	b, _ := json.Marshal(map[string]any{"type": "result", "status": "done", "usage": map[string]any{"input_tokens": in, "output_tokens": out}})
	return streamStep{line: string(b) + "\n"}
}

// The session-end line clears the mark only when its total covers the total
// kept from the readings.
func TestFreehandResultMustCoverTheRun(t *testing.T) {
	t.Parallel()
	denial := []streamStep{
		{line: `{"type": "tool_start", "name": "bash", "args": {}}` + "\n"},
		{line: `{"type": "tool_end", "name": "bash", "result": "bash: blocked by hook: no"}` + "\n"},
		freehandEnd(0, 0),
	}
	for name, tt := range map[string]struct {
		stale         bool
		end           []streamStep
		live, forgets bool
	}{
		"a lower total on a stale run":        {true, []streamStep{freehandEnd(100, 5)}, true, true},
		"a lower output on a stale run":       {true, []streamStep{freehandEnd(3400, 5)}, true, true},
		"a zero total with a denial":          {true, denial, true, true},
		"a higher input with a lower output":  {true, []streamStep{freehandEnd(5000, 5)}, true, true},
		"an equal total on a stale run":       {true, []streamStep{freehandEnd(3400, 60)}, false, false},
		"a lower total on a run that kept up": {false, []streamStep{freehandEnd(100, 5)}, false, true},
		"a zero total with a denial, kept up": {false, denial, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, _, _ := newTestAccountant(t, Table{})
			freehandSteps(t, a, func(string) []streamStep {
				var rest []streamStep
				if tt.stale {
					// The second call starts with nothing new saved.
					rest = append(rest, streamStep{line: freehandCall})
				}
				return append(rest, tt.end...)
			})
			if got := teamPartial(a); got != tt.live {
				t.Errorf("live seat: partial = %v, want %v", got, tt.live)
			}
			a.Forget(testCoords.AgentID)
			if got := teamPartial(a); got != tt.forgets {
				t.Errorf("after the seat is forgotten: partial = %v, want %v", got, tt.forgets)
			}
		})
	}
}

// A reading below the kept total is not a good reading.
func TestFreehandLowerReadingLeavesTheMark(t *testing.T) {
	t.Parallel()
	a, _, _ := newTestAccountant(t, Table{})
	var stale, after bool
	freehandSteps(t, a, func(dir string) []streamStep {
		return []streamStep{
			{line: freehandCall},
			{line: freehandCall, before: func() {
				stale = teamPartial(a)
				freehandMeta(t, dir, map[string]any{"model_calls": 9, "input_tokens": 1000, "output_tokens": 10})
			}},
			{line: "\n", before: func() { after = teamPartial(a) }},
		}
	})
	if !stale {
		t.Error("control: not partial before the lower reading")
	}
	if !after {
		t.Error("a lower reading cleared the mark")
	}
}
