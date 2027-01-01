package session

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime/claudecode"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
	"github.com/arcavenae/marvel/internal/runtime/freehand"
)

type streamParser interface {
	Parse(ctx context.Context, r io.Reader, emit func(rtevents.Event)) error
}

// recordedRun folds a captured stream into a drain the way a live session
// does, then records a scheduled run with the outcome the pane's exit status
// chose, and returns the record.
func recordedRun(t *testing.T, p streamParser, stream string, outcome api.RunOutcome, exitStatus string) api.RunRecord {
	t.Helper()
	drain := &usageDrain{}
	if err := p.Parse(context.Background(), strings.NewReader(stream), drain.note); err != nil {
		t.Fatalf("parse: %v", err)
	}
	store := api.NewStore()
	if err := store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := store.CreateTeam(&api.Team{
		Name: "timers", Workspace: "ws",
		Roles: []api.Role{{Name: "refresh", Replicas: 1, Schedule: runTestSchedule()}},
	}); err != nil {
		t.Fatalf("create team: %v", err)
	}
	mgr := NewManager(store, nil)
	sess := api.Session{Name: "timers-refresh-g1-0", Workspace: "ws", Team: "timers", Role: "refresh"}
	mgr.recordScheduledRun(sess, outcome, exitStatus, drain.tail)
	st, found := store.GetScheduleStatus("ws/timers/refresh")
	if !found || len(st.History) != 1 {
		t.Fatalf("status = %+v (found %v), want one run", st, found)
	}
	return st.History[0]
}

func freehandStream(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "runtime", "freehand", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return string(b)
}

// A run that exits 0 while its end event reports failure is a failed run with
// no result: the last text is not an answer.
func TestRunRecordFollowsAFailedEndEvent(t *testing.T) {
	full := freehandStream(t, "context-full.stdout.jsonl")
	// The text line stands for the partial reply a run had streamed before it
	// stopped, which the record would otherwise keep as its result.
	partial := strings.Replace(full, `{"type": "result"`, `{"type": "text", "delta": "half an answer"}`+"\n"+`{"type": "result"`, 1)

	cases := map[string]struct {
		parser streamParser
		stream string
	}{
		"claude is_error": {
			claudecode.NewParser(claudecode.Config{}),
			`{"type":"assistant","session_id":"run-1","message":{"id":"msg_1","model":"claude-haiku-4-5","role":"assistant","content":[{"type":"text","text":"half an answer"}]}}
{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"run-1"}
`,
		},
	}
	for _, status := range []string{"context_full", "stopped_max_turns", "stopped_max_cost", "stopped_refusal", "stopped_usage_limit"} {
		cases["freehand "+status] = struct {
			parser streamParser
			stream string
		}{freehand.NewParser(freehand.Config{}), strings.Replace(partial, "context_full", status, 1)}
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := recordedRun(t, tc.parser, tc.stream, api.RunSucceeded, "0")
			if r.Outcome != api.RunFailed {
				t.Errorf("outcome = %q, want %q: the end event reported failure", r.Outcome, api.RunFailed)
			}
			if r.Result != "" {
				t.Errorf("result = %q, want empty: the run stopped before an answer", r.Result)
			}
			if r.ExitStatus != "0" {
				t.Errorf("exit status = %q, want the process's own 0", r.ExitStatus)
			}
		})
	}
}

// The guards: a true success, a nonzero exit, and a stream whose end event is
// missing or does not decode keep the outcome the exit status chose.
func TestRunRecordKeepsTheExitStatusOutcome(t *testing.T) {
	ok := freehandStream(t, "exit-ok.stdout.jsonl")
	end := strings.LastIndex(ok, `{"type": "result"`)
	if end < 0 {
		t.Fatal("exit-ok fixture has no result line")
	}
	cases := map[string]struct {
		stream  string
		outcome api.RunOutcome
		exit    string
	}{
		"true success":      {ok, api.RunSucceeded, "0"},
		"nonzero exit":      {ok, api.RunFailed, "3"},
		"missing end event": {ok[:end], api.RunSucceeded, "0"},
		"damaged end event": {ok[:end] + `{"type": "result", "status": ` + "\n", api.RunSucceeded, "0"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := recordedRun(t, freehand.NewParser(freehand.Config{}), tc.stream, tc.outcome, tc.exit)
			if r.Outcome != tc.outcome || r.ExitStatus != tc.exit {
				t.Errorf("run = %q exit %q, want %q exit %q", r.Outcome, r.ExitStatus, tc.outcome, tc.exit)
			}
			if r.Result == "" {
				t.Error("result is empty, want the last message kept")
			}
		})
	}
}

// The last end event decides, whichever way an earlier one went.
func TestRunRecordFollowsTheLastEndEvent(t *testing.T) {
	ok := freehandStream(t, "exit-ok.stdout.jsonl")
	early := freehandStream(t, "context-full.stdout.jsonl")
	t.Run("failed then good", func(t *testing.T) {
		r := recordedRun(t, freehand.NewParser(freehand.Config{}), early+ok, api.RunSucceeded, "0")
		if r.Outcome != api.RunSucceeded || r.Result == "" {
			t.Errorf("run = %q result %q, want succeeded with its result", r.Outcome, r.Result)
		}
	})
	t.Run("good then failed", func(t *testing.T) {
		r := recordedRun(t, freehand.NewParser(freehand.Config{}), ok+early, api.RunSucceeded, "0")
		if r.Outcome != api.RunFailed || r.Result != "" {
			t.Errorf("run = %q result %q, want failed with no result", r.Outcome, r.Result)
		}
	})
}
