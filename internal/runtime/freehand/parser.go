// Package freehand implements the marvel runtime adapter parse layer for
// freehand's --json stream. It translates the line-delimited JSON into the
// shared marvel event vocabulary, as mapping.md says, against the fixtures in
// testdata (freehand-ai 0.1.5).
package freehand

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/runtime/events"
)

// Harness is the value emitted in events.Event.Harness for streams parsed by
// this package.
const Harness = "freehand"

// statusDone is the one clean end. freehand reports `replied` for a successful
// resumed run, and marvel never resumes a freehand session, so it is not clean
// here; neither is a status this version does not know. Exit 0 is not success
// by itself: context_full and three stopped_* statuses exit 0 too.
const statusDone = "done"

// hookDenialPrefix starts the result of a command the pre_bash guard blocked.
// A command can print the same text at the start of its own output, so what
// this finds is a count and not evidence that the guard acted.
const hookDenialPrefix = "bash: blocked by hook: "

// bashExitZero is freehand's own last line of a bash command that ran and
// exited 0. It adds that line after it cuts the output.
var bashExitZero = regexp.MustCompile(`(^|\n)\[exit 0, [0-9]+(\.[0-9]+)?s\]$`)

// Config carries the marvel-side context every emitted event needs. Clock
// defaults to time.Now().UTC() when nil; override it for tests.
type Config struct {
	AgentID   string
	Workspace string
	Clock     func() time.Time
	// Home is the seat's private FREEHAND_HOME. Empty reads no meta.json.
	Home string
}

// Parser translates one freehand stream; construct a new one per session.
type Parser struct {
	cfg   Config
	seq   *events.SeqAssigner
	clock func() time.Time

	// sessionID and sessionPath come from the first session line.
	sessionID, sessionPath string
	// A tool line carries no call id, so calls are numbered and a result takes
	// the oldest open one.
	calls int
	open  []string
	// reported is the model_calls of the last meta.json reading emitted.
	reported int
	// denied lists the calls the guard blocked, in stream order.
	denied []events.PermissionDenial
	// lost says a line that could have held a refusal was not read.
	lost bool
	// started and ended are set by the session and result lines.
	started, ended bool
}

// NewParser constructs a parser with an internal SeqAssigner.
func NewParser(cfg Config) *Parser {
	clock := cfg.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &Parser{cfg: cfg, seq: events.NewSeqAssigner(), clock: clock}
}

// SessionPath is the session folder freehand named on its first session line,
// empty before that. The context level is in a file under it.
func (p *Parser) SessionPath() string { return p.sessionPath }

// Parse consumes line-delimited JSON from r until io.EOF or a read error. A run
// can end with no result line (a crash or a signal), so none is waited for and
// none is made up. A line that does not decode emits error{kind:"parse"} and
// parsing goes on. ctx cancellation is polled between lines.
func (p *Parser) Parse(ctx context.Context, r io.Reader, emit func(events.Event)) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, size, err := events.ReadLine(br)
		switch {
		case size > 0:
			p.lost = true
			emit(p.newEvent(events.KindError, events.ErrorData{
				Kind:    events.ErrKindParse,
				Message: events.LongLineMessage(line, size),
			}, nil))
		case len(line) > 0:
			p.handleLine(line, emit)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				p.finish(emit)
				return nil
			}
			// A stream that can no longer be read says no more of the run. A
			// cancelled context is marvel taking the seat down, which marks the
			// total when the seat is forgotten.
			if ctx.Err() == nil {
				p.finish(emit)
			}
			return fmt.Errorf("read stream: %w", err)
		}
	}
}

// finish takes the last reading, and says so when a run that started gave no
// result line.
func (p *Parser) finish(emit func(events.Event)) {
	p.readUsage(emit)
	if p.started && !p.ended {
		emit(p.newEvent(events.KindError, events.ErrorData{
			Kind:    events.ErrKindNoResult,
			Message: "the stream ended with no result line",
		}, nil))
	}
}

// streamLine holds the fields of the lines that make events. status is left
// out: it is a number on a retry line and a string on a result line.
type streamLine struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Path    string          `json:"path"`
	Resumed bool            `json:"resumed"`
	Delta   string          `json:"delta"`
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args"`
	Result  json.RawMessage `json:"result"`
}

