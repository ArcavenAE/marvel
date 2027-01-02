package session

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime/claudecode"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
	"github.com/arcavenae/marvel/internal/runtime/freehand"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

// The stream feeder, the run record and the list of refusals
// (docs/design/blocked-state.md sections 2, 3 and 5). Each test folds a
// stream into a finished run's drain and lets the manager reap its pane on the
// in-memory tmux. The records are read as JSON, as a client reads them.

type refusalView struct {
	At     string `json:"at"`
	Source string `json:"source"`
	Tool   string `json:"tool"`
	CallID string `json:"call_id"`
	Reason string `json:"reason"`
}

// seatView is a session's blocked record.
type seatView struct {
	Blocked *struct {
		Causes   []api.BlockedCause `json:"causes"`
		Fed      []string           `json:"fed"`
		Refusals []refusalView      `json:"refusals"`
	} `json:"blocked"`
}

// recordView is a run record's blocked fields, absent when the run could not
// be measured.
type recordView struct {
	PermissionDenials int `json:"permission_denials"`
	Blocked           *struct {
		Cause    *api.BlockedCause `json:"cause"`
		Refusals *[]refusalView    `json:"refusals"`
	} `json:"blocked"`
}

func asJSON[T any](t *testing.T, v any) T {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return out
}

type drainMode int

const (
	drainDone drainMode = iota
	// drainAbsent is an adopted pane, which never had a stream.
	drainAbsent
	// drainWedged is a drain still running when the run is reaped.
	drainWedged
)

type finishedRun struct {
	harness   string
	events    []rtevents.Event
	scheduled bool
	exit      string
	drain     drainMode
}

type blockedRun struct {
	t     *testing.T
	store *api.Store
	ring  *events.Ring
	mgr   *Manager
	tmux  *fake.Driver
	key   string
}

const runTeamKey = "ws/timers/refresh"

func newBlockedRun(t *testing.T, r finishedRun) *blockedRun {
	t.Helper()
	store := api.NewStore()
	driver := fake.New()
	b := &blockedRun{t: t, store: store, ring: events.NewRing(64), mgr: NewManager(store, driver), tmux: driver, key: "ws/timers-refresh-g1-0"}
	b.mgr.Events = b.ring
	if err := store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatal(err)
	}
	role := api.Role{Name: "refresh", Replicas: 1}
	if r.scheduled {
		role.Schedule = runTestSchedule()
	}
	if err := store.CreateTeam(&api.Team{Name: "timers", Workspace: "ws", Roles: []api.Role{role}}); err != nil {
		t.Fatal(err)
	}
	if err := driver.NewSession("marvel-ws"); err != nil {
		t.Fatal(err)
	}
	pane, err := driver.NewPaneAt("marvel-ws", "run", "run", "", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession(&api.Session{
		Name: "timers-refresh-g1-0", Workspace: "ws", Team: "timers", Role: "refresh",
		Runtime: api.Runtime{Name: r.harness, Command: r.harness, Mode: api.RuntimeModeHeadless},
		State:   api.SessionRunning, PaneID: pane,
	}); err != nil {
		t.Fatal(err)
	}
	if r.drain != drainAbsent {
		d := &usageDrain{done: make(chan struct{})}
		for _, ev := range r.events {
			d.note(ev)
		}
		if r.drain == drainDone {
			close(d.done)
		}
		b.mgr.drains[b.key] = d
	}
	exit := r.exit
	if exit == "" {
		exit = "0"
	}
	driver.Exit(pane, exit)
	return b
}

func reaped(t *testing.T, r finishedRun) *blockedRun {
	t.Helper()
	b := newBlockedRun(t, r)
	b.mgr.ReapDead()
	return b
}

func (b *blockedRun) seat() seatView {
	b.t.Helper()
	s, err := b.store.GetSession(b.key)
	if err != nil {
		b.t.Fatal(err)
	}
	return asJSON[seatView](b.t, s)
}

func (b *blockedRun) record() recordView {
	b.t.Helper()
	st, ok := b.store.GetScheduleStatus(runTeamKey)
	if !ok || len(st.History) != 1 {
		b.t.Fatalf("status = %+v (found %v), want one run", st, ok)
	}
	return asJSON[recordView](b.t, st.History[0])
}

func (b *blockedRun) count(k events.Kind) int {
	return len(b.ring.Snapshot(events.Filter{Kind: k}, 0))
}

