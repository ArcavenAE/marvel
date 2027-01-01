package session

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// forwardLine parses one vendor line with the real adapter and forwards what it
// emits, as the drain goroutine does. It returns the adapter events.
func forwardLine(t *testing.T, m *Manager, format runtime.StreamFormat, line string) []rtevents.Event {
	t.Helper()
	p, err := runtime.NewStreamParser(format, runtime.StreamParserConfig{AgentID: testCoords().Session})
	if err != nil {
		t.Fatalf("parser: %v", err)
	}
	var got []rtevents.Event
	err = p.Parse(context.Background(), strings.NewReader(line+"\n"), func(ev rtevents.Event) {
		got = append(got, ev)
		m.forwardStreamEvent(testCoords(), ev)
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return got
}

const thinkingBlockLine = `{"type":"assistant","message":{"id":"msg_t","role":"assistant","content":[{"type":"thinking","thinking":"x"}],"usage":{"input_tokens":5,"output_tokens":1}}}`

// A known vendor kind with no v1 event kind is counted and does not take a
// place in the event ring.
func TestKnownUncarriedKindsAreCountedNotRung(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		format runtime.StreamFormat
		line   string
	}{
		{"claude thinking_tokens", runtime.StreamFormatClaudeCodeJSON, `{"type":"system","subtype":"thinking_tokens"}`},
		{"claude thinking block", runtime.StreamFormatClaudeCodeJSON, thinkingBlockLine},
		{"codex reasoning item", runtime.StreamFormatCodexJSON, `{"type":"item.completed","item":{"id":"i1","type":"reasoning","text":"x"}}`},
		{"opencode reasoning part", runtime.StreamFormatOpenCodeJSON, `{"type":"reasoning","sessionID":"ses_1","part":{"type":"reasoning","text":"x"}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ring := events.NewRing(20)
			m := &Manager{Events: ring}
			forwardLine(t, m, tc.format, tc.line)
			forwardLine(t, m, tc.format, tc.line)

			if got := ring.Snapshot(events.Filter{Kind: events.KindAgentError}, 0); len(got) != 0 {
				t.Errorf("ring holds %d agent.error, want none: %+v", len(got), got)
			}
			want := map[string]int{tc.name: 2}
			if got := m.UncarriedEvents(testCoords().Session); !maps.Equal(got, want) {
				t.Errorf("counts = %v, want %v", got, want)
			}
		})
	}
}

// Anything not on the list is reported as before, and the adapter event keeps
// the raw line. These hold before and after the change.
func TestUnknownContentStillReachesRing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		format runtime.StreamFormat
		line   string
		want   string
	}{
		{"unknown subtype", runtime.StreamFormatClaudeCodeJSON, `{"type":"system","subtype":"compact_boundary"}`, `unmapped: unknown system subtype: "compact_boundary"`},
		{"name near a known one", runtime.StreamFormatClaudeCodeJSON, `{"type":"system","subtype":"thinking_tokens_v2"}`, `"thinking_tokens_v2"`},
		{"unknown block", runtime.StreamFormatClaudeCodeJSON, `{"type":"assistant","message":{"content":[{"type":"redacted_thinking"}]}}`, `unmapped: unknown content block type: "redacted_thinking"`},
		{"known name in damaged JSON", runtime.StreamFormatClaudeCodeJSON, `{"type":"system","subtype":"thinking_tokens"`, "parse: malformed json"},
		{"unknown codex item", runtime.StreamFormatCodexJSON, `{"type":"item.completed","item":{"id":"i2","type":"web_search"}}`, `unmapped: unmapped codex item type: "web_search"`},
		{"unknown opencode part", runtime.StreamFormatOpenCodeJSON, `{"type":"snapshot","sessionID":"ses_1","part":{"type":"snapshot"}}`, `"snapshot"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ring := events.NewRing(20)
			m := &Manager{Events: ring}
			got := forwardLine(t, m, tc.format, tc.line)

			rung := ring.Snapshot(events.Filter{Kind: events.KindAgentError}, 0)
			if len(rung) != 1 || !strings.Contains(rung[0].Message, tc.want) {
				t.Fatalf("agent.error = %+v, want one containing %q", rung, tc.want)
			}
			if len(got) != 1 || string(got[0].Raw) != tc.line && !strings.Contains(tc.name, "damaged") {
				t.Errorf("adapter events = %+v, want one with the raw line", got)
			}
			if n := m.UncarriedEvents(testCoords().Session); len(n) != 0 {
				t.Errorf("counts = %v, want none", n)
			}
		})
	}
}

// The request's usage on a thinking-only line reaches the ring as it did.
// This holds before and after the change.
func TestThinkingLineKeepsTurnCompleted(t *testing.T) {
	t.Parallel()
	ring := events.NewRing(20)
	m := &Manager{Events: ring}
	forwardLine(t, m, runtime.StreamFormatClaudeCodeJSON, thinkingBlockLine)

	got := ring.Snapshot(events.Filter{Kind: events.KindAgentTurnCompleted}, 0)
	if len(got) != 1 || !strings.Contains(got[0].Message, "5") {
		t.Errorf("turn.completed = %+v, want one carrying the request's 5 input tokens", got)
	}
}

// A listed kind whose line also carries an error rings as before: the count
// would hide the error. So does one whose line cannot be read.
func TestListedKindCarryingAnErrorStillRings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		format runtime.StreamFormat
		line   string
	}{
		{"claude thinking_tokens", runtime.StreamFormatClaudeCodeJSON, `{"type":"system","subtype":"thinking_tokens","is_error":true,"error":"boom"}`},
		{"codex reasoning item", runtime.StreamFormatCodexJSON, `{"type":"item.completed","item":{"id":"i1","type":"reasoning","status":"failed","error":{"message":"boom"}}}`},
		{"opencode reasoning part", runtime.StreamFormatOpenCodeJSON, `{"type":"reasoning","sessionID":"ses_1","part":{"type":"reasoning","error":"boom"}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ring := events.NewRing(20)
			m := &Manager{Events: ring}
			forwardLine(t, m, tc.format, tc.line)

			if got := ring.Snapshot(events.Filter{Kind: events.KindAgentError}, 0); len(got) != 1 {
				t.Errorf("agent.error = %+v, want one", got)
			}
			if got := m.UncarriedEvents(testCoords().Session); len(got) != 0 {
				t.Errorf("counts = %v, want none", got)
			}
		})
	}
	t.Run("no readable line", func(t *testing.T) {
		t.Parallel()
		ring := events.NewRing(20)
		m := &Manager{Events: ring}
		m.forwardStreamEvent(testCoords(), rtevents.Event{
			Event: rtevents.KindError,
			Data: rtevents.ErrorData{
				Kind:    rtevents.ErrKindUnmapped,
				Message: "codex reasoning item (no v1 event kind)",
			},
		})
		if got := ring.Snapshot(events.Filter{Kind: events.KindAgentError}, 0); len(got) != 1 {
			t.Errorf("agent.error = %+v, want one", got)
		}
	})
}

// Retiring a session drops its counts, so a later session of the same name
// starts at none.
func TestRetiredSessionDropsItsCounts(t *testing.T) {
	t.Parallel()
	m := &Manager{Events: events.NewRing(20)}
	key := testCoords().Session
	forwardLine(t, m, runtime.StreamFormatClaudeCodeJSON, thinkingBlockLine)
	if got := m.UncarriedEvents(key); len(got) != 1 {
		t.Fatalf("counts before the delete = %v, want one kind", got)
	}
	if _, _, err := m.retireInstance(key); err != nil {
		t.Fatalf("retire: %v", err)
	}
	if got := m.UncarriedEvents(key); len(got) != 0 {
		t.Errorf("counts after the delete = %v, want none", got)
	}
}