// Usage is decoded on its own, so a field of another type there does not cost
// the end of the run.
type resultLine struct {
	Status  string          `json:"status"`
	Summary string          `json:"summary"`
	Usage   json.RawMessage `json:"usage"`
}

type resultUsage struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

func (p *Parser) handleLine(line []byte, emit func(events.Event)) {
	raw := make(json.RawMessage, len(line))
	copy(raw, line)

	var l streamLine
	if err := json.Unmarshal(raw, &l); err != nil {
		p.lost = true
		emit(p.parseError(err, raw))
		return
	}
	switch l.Type {
	case "session":
		if p.sessionID == "" {
			p.sessionID, p.sessionPath = l.ID, l.Path
		}
		p.started = true
		emit(p.newEvent(events.KindSessionStarted, events.SessionStartedData{Resumed: l.Resumed}, nil))
	case "model_call":
		// No line marks the end of a turn. A new request means the one before
		// it is done, so its reading is taken here.
		p.readUsage(emit)
		emit(p.newEvent(events.KindTurnStarted, events.TurnData{}, nil))
	case "text":
		emit(p.newEvent(events.KindMessageDelta, events.MessageData{
			Role: "assistant",
			Text: events.TruncateString(l.Delta, events.MaxSummaryBytes),
		}, nil))
	case "tool_start":
		p.calls++
		id := strconv.Itoa(p.calls)
		// freehand runs one tool at a time, so a call still open here never
		// got its result, and what it said was not read.
		if len(p.open) > 0 {
			p.lost = true
		}
		p.open = append(p.open[:0], id)
		emit(p.newEvent(events.KindToolCall, events.ToolCallData{Tool: l.Name, CallID: id, Input: bounded(l.Args)}, nil))
	case "tool_end":
		var id string
		if len(p.open) > 0 {
			id, p.open = p.open[0], p.open[1:]
		}
		// A result that is not a string leaves text empty. A null one decodes
		// with no error and leaves result nil.
		var result *string
		var text string
		err := json.Unmarshal(l.Result, &result)
		if err == nil && result != nil {
			text = *result
		}
		if l.Name == "" || (l.Name == "bash" && (err != nil || result == nil)) {
			p.lost = true
		}
		// The guard is a pre_bash hook, so only a bash result is a denial.
		denied := l.Name == "bash" && strings.HasPrefix(text, hookDenialPrefix)
		if denied {
			p.denied = append(p.denied, events.PermissionDenial{Tool: l.Name, CallID: id})
		}
		// A bash command that failed, was killed or never ran has no exit 0
		// line. Another tool's result says nothing, so it is not a failure.
		ok := l.Name != "bash" || bashExitZero.MatchString(text)
		emit(p.newEvent(events.KindToolResult, events.ToolResultData{
			CallID: id,
			OK:     ok && !denied,
			Output: bounded(l.Result),
		}, nil))
	case "result":
		p.handleResult(raw, emit)
	case "retry", "compaction_start", "compaction", "compaction_failed", "context_edit":
		// Diagnostics of the run, with no event of their own. None carries a
		// tool result.
	case "transport_fallback":
		// Reported, so that a run whose transport fell back shows it. It
		// carries no tool result, so the run's refusals stay read.
		emit(p.newEvent(events.KindError, events.ErrorData{
			Kind:    events.ErrKindUnmapped,
			Message: fmt.Sprintf("freehand line type with no event of its own: %q", l.Type),
		}, raw))
	case "reasoning":
		// From freehand's source, not from a fixture: an ordinary event that
		// may come often. Dropped, as goose's thinking is, since a warning for
		// each would push real events out of the ring.
	default:
		// It may be a result line under a new name.
		p.lost = true
		emit(p.newEvent(events.KindError, events.ErrorData{
			Kind:    events.ErrKindUnmapped,
			Message: fmt.Sprintf("unknown freehand line type: %q", l.Type),
		}, raw))
	}
}