// streamCause is the session's one cause, required to be the stream's.
func (b *blockedRun) streamCause() api.BlockedCause {
	b.t.Helper()
	s := b.seat()
	if s.Blocked == nil || len(s.Blocked.Causes) != 1 || s.Blocked.Causes[0].Source != api.BlockedFromStream {
		b.t.Fatalf("record = %+v, want one cause from the stream", s.Blocked)
	}
	return s.Blocked.Causes[0]
}

// wantUnblockedButFed requires a measured run with no cause, on the session
// and in its run record, and returns the listed refusals.
func (b *blockedRun) wantUnblockedButFed() []refusalView {
	b.t.Helper()
	s := b.seat()
	if s.Blocked == nil || !slices.Contains(s.Blocked.Fed, "stream") || len(s.Blocked.Causes) != 0 {
		b.t.Fatalf("record = %+v, want a fed stream and no cause", s.Blocked)
	}
	r := b.record()
	if r.Blocked == nil || r.Blocked.Cause != nil || r.Blocked.Refusals == nil {
		b.t.Fatalf("run record = %+v, want both fields, with no cause", r.Blocked)
	}
	if len(*r.Blocked.Refusals) != len(s.Blocked.Refusals) {
		b.t.Fatalf("run record lists %d refusals and the session %d", len(*r.Blocked.Refusals), len(s.Blocked.Refusals))
	}
	return s.Blocked.Refusals
}

func (b *blockedRun) wantNotMeasurable() {
	b.t.Helper()
	// A control run in the same test shows the stream can be measured at all.
	control := reaped(b.t, finishedRun{harness: "claude", events: claudeEnd(b.t, true, "c1"), scheduled: true})
	control.streamCause()
	if s := b.seat(); s.Blocked != nil && (slices.Contains(s.Blocked.Fed, "stream") || len(s.Blocked.Causes) != 0) {
		b.t.Fatalf("record = %+v, want the stream not measurable", s.Blocked)
	}
	if r := b.record(); r.Blocked != nil {
		b.t.Fatalf("run record = %+v, want neither field", r.Blocked)
	}
	if n := b.count(events.KindSessionBlocked); n != 0 {
		b.t.Fatalf("session.blocked = %d, want none", n)
	}
}

func parsed(t *testing.T, p streamParser, stream string) []rtevents.Event {
	t.Helper()
	var out []rtevents.Event
	if err := p.Parse(context.Background(), strings.NewReader(stream), func(ev rtevents.Event) { out = append(out, ev) }); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return out
}

// claudeEnd is a claude stream whose result line refuses the named calls, each
// of the tool "Bash".
func claudeEnd(t *testing.T, isError bool, callIDs ...string) []rtevents.Event {
	t.Helper()
	denials := []map[string]string{}
	for _, id := range callIDs {
		denials = append(denials, map[string]string{"tool_name": "Bash", "tool_use_id": id})
	}
	line, err := json.Marshal(map[string]any{
		"type": "result", "subtype": "success", "is_error": isError, "session_id": "run-1", "permission_denials": denials,
	})
	if err != nil {
		t.Fatal(err)
	}
	return parsed(t, claudecode.NewParser(claudecode.Config{}), string(line)+"\n")
}

// A one-off run that reports failure and holds a refusal is blocked, and stays
// so: nothing clears a stream's cause. The pane's exit status says nothing.
func TestAFailedRunWithRefusalsIsBlockedAndStaysSo(t *testing.T) {
	b := reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, true, "c1", "c2", "c3"), scheduled: true, exit: "0"})
	c := b.streamCause()
	if c.Kind != api.BlockedRefusal || c.Reason != "denied" || c.Tool != "Bash" || c.CallID != "c3" || c.Since.IsZero() {
		t.Fatalf("cause = %+v, want the last of the three refusals", c)
	}
	s := b.seat()
	var ids []string
	for _, r := range s.Blocked.Refusals {
		ids = append(ids, r.CallID)
		if r.Source != "stream" || r.Reason != "denied" || r.Tool != "Bash" || r.At != s.Blocked.Refusals[0].At {
			t.Errorf("refusal = %+v, want the stream's, all at the end event's time", r)
		}
	}
	if !slices.Equal(ids, []string{"c1", "c2", "c3"}) {
		t.Fatalf("refusals = %v, want the three in their order", ids)
	}
	r := b.record()
	if r.Blocked == nil || r.Blocked.Cause == nil || r.Blocked.Cause.CallID != "c3" || r.Blocked.Refusals == nil || len(*r.Blocked.Refusals) != 3 {
		t.Fatalf("run record = %+v, want the same cause and list", r.Blocked)
	}
	b.mgr.ReapDead()
	b.streamCause()
	if n := b.count(events.KindSessionBlocked); n != 1 {
		t.Fatalf("session.blocked = %d, want 1", n)
	}
	if n := b.count(events.KindSessionUnblocked); n != 0 {
		t.Fatalf("session.unblocked = %d, want none", n)
	}
}

