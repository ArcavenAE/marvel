package usage

// freehand's stream carries no context level. The level and the running token
// totals are in .state/meta.json under the session folder the stream names.
// The hand count below is from the usage-first and usage-resumed recordings.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/runtime"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

const (
	freehandTestdata = "../runtime/freehand/testdata"
	freehandResult   = `{"type": "result", "status": "done", "usage": {"input_tokens": 100, "output_tokens": 5, "cost_usd": 0.0}}` + "\n"
)

// privateDir is a directory as a seat's own home is made: this user's alone.
func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// freehandMeta writes the recorded meta.json, with over laid on it, as the
// session folder dir would hold it.
func freehandMeta(t *testing.T, dir string, over map[string]any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(freehandTestdata, "session", "state", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	for k, v := range over {
		meta[k] = v
	}
	if b, err = json.Marshal(meta); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, ".state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// freehandRun parses one stream for a seat whose private home is home, naming
// dir as its session folder, and folds every event.
func freehandRun(t *testing.T, home, dir, rest string) (*Accountant, *recordSink) {
	t.Helper()
	a, sink, _ := newTestAccountant(t, Table{})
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
	stream := string(line) + "\n" + `{"type": "model_call", "turn": 1}` + "\n" + rest
	if err := p.Parse(context.Background(), strings.NewReader(stream), func(e rtevents.Event) { a.Observe(testCoords, e) }); err != nil {
		t.Fatal(err)
	}
	return a, sink
}

// wantFreehandReading checks the level and the hand-counted totals.
func wantFreehandReading(t *testing.T, a *Accountant, sink *recordSink) {
	t.Helper()
	c, ok := sink.get(testCoords.AgentID)
	if !ok {
		t.Fatal("no context reading: the level in meta.json was not read")
	}
	if c.ContextTokens != 1300 || c.ContextLimit != 200000 {
		t.Errorf("context = %d of %d, want last_context_tokens 1300 of 200000", c.ContextTokens, c.ContextLimit)
	}
	sp, _ := a.SessionSpend(testCoords.AgentID)
	if sp.In != 3400 || sp.Out != 60 || sp.CacheReadIn != 2100 || sp.CacheCreationIn != 65 {
		t.Errorf("totals in %d, out %d, cache read %d, cache write %d; want 3400, 60, 2100, 65",
			sp.In, sp.Out, sp.CacheReadIn, sp.CacheCreationIn)
	}
	if sp.PromptTokens != 3400 {
		t.Errorf("prompt tokens = %d, want 3400: the input holds the cached tokens", sp.PromptTokens)
	}
}

func TestFreehandContextFromMeta(t *testing.T) {
	t.Parallel()

	// A model with no price is recorded with cost_known false and cost 0.0.
	t.Run("level, totals and unknown cost", func(t *testing.T) {
		t.Parallel()
		home := privateDir(t)
		dir := filepath.Join(home, "sessions", "s1")
		freehandMeta(t, dir, nil)
		a, sink := freehandRun(t, home, dir, freehandResult)
		wantFreehandReading(t, a, sink)
		if sp, _ := a.SessionSpend(testCoords.AgentID); sp.CostReported {
			t.Errorf("cost %v reported for a model with no price, want unknown", sp.CostUSD)
		}
		if s := a.Stats(); s.ReconcileMismatches != 0 || s.CumulationViolations != 0 {
			t.Errorf("reconcile mismatches %d, violations %d, want none", s.ReconcileMismatches, s.CumulationViolations)
		}
	})

	t.Run("known cost", func(t *testing.T) {
		t.Parallel()
		home := privateDir(t)
		dir := filepath.Join(home, "sessions", "s1")
		freehandMeta(t, dir, map[string]any{"cost_known": true, "cost_usd": 0.25})
		a, _ := freehandRun(t, home, dir, freehandResult)
		if sp, _ := a.SessionSpend(testCoords.AgentID); !sp.CostReported || sp.CostUSD != 0.25 {
			t.Errorf("cost = %v reported %v, want 0.25", sp.CostUSD, sp.CostReported)
		}
	})

	t.Run("a run with no result line", func(t *testing.T) {
		t.Parallel()
		home := privateDir(t)
		dir := filepath.Join(home, "sessions", "s1")
		freehandMeta(t, dir, nil)
		a, sink := freehandRun(t, home, dir, "")
		wantFreehandReading(t, a, sink)
	})

	// The path is the seat's own text, so only a plain file under the seat's
	// home is read. The first run is the control that shows reading works.
	t.Run("only under the home", func(t *testing.T) {
		t.Parallel()
		home, outside := privateDir(t), t.TempDir()
		inside := filepath.Join(home, "sessions", "s1")
		freehandMeta(t, inside, nil)
		_, sink := freehandRun(t, home, inside, "")
		if _, ok := sink.get(testCoords.AgentID); !ok {
			t.Fatal("control: the meta.json under the home was not read")
		}
		away := filepath.Join(outside, "sessions", "s1")
		freehandMeta(t, away, nil)
		link := filepath.Join(home, "sessions", "link")
		if err := os.Symlink(away, link); err != nil {
			t.Fatal(err)
		}
		for name, dir := range map[string]string{
			"another folder": away,
			"a link out":     link,
			"a dot-dot path": home + "/sessions/../../" + filepath.Base(outside) + "/sessions/s1",
		} {
			if _, sink := freehandRun(t, home, dir, ""); sink.writes != 0 {
				t.Errorf("%s: a meta.json outside the home was read", name)
			}
		}
	})

	// With no store to read, the result line's totals are still the run's.
	t.Run("no meta.json", func(t *testing.T) {
		t.Parallel()
		home := privateDir(t)
		a, sink := freehandRun(t, home, filepath.Join(home, "sessions", "s1"), freehandResult)
		sp, _ := a.SessionSpend(testCoords.AgentID)
		if sp.In != 100 || sp.Out != 5 || sp.CostReported {
			t.Errorf("spend in %d, out %d, cost reported %v; want 100, 5 and no cost", sp.In, sp.Out, sp.CostReported)
		}
		if c, ok := sink.get(testCoords.AgentID); ok && c.ContextTokens != 0 {
			t.Errorf("context = %d with no meta.json, want none", c.ContextTokens)
		}
	})
}
