package runtime

// The freehand stream parser, held to the captured fixtures in
// freehand/testdata and the mapping in freehand/mapping.md. The stream format
// is named by its string, so these tests build before the parser exists.

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime/events"
)

const freehandStreamFormat = StreamFormat("freehand/jsonl")

// freehandParse reads one stream through a fresh freehand parser. behavior is
// what the caller is about to check, so a missing parser fails by that name.
func freehandParse(t *testing.T, behavior string, r io.Reader) (StreamParser, []events.Event) {
	t.Helper()
	p, err := NewStreamParser(freehandStreamFormat, StreamParserConfig{AgentID: "worker-f", Workspace: "aae"})
	if err != nil {
		t.Fatalf("%s: freehand has no stream parser: %v", behavior, err)
	}
	var out []events.Event
	if err := p.Parse(context.Background(), r, func(e events.Event) { out = append(out, e) }); err != nil {
		t.Fatalf("%s: Parse: %v", behavior, err)
	}
	return p, out
}

func freehandFixture(t *testing.T, name string) io.Reader {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("freehand", "testdata", name+".stdout.jsonl"))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return strings.NewReader(string(b))
}

func freehandKinds(evs []events.Event) []events.Kind {
	var out []events.Kind
	for _, e := range evs {
		out = append(out, e.Event)
	}
	return out
}

// freehandEnd returns the data of the one session.ended event.
func freehandEnd(t *testing.T, evs []events.Event) events.SessionEndedData {
	t.Helper()
	var found []events.SessionEndedData
	for _, e := range evs {
		if d, ok := e.Data.(events.SessionEndedData); ok && e.Event == events.KindSessionEnded {
			found = append(found, d)
		}
	}
	if len(found) != 1 {
		t.Fatalf("session.ended events = %d, want 1 (kinds %v)", len(found), freehandKinds(evs))
	}
	return found[0]
}

// The parser keeps the session folder from the first session line: the context
// level is read from a file under it.
func TestFreehandSessionPath(t *testing.T) {
	t.Parallel()
	stream := `{"type": "session", "id": "first", "path": "/scratch/fh/sessions/first", "resumed": false}` + "\n" +
		`{"type": "session", "id": "second", "path": "/scratch/fh/sessions/second", "resumed": false}` + "\n"
	p, _ := freehandParse(t, "the session folder is kept", strings.NewReader(stream))
	keeper, ok := p.(interface{ SessionPath() string })
	if !ok {
		t.Fatal("the parser does not give the session folder: no SessionPath method")
	}
	if got := keeper.SessionPath(); got != "/scratch/fh/sessions/first" {
		t.Errorf("SessionPath = %q, want the folder of the first session line", got)
	}
}

// A run that prints nothing is a clean run with no usage: there is nothing to
// report, and the exit status alone judges it.
func TestFreehandEmptyStream(t *testing.T) {
	t.Parallel()
	_, evs := freehandParse(t, "an empty stream is a clean run", strings.NewReader(""))
	if len(evs) != 0 {
		t.Errorf("events = %v, want none for an empty stream", freehandKinds(evs))
	}
}

// The reason a session ended is freehand's own result status. Only done is
// clean: marvel never resumes a freehand session, so replied, which freehand
// reports only for a resumed run, is not.
func TestFreehandEndReasonIsResultStatus(t *testing.T) {
	t.Parallel()
	for fixture, tc := range map[string]struct {
		status string
		clean  bool
	}{
		"exit-ok":             {"done", true},
		"denial":              {"done", true},
		"context-full":        {"context_full", false},
		"exit-provider-error": {"error", false},
		"usage-limit":         {"stopped_usage_limit", false},
		"usage-resumed":       {"replied", false},
	} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			_, evs := freehandParse(t, "the end reason is the result status", freehandFixture(t, fixture))
			end := freehandEnd(t, evs)
			if end.Reason != tc.status {
				t.Errorf("reason = %q, want %q", end.Reason, tc.status)
			}
			if clean := end.ExitCode == 0; clean != tc.clean {
				t.Errorf("status %q: exit code %d, want clean %v", tc.status, end.ExitCode, tc.clean)
			}
		})
	}
}