func TestAFailedRunIsBlockedWhateverThePaneExitSays(t *testing.T) {
	reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, true, "c1"), scheduled: true, exit: "3"}).streamCause()
	b := reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, false, "c1"), scheduled: true, exit: "3"})
	if got := b.wantUnblockedButFed(); len(got) != 1 {
		t.Fatalf("refusals = %+v, want the one kept", got)
	}
}

func TestARunThatFailedWithoutARefusalIsNotBlocked(t *testing.T) {
	b := reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, true), scheduled: true})
	if got := b.wantUnblockedButFed(); len(got) != 0 {
		t.Fatalf("refusals = %+v, want none", got)
	}
}

func TestARunThatFinishedKeepsItsRefusalsUnblocked(t *testing.T) {
	b := reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, false, "c1", "c2"), scheduled: true})
	if got := b.wantUnblockedButFed(); len(got) != 2 {
		t.Fatalf("refusals = %+v, want both kept", got)
	}
}

func TestAFreehandGuardRefusalBlocksAFailedRun(t *testing.T) {
	stream := freehandStream(t, "denial.stdout.jsonl")
	failed := strings.Replace(stream, `"status": "done"`, `"status": "stopped_refusal"`, 1)
	b := reaped(t, finishedRun{harness: "freehand", events: parsed(t, freehand.NewParser(freehand.Config{}), failed), scheduled: true})
	if c := b.streamCause(); c.Reason != "guard" || c.Tool != "bash" || c.CallID != "1" {
		t.Fatalf("cause = %+v, want the guard's", c)
	}
	ok := reaped(t, finishedRun{harness: "freehand", events: parsed(t, freehand.NewParser(freehand.Config{}), stream), scheduled: true})
	if got := ok.wantUnblockedButFed(); len(got) != 1 || got[0].Reason != "guard" {
		t.Fatalf("refusals = %+v, want the guard's one", got)
	}
}

// The list holds the newest 20. The cause is the last, and stays.
func TestTheListKeepsTheNewestTwenty(t *testing.T) {
	for _, n := range []int{20, 21} {
		var ids []string
		for i := range n {
			ids = append(ids, fmt.Sprintf("c%d", i))
		}
		b := reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, true, ids...), scheduled: true})
		if c := b.streamCause(); c.CallID != ids[n-1] {
			t.Fatalf("%d: cause = %+v, want the last", n, c)
		}
		got := b.seat().Blocked.Refusals
		if len(got) != 20 || got[0].CallID != ids[n-20] || got[19].CallID != ids[n-1] {
			t.Fatalf("%d: list = %+v, want the newest 20", n, got)
		}
	}
}

// Ids that are not plain are emptied. Two refusals with emptied ids, the same
// tool and the same time are still two.
func TestRefusalsWithEmptiedIDsAreNotMerged(t *testing.T) {
	b := reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, true, "SECRET one; x", "SECRET two; x"), scheduled: true})
	if c := b.streamCause(); c.CallID != "" {
		t.Fatalf("cause = %+v, want an emptied id", c)
	}
	if got := b.seat().Blocked.Refusals; len(got) != 2 {
		t.Fatalf("refusals = %+v, want both", got)
	}
	s, err := b.store.GetSession(b.key)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := b.store.GetScheduleStatus(runTeamKey)
	raw, _ := json.Marshal([]any{s, st, b.ring.Snapshot(events.Filter{}, 0)})
	if strings.Contains(string(raw), "SECRET") {
		t.Fatalf("a call id the model wrote was kept: %s", raw)
	}
}

