package usage

// The totals of a freehand session are running totals, read from meta.json and
// said once more by the result line. A total already recorded never goes down,
// and the result line corrects one that fell behind.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/runtime"
	"github.com/arcavenae/marvel/internal/runtime/codex"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// freehandHigherResult is a result line above every meta.json reading here.
const freehandHigherResult = `{"type": "result", "status": "done", "usage": {"input_tokens": 5000, "output_tokens": 90, "cost_usd": 0.5}}` + "\n"

// streamStep is one stream line, with what happens on disk before it arrives.
type streamStep struct {
	before func()
	line   string
}

// stepReader serves one line a Read, so each step's disk change lands after the
// parser has handled the line before it.
type stepReader struct{ steps []streamStep }

func (r *stepReader) Read(p []byte) (int, error) {
	if len(r.steps) == 0 {
		return 0, io.EOF
	}
	s := r.steps[0]
	r.steps = r.steps[1:]
	if s.before != nil {
		s.before()
	}
	return copy(p, s.line), nil
}

// freehandSteps runs a seat whose first reading is the recorded one (level
// 1300, in 3400, out 60) with a priced model, then the given steps.
func freehandSteps(t *testing.T, a *Accountant, rest func(dir string) []streamStep) {
	t.Helper()
	home := privateDir(t)
	dir := filepath.Join(home, "sessions", "s1")
	freehandMeta(t, dir, map[string]any{"cost_known": true, "cost_usd": 0.25})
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
	const call = `{"type": "model_call", "turn": 1}` + "\n"
	steps := append([]streamStep{{line: string(line) + "\n"}, {line: call}}, rest(dir)...)
	if err := p.Parse(context.Background(), &stepReader{steps}, func(e rtevents.Event) { a.Observe(testCoords, e) }); err != nil {
		t.Fatal(err)
	}
}

func wantTotals(t *testing.T, a *Accountant, sink *recordSink, in, out int, cost float64) {
	t.Helper()
	sp, _ := a.SessionSpend(testCoords.AgentID)
	if sp.In != in || sp.Out != out || sp.PromptTokens != in || sp.CostUSD != cost {
		t.Errorf("recorded totals must not go down or miss a higher result: in %d, out %d, prompt %d, cost %v; want %d, %d, %d, %v",
			sp.In, sp.Out, sp.PromptTokens, sp.CostUSD, in, out, in, cost)
	}
	if got, _ := sink.getSpend(testCoords.AgentID); got.Out == nil || *got.Out != out {
		t.Errorf("the store was not given the output total %d", out)
	}
	// The cache counts are the last reading's, the only split there is.
	if sp.CacheReadIn != 2100 || sp.CacheCreationIn != 65 {
		t.Errorf("cache read %d, cache write %d; want the last reading's 2100 and 65", sp.CacheReadIn, sp.CacheCreationIn)
	}
}

func TestFreehandTotalsNeverGoDown(t *testing.T) {
	t.Parallel()

	t.Run("an unreadable meta.json, then a higher result", func(t *testing.T) {
		t.Parallel()
		a, sink, _ := newTestAccountant(t, Table{})
		freehandSteps(t, a, func(dir string) []streamStep {
			return []streamStep{{line: freehandHigherResult, before: func() {
				if err := os.WriteFile(filepath.Join(dir, ".state", "meta.json"), []byte("{"), 0o600); err != nil {
					t.Error(err)
				}
			}}}
		})
		wantTotals(t, a, sink, 5000, 90, 0.5)
	})

	t.Run("a reading with no level, then a higher result", func(t *testing.T) {
		t.Parallel()
		a, sink, _ := newTestAccountant(t, Table{})
		freehandSteps(t, a, func(dir string) []streamStep {
			return []streamStep{{line: freehandHigherResult, before: func() {
				freehandMeta(t, dir, map[string]any{"model_calls": 9, "last_context_tokens": 0})
			}}}
		})
		wantTotals(t, a, sink, 5000, 90, 0.5)
	})

	t.Run("a second, smaller reading", func(t *testing.T) {
		t.Parallel()
		a, sink, _ := newTestAccountant(t, Table{})
		freehandSteps(t, a, func(dir string) []streamStep {
			return []streamStep{{line: `{"type": "model_call", "turn": 2}` + "\n", before: func() {
				freehandMeta(t, dir, map[string]any{
					"model_calls": 9, "last_context_tokens": 900, "cost_known": true, "cost_usd": 0.1,
					"input_tokens": 1000, "output_tokens": 10, "cached_tokens": 100, "cache_write_tokens": 5,
				})
			}}}
		})
		wantTotals(t, a, sink, 3400, 60, 0.25)
		// The level is not a total, so it takes the new reading.
		if c, _ := sink.get(testCoords.AgentID); c.ContextTokens != 900 {
			t.Errorf("context = %d, want the newer level 900", c.ContextTokens)
		}
	})

	t.Run("a result below the reading", func(t *testing.T) {
		t.Parallel()
		a, sink, _ := newTestAccountant(t, Table{})
		freehandSteps(t, a, func(string) []streamStep {
			return []streamStep{{line: freehandResult}}
		})
		wantTotals(t, a, sink, 3400, 60, 0.25)
	})
}