// Each stream line maps as mapping.md says. freehand gives a tool line no call
// id, so a result is paired with its call by order, and a command the guard
// blocked did not run.
func TestFreehandMapsStreamLinesToEvents(t *testing.T) {
	t.Parallel()
	_, evs := freehandParse(t, "stream lines map to events", freehandFixture(t, "denial"))
	want := []events.Kind{
		events.KindSessionStarted, events.KindTurnStarted, events.KindToolCall, events.KindToolResult,
		events.KindTurnStarted, events.KindMessageDelta, events.KindMessageCompleted, events.KindSessionEnded,
	}
	if got := freehandKinds(evs); !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	for _, e := range evs {
		if e.Harness != "freehand" || e.HarnessSessionID != "20261223-000000-e27a13" {
			t.Errorf("%s: harness %q, session id %q", e.Event, e.Harness, e.HarnessSessionID)
		}
	}
	call, ok := evs[2].Data.(events.ToolCallData)
	if !ok {
		t.Fatalf("tool.call carries %T", evs[2].Data)
	}
	res, ok := evs[3].Data.(events.ToolResultData)
	if !ok {
		t.Fatalf("tool.result carries %T", evs[3].Data)
	}
	if call.Tool != "bash" || call.CallID == "" || res.CallID != call.CallID {
		t.Errorf("tool %q, call id %q, result id %q; want bash and one shared id", call.Tool, call.CallID, res.CallID)
	}
	if res.OK {
		t.Error("a command the hook blocked reads as run")
	}
	if msg, ok := evs[5].Data.(events.MessageData); !ok || msg.Role != "assistant" || msg.Text != "done" {
		t.Errorf("message = %#v", evs[5].Data)
	}
}

// Retry and compaction lines are diagnostics and make no event. The status on a
// retry line is a number, and must not upset the read.
func TestFreehandDiagnosticLinesMakeNoEvent(t *testing.T) {
	t.Parallel()
	for fixture, want := range map[string][]events.Kind{
		"http-429-then-ok": {
			events.KindSessionStarted, events.KindTurnStarted, events.KindMessageDelta, events.KindMessageCompleted, events.KindSessionEnded,
		},
		"compaction": {
			events.KindSessionStarted,
			events.KindTurnStarted, events.KindToolCall, events.KindToolResult,
			events.KindTurnStarted, events.KindToolCall, events.KindToolResult,
			events.KindTurnStarted, events.KindMessageDelta, events.KindMessageCompleted, events.KindSessionEnded,
		},
	} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			_, evs := freehandParse(t, "diagnostic lines make no event", freehandFixture(t, fixture))
			if got := freehandKinds(evs); !reflect.DeepEqual(got, want) {
				t.Errorf("kinds = %v, want %v", got, want)
			}
		})
	}
}

// A crash or a signal can leave no result line. The parser ends with the stream,
// claims no end of its own and says that no result came.
func TestFreehandRunWithNoResultLineDoesNotEnd(t *testing.T) {
	t.Parallel()
	for _, fixture := range []string{"exception", "exit-sigterm"} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			_, evs := freehandParse(t, "a run with no result line has no end", freehandFixture(t, fixture))
			want := []events.Kind{events.KindSessionStarted, events.KindTurnStarted, events.KindError}
			if got := freehandKinds(evs); !reflect.DeepEqual(got, want) {
				t.Fatalf("kinds = %v, want %v", got, want)
			}
			if d, ok := evs[len(evs)-1].Data.(events.ErrorData); !ok || d.Kind != "no_result" {
				t.Errorf("last event = %+v, want an error of kind no_result", evs[len(evs)-1].Data)
			}
		})
	}
}

// The result line's totals are the session's. A model with no price reads as
// cost unknown, not as zero.
func TestFreehandSessionUsage(t *testing.T) {
	t.Parallel()
	_, evs := freehandParse(t, "session.ended carries the run's usage", freehandFixture(t, "exit-ok"))
	usage := freehandEnd(t, evs).Usage
	if usage.In != 100 || usage.Out != 5 || usage.Cost != nil {
		t.Errorf("usage in %d, out %d, cost %v; want 100, 5 and no cost", usage.In, usage.Out, usage.Cost)
	}
}