func TestAStreamWithNoEndEventIsNotMeasurable(t *testing.T) {
	stream := freehandStream(t, "denial.stdout.jsonl")
	cut := stream[:strings.LastIndex(stream, `{"type": "result"`)]
	reaped(t, finishedRun{harness: "freehand", events: parsed(t, freehand.NewParser(freehand.Config{}), cut), scheduled: true}).wantNotMeasurable()
}

// goose lists failed tools with declined ones, and codex gives no end event.
func TestAStreamThatDoesNotTellARefusalIsNotMeasurable(t *testing.T) {
	end := []rtevents.Event{{Event: rtevents.KindSessionEnded, Data: rtevents.SessionEndedData{
		ExitCode: 1, RefusalsRead: true,
		Metering: &rtevents.Metering{PermissionDenials: []rtevents.PermissionDenial{{Tool: "shell", CallID: "c1"}}},
	}}}
	for _, harness := range []string{"goose", "codex", "opencode"} {
		t.Run(harness, func(t *testing.T) {
			reaped(t, finishedRun{harness: harness, events: end, scheduled: true}).wantNotMeasurable()
		})
	}
}

func TestAnAdoptedRunIsNotMeasurable(t *testing.T) {
	reaped(t, finishedRun{harness: "claude", scheduled: true, drain: drainAbsent}).wantNotMeasurable()
}

func TestARunWhoseDrainIsStillRunningIsNotMeasurable(t *testing.T) {
	reaped(t, finishedRun{harness: "claude", events: claudeEnd(t, true, "c1"), scheduled: true, drain: drainWedged}).wantNotMeasurable()
}

// A reader never sees a finished run without its block, so every write that
// holds the run finished holds its cause too.
func TestTheCauseIsSetBeforeTheRunIsMarkedSucceeded(t *testing.T) {
	b := newBlockedRun(t, finishedRun{harness: "claude", events: claudeEnd(t, true, "c1"), scheduled: true})
	finished := 0
	b.store.SessionWritten = func(s api.Session) {
		if s.State != api.SessionSucceeded {
			return
		}
		finished++
		if s.Blocked == nil || len(s.Blocked.Causes) != 1 || s.Blocked.Causes[0].Source != api.BlockedFromStream {
			t.Errorf("as the run turned finished its record was %+v, want the stream's cause", s.Blocked)
		}
	}
	b.mgr.ReapDead()
	if finished == 0 {
		t.Fatal("no write marked the run finished")
	}
}

// A run deleted after it ended and before it was reaped is recorded the same.
func TestADeletedFinishedRunRecordsItsBlock(t *testing.T) {
	b := newBlockedRun(t, finishedRun{harness: "claude", events: claudeEnd(t, true, "c1"), scheduled: true})
	if err := b.mgr.Delete(b.key); err != nil {
		t.Fatal(err)
	}
	if r := b.record(); r.Blocked == nil || r.Blocked.Cause == nil || r.Blocked.Cause.CallID != "c1" {
		t.Fatalf("run record = %+v, want the cause", r.Blocked)
	}
}

// After a daemon restart, which a reexec is treated as, a scheduled run's
// record keeps both fields, a one-off run outside a schedule reads not
// measurable, and neither read emits anything.
func TestAFinishedRunReadAfterARestart(t *testing.T) {
	for _, scheduled := range []bool{true, false} {
		t.Run(fmt.Sprintf("scheduled %v", scheduled), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "marvel.bolt")
			b := newBlockedRun(t, finishedRun{harness: "claude", events: claudeEnd(t, true, "c1"), scheduled: scheduled})
			if err := b.store.OpenBolt(path); err != nil {
				t.Fatal(err)
			}
			b.mgr.ReapDead()
			b.streamCause()
			if err := b.store.CloseBolt(); err != nil {
				t.Fatal(err)
			}
			b.store = api.NewStore()
			if err := b.store.OpenBolt(path); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.store.CloseBolt() })
			b.ring = events.NewRing(64)
			b.mgr = NewManager(b.store, b.tmux)
			b.mgr.Events = b.ring
			if s := b.seat(); s.Blocked != nil {
				t.Fatalf("a restarted daemon holds %+v on the session", s.Blocked)
			}
			if scheduled {
				if r := b.record(); r.Blocked == nil || r.Blocked.Cause == nil || r.Blocked.Cause.CallID != "c1" || r.Blocked.Refusals == nil || len(*r.Blocked.Refusals) != 1 {
					t.Fatalf("run record = %+v, want the cause and the list", r.Blocked)
				}
			}
			b.mgr.ReapDead()
			if n := b.ring.Len(); n != 0 {
				t.Fatalf("events after the restart = %d, want none", n)
			}
		})
	}
}

