package usage

import (
	"os"
	"path/filepath"
	"testing"
)

// A team total that rests on a freehand reading that stopped following the run
// shows as partial. The number itself does not change.

const freehandCall = `{"type": "model_call", "turn": 2}` + "\n"

func teamPartial(a *Accountant) bool {
	return a.TeamSpend(testCoords.Workspace, testCoords.Team).Partial
}

// advance moves meta.json on by one more model call.
func advance(t *testing.T, dir string, calls int) func() {
	t.Helper()
	return func() {
		freehandMeta(t, dir, map[string]any{"model_calls": calls, "input_tokens": 3400 + 100*calls})
	}
}

func TestFreehandStaleWhenCallsGoOn(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(t *testing.T, dir string){
		"meta.json stops changing": func(*testing.T, string) {},
		"meta.json stops being readable": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, ".state", "meta.json"), []byte("{"), 0o600); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, _, _ := newTestAccountant(t, Table{})
			var atOneCall, atTwoCalls bool
			var total int
			freehandSteps(t, a, func(dir string) []streamStep {
				return []streamStep{
					// The first call took a good reading. freehand saves
					// meta.json as a call ends, and here it no longer does.
					{line: freehandCall, before: func() {
						atOneCall = teamPartial(a)
						stop(t, dir)
					}},
					{line: freehandCall, before: func() {
						atTwoCalls = teamPartial(a)
						total = a.TeamSpend(testCoords.Workspace, testCoords.Team).PromptTokens
					}},
				}
			})
			if atOneCall {
				t.Error("partial while the first call after the reading was still running")
			}
			if !atTwoCalls {
				t.Error("not partial after model calls went on past the last good reading")
			}
			if total != 3400 {
				t.Errorf("total = %d, want the last reading's 3400: only the mark changes", total)
			}
		})
	}
}

func TestFreehandNotStale(t *testing.T) {
	t.Parallel()

	t.Run("readings keep up", func(t *testing.T) {
		t.Parallel()
		a, _, _ := newTestAccountant(t, Table{})
		var during []bool
		freehandSteps(t, a, func(dir string) []streamStep {
			next := func(calls int) streamStep {
				return streamStep{line: freehandCall, before: func() {
					during = append(during, teamPartial(a))
					advance(t, dir, calls)()
				}}
			}
			return []streamStep{next(10), next(11), next(12), {line: freehandHigherResult}}
		})
		for i, p := range during {
			if p {
				t.Errorf("partial at step %d with a reading for every call", i)
			}
		}
		if teamPartial(a) {
			t.Error("partial after a run whose result line was read")
		}
	})

	// A later good reading holds the running totals, so it covers the gap, and
	// so does the result line.
	for name, last := range map[string]func(t *testing.T, dir string) streamStep{
		"a later good reading": func(t *testing.T, dir string) streamStep {
			return streamStep{line: freehandCall, before: advance(t, dir, 20)}
		},
		"the result line": func(*testing.T, string) streamStep {
			return streamStep{line: freehandHigherResult}
		},
	} {
		t.Run("recovered by "+name, func(t *testing.T) {
			t.Parallel()
			a, _, _ := newTestAccountant(t, Table{})
			var stale, after bool
			freehandSteps(t, a, func(dir string) []streamStep {
				return []streamStep{
					{line: freehandCall},
					{line: freehandCall},
					{line: freehandCall, before: func() { stale = teamPartial(a) }},
					last(t, dir),
					// Read after the line above has been folded.
					{line: "\n", before: func() { after = teamPartial(a) }},
				}
			})
			if !stale {
				t.Error("control: not partial before the recovery")
			}
			if after {
				t.Error("still partial after the totals caught up")
			}
		})
	}
}

func TestFreehandStaleWithNoResultLine(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		rest    []streamStep
		partial bool
	}{
		"no result line": {nil, true},
		"a result line":  {[]streamStep{{line: freehandResult}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, _, _ := newTestAccountant(t, Table{})
			freehandSteps(t, a, func(string) []streamStep { return tt.rest })
			if got := teamPartial(a); got != tt.partial {
				t.Errorf("live seat: partial = %v, want %v", got, tt.partial)
			}
			a.Forget(testCoords.AgentID)
			if got := teamPartial(a); got != tt.partial {
				t.Errorf("after the seat is forgotten: partial = %v, want %v", got, tt.partial)
			}
		})
	}
}

// A seat forgotten in the middle of a run never said its result.
func TestFreehandStaleWhenForgottenMidRun(t *testing.T) {
	t.Parallel()
	a, _, _ := newTestAccountant(t, Table{})
	var before, after bool
	freehandSteps(t, a, func(dir string) []streamStep {
		return []streamStep{
			{line: freehandCall, before: advance(t, dir, 9)},
			{line: "\n", before: func() {
				before = teamPartial(a)
				a.Forget(testCoords.AgentID)
				after = teamPartial(a)
			}},
		}
	})
	if before {
		t.Error("control: partial before the seat was forgotten")
	}
	if !after {
		t.Error("a seat forgotten with no result line left a total not marked partial")
	}
}