// A headless freehand launch with a sink reports its stream, so marvel reads it.
func TestFreehandHeadlessLaunchStreams(t *testing.T) {
	t.Parallel()
	ctx := freehandContext(t, nil)
	streamer, ok := any(&Freehand{}).(StreamCapable)
	if !ok {
		t.Fatal("freehand does not stream: no SupportsStream")
	}
	if !streamer.SupportsStream(ctx) {
		t.Error("a headless freehand launch must support a stream")
	}
	if streamer.SupportsStream(freehandContext(t, func(rt *api.Runtime) { rt.Mode = "" })) {
		t.Error("an interactive freehand launch prints no stream")
	}
	ctx.StreamPath = filepath.Join(t.TempDir(), "sink")
	res := prepareFreehand(t, ctx)
	if res.Stream == nil || res.Stream.Format != freehandStreamFormat || res.Stream.Path != ctx.StreamPath {
		t.Errorf("Stream = %+v, want the freehand format at the sink", res.Stream)
	}
}

// Three line types are in freehand's source and in no fixture, so these lines
// carry the type and nothing else. reasoning is an ordinary event that may come
// often, so it is dropped, as goose's thinking is: a warning for each would push
// real events out of the ring. The other two are reported, one per line.
func TestFreehandLinesWithNoMapping(t *testing.T) {
	t.Parallel()
	stream := `{"type": "reasoning"}` + "\n" + `{"type": "context_edit"}` + "\n" +
		`{"type": "reasoning"}` + "\n" + `{"type": "transport_fallback"}` + "\n"
	_, evs := freehandParse(t, "reasoning is dropped and other unmapped lines are reported", strings.NewReader(stream))
	var got []string
	for _, e := range evs {
		d, ok := e.Data.(events.ErrorData)
		if !ok || d.Kind != events.ErrKindUnmapped {
			t.Fatalf("event %s carries %#v, want an unmapped error", e.Event, e.Data)
		}
		got = append(got, d.Message)
	}
	if len(got) != 2 || !strings.Contains(got[0], "context_edit") || !strings.Contains(got[1], "transport_fallback") {
		t.Errorf("unmapped = %q, want context_edit then transport_fallback and nothing for reasoning", got)
	}
}

// A command the guard blocked is counted on session.ended, and the run that
// ends done after it is still a clean end, as a goose run with a denial is.
func TestFreehandGuardDenialIsCounted(t *testing.T) {
	t.Parallel()
	for _, fixture := range []string{"denial", "broken-config"} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			_, evs := freehandParse(t, "a guard denial is counted", freehandFixture(t, fixture))
			end := freehandEnd(t, evs)
			if end.Reason != "done" || end.ExitCode != 0 {
				t.Errorf("end = %q exit %d, want a clean done", end.Reason, end.ExitCode)
			}
			want := []events.PermissionDenial{{Tool: "bash", CallID: "1"}}
			if end.Metering == nil || !reflect.DeepEqual(end.Metering.PermissionDenials, want) {
				t.Errorf("a guard denial is counted: metering = %+v, want denials %+v", end.Metering, want)
			}
		})
	}
}

// Only a bash result that starts with the guard's words and the space after
// them is a denial. The same words later in a result, without the space, or
// from another tool are ordinary output.
func TestFreehandDenialIsTheExactStartOfABashResult(t *testing.T) {
	t.Parallel()
	line := func(tool, result string) string {
		return `{"type": "tool_start", "name": "` + tool + `", "args": {}}` + "\n" +
			`{"type": "tool_end", "name": "` + tool + `", "result": "` + result + `"}` + "\n"
	}
	stream := line("bash", "bash: blocked by hook: one") +
		line("bash", `said bash: blocked by hook: quoted\n[exit 0, 0.1s]`) +
		line("bash", `bash: blocked by hook:nospace\n[exit 0, 0.1s]`) +
		line("read_file", "bash: blocked by hook: a file's text") +
		line("bash", "bash: blocked by hook: two") +
		`{"type": "result", "status": "done", "usage": {}}` + "\n"
	_, evs := freehandParse(t, "a denial is the exact start of a bash result", strings.NewReader(stream))

	var ok []bool
	for _, e := range evs {
		if d, isResult := e.Data.(events.ToolResultData); isResult {
			ok = append(ok, d.OK)
		}
	}
	if want := []bool{false, true, true, true, false}; !reflect.DeepEqual(ok, want) {
		t.Errorf("tool results ok = %v, want %v", ok, want)
	}
	end := freehandEnd(t, evs)
	want := []events.PermissionDenial{{Tool: "bash", CallID: "1"}, {Tool: "bash", CallID: "5"}}
	if end.Metering == nil || !reflect.DeepEqual(end.Metering.PermissionDenials, want) {
		t.Errorf("a denial is the exact start of a bash result: metering = %+v, want denials %+v", end.Metering, want)
	}
}