// A result line that does not carry the list of denials says nothing of them,
// so the run is not measurable. A list that is empty does say.
func TestAResultWithoutItsDenialListIsNotMeasurable(t *testing.T) {
	for name, field := range map[string]string{
		"absent":  "",
		"null":    `,"permission_denials":null`,
		"renamed": `,"permission_denied":[{"tool_name":"Bash","tool_use_id":"c1"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			line := `{"type":"result","subtype":"success","is_error":true,"session_id":"run-1"` + field + "}\n"
			reaped(t, finishedRun{harness: "claude", events: parsed(t, claudecode.NewParser(claudecode.Config{}), line), scheduled: true}).wantNotMeasurable()
		})
	}
}

// A freehand line that is not read may have been a refusal, so a good result
// after it does not make the run measured.
func TestALostFreehandLineIsNotMeasurable(t *testing.T) {
	stream := freehandStream(t, "denial.stdout.jsonl")
	lines := strings.SplitAfter(stream, "\n")
	at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"tool_end"`) })
	if at < 0 {
		t.Fatal("the fixture has no tool_end line")
	}
	for name, lost := range map[string]string{
		"damaged":             lines[at][:len(lines[at])/2] + "\n",
		"over the line limit": `{"type": "tool_end", "name": "bash", "result": "` + strings.Repeat("x", rtevents.MaxLine) + `"}` + "\n",
		"unknown line type":   `{"type": "tool_done", "name": "bash", "result": "bash: blocked by hook: x"}` + "\n",
		"no tool name":        `{"type": "tool_end", "result": "bash: blocked by hook: x"}` + "\n",
		"null result":         `{"type": "tool_end", "name": "bash", "result": null}` + "\n",
		"call with no result": "",
		"overtaken call":      `{"type": "tool_start", "name": "bash", "args": {}}` + "\n" + lines[at],
		"no string result":    `{"type": "tool_end", "name": "bash", "result": {"text": "bash: blocked by hook: x"}}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			changed := slices.Clone(lines)
			changed[at] = lost
			got := parsed(t, freehand.NewParser(freehand.Config{}), strings.Join(changed, ""))
			reaped(t, finishedRun{harness: "freehand", events: got, scheduled: true}).wantNotMeasurable()
		})
	}
}

// The count and the list are the same end event's, so a second one replaces
// both.
func TestASecondEndEventReplacesTheCount(t *testing.T) {
	stream := append(claudeEnd(t, true, "c1"), claudeEnd(t, true)...)
	b := reaped(t, finishedRun{harness: "claude", events: stream, scheduled: true})
	r := b.record()
	if r.Blocked == nil || r.Blocked.Refusals == nil || len(*r.Blocked.Refusals) != 0 || r.PermissionDenials != 0 {
		t.Fatalf("run record = %d denials beside %+v, want none of either", r.PermissionDenials, r.Blocked)
	}
}

// Lines that cannot hold a refusal leave the run measured.
func TestFreehandDiagnosticLinesKeepTheRunMeasured(t *testing.T) {
	stream := freehandStream(t, "denial.stdout.jsonl")
	at := strings.LastIndex(stream, `{"type": "result"`)
	for _, kind := range []string{"context_edit", "transport_fallback"} {
		t.Run(kind, func(t *testing.T) {
			with := stream[:at] + `{"type": "` + kind + `"}` + "\n" + stream[at:]
			evs := parsed(t, freehand.NewParser(freehand.Config{}), with)
			reported := slices.ContainsFunc(evs, func(e rtevents.Event) bool {
				d, ok := e.Data.(rtevents.ErrorData)
				return ok && strings.Contains(d.Message, kind)
			})
			if reported != (kind == "transport_fallback") {
				t.Errorf("reported = %v", reported)
			}
			b := reaped(t, finishedRun{harness: "freehand", events: evs, scheduled: true})
			if got := b.wantUnblockedButFed(); len(got) != 1 {
				t.Fatalf("refusals = %+v, want the guard's one", got)
			}
		})
	}
}