// Not parallel: it reads the process log.
func TestFreehandTotalsCorrectionIsSaidOnce(t *testing.T) {
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })

	a, _, _ := newTestAccountant(t, Table{})
	a.Bind(testCoords, Bind{Harness: "freehand", Window: 200000})
	reading := func(in int) {
		a.Observe(testCoords, turnEvent("freehand", rtevents.RequestUsage{
			Layout: rtevents.LayoutSubsumptive, In: in, Out: 10, Level: 100,
		}))
	}
	want := "session " + testCoords.AgentID + ": "
	reading(3000)
	if strings.Contains(logged.String(), want) {
		t.Fatalf("control: logged before anything was refused: %s", logged.String())
	}
	reading(1000)
	reading(2000)
	if n := strings.Count(logged.String(), want); n != 1 {
		t.Errorf("a refused total was logged %d times, want once: %q", n, logged.String())
	}

	other := testCoords
	other.AgentID += "-other"
	a.Bind(other, Bind{Harness: "freehand", Window: 200000})
	for _, in := range []int{3000, 1000} {
		a.Observe(other, turnEvent("freehand", rtevents.RequestUsage{
			Layout: rtevents.LayoutSubsumptive, In: in, Out: 10, Level: 100,
		}))
	}
	if n := strings.Count(logged.String(), "session "+other.AgentID+": "); n != 1 {
		t.Errorf("a second session's refused total was logged %d times, want once", n)
	}
}

// Codex reports running totals and no level; its totals are replaced as before.
func TestCodexTotalsAreStillReplaced(t *testing.T) {
	t.Parallel()
	a, _, _ := newTestAccountant(t, Table{})
	a.Bind(testCoords, Bind{Harness: codex.Harness})
	for _, in := range []int{3000, 1000} {
		a.Observe(testCoords, turnEvent(codex.Harness, rtevents.RequestUsage{
			Layout: rtevents.LayoutSubsumptive, In: in, Out: in / 100,
		}))
	}
	if sp, _ := a.SessionSpend(testCoords.AgentID); sp.In != 1000 || sp.Out != 10 {
		t.Errorf("codex totals in %d, out %d; want the latest 1000 and 10", sp.In, sp.Out)
	}
}

// meta.json is read only under a private home directory.
func TestFreehandReadsOnlyUnderAPrivateHome(t *testing.T) {
	t.Parallel()
	// run reports whether a reading was taken for a seat whose home is home
	// and whose session folder is named under named.
	run := func(t *testing.T, home, named string) bool {
		t.Helper()
		_, sink := freehandRun(t, home, filepath.Join(named, "sessions", "s1"), "")
		_, ok := sink.get(testCoords.AgentID)
		return ok
	}
	seeded := func(t *testing.T) string {
		t.Helper()
		home := privateDir(t)
		freehandMeta(t, filepath.Join(home, "sessions", "s1"), nil)
		return home
	}

	t.Run("a home that is a link", func(t *testing.T) {
		t.Parallel()
		real := seeded(t)
		if !run(t, real, real) {
			t.Fatal("control: the meta.json under a private home was not read")
		}
		link := filepath.Join(t.TempDir(), "home")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		for name, named := range map[string]string{"named by the link": link, "named by the target": real} {
			if run(t, link, named) {
				t.Errorf("%s: a linked home was read", name)
			}
		}
	})

	for name, mode := range map[string]os.FileMode{"a home open to its group": 0o750, "a home open to others": 0o705} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := seeded(t)
			if !run(t, home, home) {
				t.Fatal("control: the meta.json under a private home was not read")
			}
			if err := os.Chmod(home, mode); err != nil {
				t.Fatal(err)
			}
			if run(t, home, home) {
				t.Errorf("a home with mode %v was read", mode)
			}
		})
	}

	// A link above the home is not the home's own doing (/tmp on macOS), and
	// the harness may name its folder by the resolved path.
	t.Run("a linked parent", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		home := filepath.Join(base, "real", "home")
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		freehandMeta(t, filepath.Join(home, "sessions", "s1"), nil)
		if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link")); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(home)
		if err != nil {
			t.Fatal(err)
		}
		if !run(t, filepath.Join(base, "link", "home"), resolved) {
			t.Error("a private home under a linked parent was not read")
		}
	})
}