// handleResult maps freehand's last line to session.ended. The reason is its
// status. The stream carries no exit status, so the exit code here says only
// whether the run was clean. The totals are the session's, which for a session
// that is never resumed are the run's.
func (p *Parser) handleResult(raw json.RawMessage, emit func(events.Event)) {
	var res resultLine
	if err := json.Unmarshal(raw, &res); err != nil {
		emit(p.parseError(err, raw))
		return
	}
	var usage resultUsage
	if len(res.Usage) > 0 {
		if err := json.Unmarshal(res.Usage, &usage); err != nil {
			emit(p.parseError(err, raw))
			usage = resultUsage{}
		}
	}
	// The text lines are pieces of a reply, and a run record keeps the last
	// message, so a done run says the whole reply once.
	if res.Status == statusDone && res.Summary != "" {
		emit(p.newEvent(events.KindMessageCompleted, events.MessageData{
			Role: "assistant",
			Text: events.TruncateString(res.Summary, events.MaxSummaryBytes),
		}, nil))
	}
	p.ended = true
	// The reading goes first, so session.ended is the last event.
	p.readUsage(emit)
	data := events.SessionEndedData{
		Reason:       res.Status,
		Usage:        events.Usage{In: usage.InputTokens, Out: usage.OutputTokens},
		RefusalsRead: !p.lost && len(p.open) == 0,
	}
	// A denial does not make a done run unclean, as with goose.
	if res.Status != statusDone {
		data.ExitCode = 1
	}
	if len(p.denied) > 0 {
		data.Metering = &events.Metering{PermissionDenials: append([]events.PermissionDenial(nil), p.denied...)}
	}
	// freehand writes 0 for a model it has no price for: unknown, not free.
	if cost := usage.CostUSD; cost != 0 {
		data.Usage.Cost = &cost
	}
	emit(p.newEvent(events.KindSessionEnded, data, nil))
}

// readUsage emits turn.completed with the level and running totals meta.json
// holds, once for each new count of model calls.
func (p *Parser) readUsage(emit func(events.Event)) {
	m, ok := readMeta(p.cfg.Home, p.sessionPath)
	if !ok || m.Level <= 0 || m.ModelCalls == p.reported {
		return
	}
	p.reported = m.ModelCalls
	req := &events.RequestUsage{
		// input_tokens already holds the cached ones.
		Layout:          events.LayoutSubsumptive,
		In:              m.InputTokens,
		Out:             m.OutputTokens,
		CacheReadIn:     m.CachedTokens,
		CacheCreationIn: m.CacheWriteTokens,
		Level:           m.Level,
	}
	if m.CostKnown {
		cost := m.CostUSD
		req.Cost = &cost
	}
	emit(p.newEvent(events.KindTurnCompleted, events.TurnData{Request: req}, nil))
}

func (p *Parser) parseError(err error, raw json.RawMessage) events.Event {
	return p.newEvent(events.KindError, events.ErrorData{
		Kind:    events.ErrKindParse,
		Message: fmt.Sprintf("malformed line: %v", err),
	}, raw)
}

// bounded renders a raw JSON value as a summary: the decoded value when it is
// small enough, otherwise truncated bytes.
func bounded(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) <= events.MaxSummaryBytes {
		var v any
		if err := json.Unmarshal(raw, &v); err == nil {
			return v
		}
	}
	return events.TruncateString(string(raw), events.MaxSummaryBytes)
}

// newEvent stamps an event. An error event is held to the summary limit: its
// message is cut, and a raw line that is over the limit, or is not JSON, is
// dropped.
func (p *Parser) newEvent(kind events.Kind, data any, raw json.RawMessage) events.Event {
	if e, ok := data.(events.ErrorData); ok {
		e.Message = events.TruncateString(e.Message, events.MaxSummaryBytes)
		data = e
		if len(raw) > events.MaxSummaryBytes || !json.Valid(raw) {
			raw = nil
		}
	}
	return events.Event{
		SchemaVersion:    events.SchemaVersion,
		Event:            kind,
		Seq:              p.seq.Next(),
		TS:               p.clock(),
		AgentID:          p.cfg.AgentID,
		Workspace:        p.cfg.Workspace,
		Harness:          Harness,
		HarnessSessionID: p.sessionID,
		Data:             data,
		Raw:              raw,
	}
}