// freehand writes one text line per piece of a reply, and a run record keeps
// the last message. So a done run says its whole reply, the result line's
// summary, before it ends. Another status's summary is why it stopped.
func TestFreehandDoneRunSaysItsWholeReply(t *testing.T) {
	t.Parallel()
	pieces := `{"type": "text", "delta": "Two files"}` + "\n" + `{"type": "text", "delta": " changed"}` + "\n" +
		`{"type": "text", "delta": "."}` + "\n"
	said := func(status string) (last events.Event) {
		stream := pieces + `{"type": "result", "status": "` + status + `", "summary": "Two files changed.", "usage": {}}` + "\n"
		_, evs := freehandParse(t, "a done run says its whole reply", strings.NewReader(stream))
		for _, e := range evs {
			if _, ok := e.Data.(events.MessageData); ok {
				last = e
			}
		}
		if evs[len(evs)-1].Event != events.KindSessionEnded {
			t.Errorf("%s: last event = %s, want session.ended", status, evs[len(evs)-1].Event)
		}
		return last
	}
	want := events.MessageData{Role: "assistant", Text: "Two files changed."}
	if e := said("done"); e.Event != events.KindMessageCompleted || e.Data != want {
		t.Errorf("done: last message = %s %+v, want message.completed %+v", e.Event, e.Data, want)
	}
	if e := said("context_full"); e.Event != events.KindMessageDelta {
		t.Errorf("context_full: last message = %s %+v, want the last delta", e.Event, e.Data)
	}
}

// freehand ends a bash result with its own last line. Only exit 0 there is a
// command that ran and succeeded.
func TestFreehandBashResultIsOKOnlyOnExitZero(t *testing.T) {
	t.Parallel()
	var stream strings.Builder
	for _, result := range []string{
		`out\n[exit 0, 0.1s]`,
		`out\n[exit 1, 0.1s]`,
		`out\n[killed after 120s timeout]`,
		`bash: no such command`,
		`[exit 0, 0.1s]\n[exit 2, 0.3s]`,
		`bash: blocked by hook: no`,
	} {
		stream.WriteString(`{"type": "tool_start", "name": "bash", "args": {}}` + "\n" +
			`{"type": "tool_end", "name": "bash", "result": "` + result + `"}` + "\n")
	}
	stream.WriteString(`{"type": "result", "status": "done", "usage": {}}` + "\n")
	_, evs := freehandParse(t, "a bash result is ok only on exit 0", strings.NewReader(stream.String()))
	var ok []bool
	for _, e := range evs {
		if d, isResult := e.Data.(events.ToolResultData); isResult {
			ok = append(ok, d.OK)
		}
	}
	if want := []bool{true, false, false, false, false, false}; !reflect.DeepEqual(ok, want) {
		t.Errorf("tool results ok = %v, want %v", ok, want)
	}
	if end := freehandEnd(t, evs); end.Metering == nil || len(end.Metering.PermissionDenials) != 1 {
		t.Errorf("metering = %+v, want the one denial only", end.Metering)
	}
}

// A call whose result never came does not take the next call's result.
func TestFreehandNewCallDropsAnOpenOne(t *testing.T) {
	t.Parallel()
	start := `{"type": "tool_start", "name": "read_file", "args": {}}` + "\n"
	stream := start + start + `{"type": "tool_end", "name": "read_file", "result": "x"}` + "\n"
	_, evs := freehandParse(t, "a new call drops an open one", strings.NewReader(stream))
	d, ok := evs[len(evs)-1].Data.(events.ToolResultData)
	if !ok || d.CallID != "2" {
		t.Errorf("result = %+v, want the second call's", evs[len(evs)-1].Data)
	}
}

// A usage field of another type costs the usage, not the end of the run.
func TestFreehandBadUsageKeepsTheEnd(t *testing.T) {
	t.Parallel()
	stream := `{"type": "result", "status": "done", "usage": {"input_tokens": "many"}}` + "\n"
	_, evs := freehandParse(t, "a bad usage field keeps the end", strings.NewReader(stream))
	if end := freehandEnd(t, evs); end.Reason != "done" || end.ExitCode != 0 {
		t.Errorf("end = %q exit %d, want a clean done", end.Reason, end.ExitCode)
	}
	if d, ok := evs[0].Data.(events.ErrorData); !ok || d.Kind != events.ErrKindParse {
		t.Errorf("first event = %+v, want a parse error for the usage", evs[0].Data)
	}
}
