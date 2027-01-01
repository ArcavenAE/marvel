package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
)

// The failover evaluator in the daemon (I-1076 FO4, aae-orc-s4gir; design
// docs/design/account-failover-policy.md sections 2.2, 4 and 4.1). It calls
// api.EvaluateFailover for each enabled policy, keeps the decision, logs each
// change and says when a proposal starts and ends. It moves nothing, in either
// mode: there is no executor, and nothing here writes to the store.

const (
	// failoverRecentKept is how many decisions describe failover gives.
	failoverRecentKept = 20
	// failoverRepeatAfter is how old the last decision line may get before an
	// unchanged decision is written again. A longer gap in the log is time the
	// policy was not evaluated: the daemon down or the cluster suspended.
	failoverRepeatAfter = time.Hour
	// failoverOwedMax is how many unwritten lines one log may owe. Past it the
	// oldest are dropped, and the daemon log says how many.
	failoverOwedMax = 1000
	// failoverClockStep is how far back a time must be to count as the clock set
	// back. Two overlapping evaluations take their times before the lock, so a
	// smaller step is only their order.
	failoverClockStep = time.Minute
	// failoverStuckAfter is how long a no-target hold with an unread metered
	// target lasts before it is said. Twice ReadingMaxAge, so one late
	// reading does not raise it.
	failoverStuckAfter = 30 * time.Minute
	// The proposal log's two events.
	failoverProposalEntered = "entered"
	failoverProposalLeft    = "left"

	failoverDecisionsFile = "decisions.jsonl"
	failoverProposalsFile = "proposals.jsonl"
)

// failoverPolicyState is what the evaluator remembers of one policy.
type failoverPolicyState struct {
	// policy names the logs, for the writer that runs outside the lock.
	policy api.Failover
	// writing says one goroutine is writing this policy's owed lines.
	writing    bool
	evaluation *api.FailoverEvaluation
	// recent is the newest failoverRecentKept changes in the decision log,
	// oldest first; an hourly repeat is not one.
	recent []api.FailoverRecord
	// lastAt is the time of the last decision line, repeat or change.
	lastAt time.Time
	// proposal is the open proposal, nil when there is none.
	proposal *api.FailoverRecord
	// saidAt is when the open proposal was last put on the event ring.
	saidAt time.Time
	// stuckSince is when the current stretch of no-target with an unread
	// target began, zero outside one; stuckSaid is that it has been said.
	// Neither is kept across a restart.
	stuckSince time.Time
	stuckSaid  bool
	// owed is each log's lines not yet written, oldest first.
	owed map[string][]api.FailoverRecord
	// dropped counts each log's owed lines given up since it last caught up.
	dropped map[string]int
	// unread says the logs have not been read back yet. Nothing is written to
	// them until they are.
	unread bool
	// first is what was decided first while unread, firstProposes whether it
	// was a proposal, and latest the time decided last while unread.
	first         *api.FailoverRecord
	firstProposes bool
	latest        time.Time
}

// decidedUnread notes a decision made while the logs have not been read.
func (st *failoverPolicyState) decidedUnread(r api.FailoverRecord, proposes bool) {
	if !st.unread {
		return
	}
	if st.first == nil {
		st.first, st.firstProposes = &r, proposes
	}
	st.latest = r.At
}

// owedLines is how many lines the policy's logs are behind.
func (st *failoverPolicyState) owedLines() int {
	n := 0
	for _, lines := range st.owed {
		n += len(lines)
	}
	return n
}

// sameFailoverDecision reports whether b says nothing a does not: a new
// percentage or age alone is no change.
func sameFailoverDecision(a, b api.FailoverRecord) bool {
	return a.Decision == b.Decision && a.Detail == b.Detail && a.From == b.From && a.To == b.To && a.On == b.On && a.Mode == b.Mode
}

// failoverEvaluator holds the per-policy state. dir is the root of the logs,
// failover/ under the marvel home; empty keeps everything in memory.
type failoverEvaluator struct {
	mu       sync.Mutex
	dir      string
	policies map[string]*failoverPolicyState
	// closeLog closes a log after a write. Tests replace it to stand in for a
	// slow disk or a close that fails.
	closeLog func(*os.File) error
}

func newFailoverEvaluator(dir string) *failoverEvaluator {
	return &failoverEvaluator{dir: dir, policies: map[string]*failoverPolicyState{}, closeLog: (*os.File).Close}
}

// state returns a policy's state, reading its logs back on first sight so a
// restart repeats neither a line nor an event, and again at each later call
// until both have been read. The caller holds e.mu.
func (e *failoverEvaluator) state(p api.Failover) *failoverPolicyState {
	st, ok := e.policies[p.Key()]
	if !ok {
		st = &failoverPolicyState{owed: map[string][]api.FailoverRecord{}, dropped: map[string]int{}, unread: true}
		e.policies[p.Key()] = st
	} else if !slices.Equal(st.policy.Accounts, p.Accounts) {
		// A stretch is measured on one account list.
		st.stuckSince, st.stuckSaid = time.Time{}, false
	}
	st.policy = p
	if st.unread {
		e.load(p, st)
	}
	return st
}

// load puts what the logs hold ahead of what has been decided while they could
// not be read. A log that cannot be opened leaves the state as it was.
func (e *failoverEvaluator) load(p api.Failover, st *failoverPolicyState) {
	logged, err := e.read(p, failoverDecisionsFile)
	if err != nil {
		return
	}
	proposals, err := e.read(p, failoverProposalsFile)
	if err != nil {
		return
	}
	var recent []api.FailoverRecord
	for _, r := range slices.Concat(logged, st.recent) {
		if n := len(recent); n == 0 || !sameFailoverDecision(recent[n-1], r) {
			recent = append(recent, r)
		}
	}
	st.recent = recent[max(0, len(recent)-failoverRecentKept):]
	if n := len(logged); n > 0 {
		if st.lastAt.IsZero() {
			st.lastAt = logged[n-1].At
		}
		st.dropRepeat(logged[n-1])
	}
	if n := len(proposals); n > 0 && proposals[n-1].Event == failoverProposalEntered {
		st.adoptProposal(proposals[n-1])
	}
	st.unread = false
}

// dropRepeat takes back the first owed decision when it says what the last
// logged line still says: the hourly line was not yet due by the latest
// decision made while unread.
func (st *failoverPolicyState) dropRepeat(last api.FailoverRecord) {
	owed := st.owed[failoverDecisionsFile]
	if len(owed) == 0 || st.dropped[failoverDecisionsFile] > 0 || !sameFailoverDecision(last, owed[0]) {
		return
	}
	if st.latest.Sub(last.At) > failoverRepeatAfter || st.latest.Before(last.At.Add(-failoverClockStep)) {
		return
	}
	st.owed[failoverDecisionsFile] = owed[1:]
	if len(owed) == 1 {
		st.lastAt = last.At
	}
}

// adoptProposal takes up the proposal the log holds open. What was decided
// while unread did not know of it. If the first such decision was that same
// proposal, it went on: its second "entered" line is dropped. If not, it ended
// then, and that line goes ahead of everything owed since.
func (st *failoverPolicyState) adoptProposal(open api.FailoverRecord) {
	if st.first == nil {
		st.proposal, st.saidAt = &open, open.At
		return
	}
	owed := st.owed[failoverProposalsFile]
	left := *st.first
	if st.firstProposes && left.From == open.From && left.To == open.To {
		if len(owed) == 0 {
			st.proposal = &open
			return
		}
		if owed[0].At.Equal(left.At) {
			st.owed[failoverProposalsFile] = owed[1:]
			if len(owed) == 1 {
				st.proposal = &open
			}
			return
		}
		// The limit dropped the lines between, so it ended by the next one.
		left = owed[0]
	}
	left.Event = failoverProposalLeft
	st.owed[failoverProposalsFile] = append([]api.FailoverRecord{left}, owed...)
}

// path is a policy's log file, or "" with no directory. Workspace and policy
// names are checked at apply and at rehydrate (api.ValidateName), so neither
// can leave the directory.
func (e *failoverEvaluator) path(p api.Failover, file string) string {
	if e.dir == "" {
		return ""
	}
	return filepath.Join(e.dir, p.Workspace, p.Name, file)
}

// read gives a log's records, oldest first. A line that does not parse (a torn
// last write) is skipped. The error is a log that is there and cannot be opened.
func (e *failoverEvaluator) read(p api.Failover, file string) ([]api.FailoverRecord, error) {
	path := e.path(p, file)
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		log.Printf("warning: failover %s: read %s: %v", p.Key(), file, err)
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []api.FailoverRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r api.FailoverRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			out = append(out, r)
		}
	}
	if err := sc.Err(); err != nil {
		log.Printf("warning: failover %s: read %s: %v", p.Key(), file, err)
	}
	return out, nil
}

// record puts a line behind any its log still owes. drain writes it.
func (e *failoverEvaluator) record(st *failoverPolicyState, file string, r api.FailoverRecord) {
	st.owed[file] = append(st.owed[file], r)
	if n := len(st.owed[file]) - failoverOwedMax; n > 0 {
		// The proposal log alternates, so its lines go in pairs: what is owed
		// still starts with the same kind of line.
		if file == failoverProposalsFile {
			n += n % 2
		}
		// The line being written stays at the head until its write returns.
		keep := 0
		if st.writing {
			keep = 1
		}
		st.owed[file] = slices.Delete(st.owed[file], keep, keep+n)
		st.dropped[file] += n
		log.Printf("warning: failover %s: %s owes its limit of %d lines; dropped %d older lines so far",
			st.policy.Key(), file, failoverOwedMax, st.dropped[file])
	}
}

// drain writes what every policy's logs are owed. The caller must not hold
// e.mu: a slow disk then holds up only the goroutine writing to it.
func (e *failoverEvaluator) drain() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, st := range slices.Collect(maps.Values(e.policies)) {
		e.flush(st)
	}
}

// flush writes each log's owed lines in order, one writer to a policy at a
// time; lines owed meanwhile are written by that writer too. A write that fails
// is said in the daemon log; that line and those after it in the same log wait
// for the next evaluation. The caller holds e.mu, which is released around each
// write.
func (e *failoverEvaluator) flush(st *failoverPolicyState) {
	if st.unread || st.writing {
		return
	}
	st.writing = true
	defer func() { st.writing = false }()
	files := []string{failoverDecisionsFile, failoverProposalsFile}
	failed := map[string]bool{}
	for {
		i := slices.IndexFunc(files, func(f string) bool { return !failed[f] && len(st.owed[f]) > 0 })
		if i < 0 {
			return
		}
		file, p := files[i], st.policy
		line := st.owed[file][0]
		e.mu.Unlock()
		err := e.append(p, file, line)
		e.mu.Lock()
		if err != nil {
			log.Printf("warning: failover %s: append to %s: %v", p.Key(), file, err)
			failed[file] = true
			continue
		}
		st.owed[file] = st.owed[file][1:]
		if n := st.dropped[file]; n > 0 && len(st.owed[file]) == 0 {
			log.Printf("warning: failover %s: %s is written again; %d older lines were dropped and are not in it", p.Key(), file, n)
			st.dropped[file] = 0
		}
	}
}

// append adds one line to a log. A log that does not end in a newline (a write
// cut short) gets one first, so the record keeps a line of its own. A close that
// fails after a whole write is only said: the line is in the file, and writing it
// again would repeat it.
func (e *failoverEvaluator) append(p api.Failover, file string, r api.FailoverRecord) error {
	path := e.path(p, file)
	if path == "" {
		return nil
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), paths.ModeDir); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	werr := func() error {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if n := info.Size(); n > 0 {
			last := make([]byte, 1)
			if _, err := f.ReadAt(last, n-1); err != nil {
				return err
			}
			if last[0] != '\n' {
				line = append([]byte{'\n'}, line...)
			}
		}
		_, err = f.Write(append(line, '\n'))
		return err
	}()
	cerr := e.closeLog(f)
	if werr != nil {
		return errors.Join(werr, cerr)
	}
	if cerr != nil {
		log.Printf("warning: failover %s: close %s after writing it: %v", p.Key(), file, cerr)
	}
	return nil
}

// failoverMessage is a proposal event's sentence.
func failoverMessage(p api.Failover, r api.FailoverRecord) string {
	pct := ""
	if r.Percent != nil {
		pct = fmt.Sprintf(", reading %.0f%% of %s", *r.Percent, p.Window)
	}
	return fmt.Sprintf("failover policy %s: %s from %s to %s%s; nothing has moved", p.Key(), r.Decision, r.From, r.To, pct)
}

// endProposal closes an open proposal because the decision is now reason.
func (e *failoverEvaluator) endProposal(em events.Emitter, p api.Failover, st *failoverPolicyState, r api.FailoverRecord) {
	was := *st.proposal
	r.Event = failoverProposalLeft
	e.record(st, failoverProposalsFile, r)
	st.proposal, st.saidAt = nil, time.Time{}
	em.Emit(events.Event{
		Kind: events.KindFailoverProposalEnded, Severity: events.SeverityInfo,
		Workspace: p.Workspace, Team: p.Team, Reason: r.Decision,
		Message: fmt.Sprintf("failover policy %s: the proposal from %s to %s ended; the decision is now %s", p.Key(), was.From, was.To, r.Decision),
	})
}

// keep adds a line to the decision log, and a change to what describe gives.
func (e *failoverEvaluator) keep(st *failoverPolicyState, r api.FailoverRecord) {
	e.record(st, failoverDecisionsFile, r)
	st.lastAt = r.At
	if n := len(st.recent); n == 0 || !sameFailoverDecision(st.recent[n-1], r) {
		st.recent = append(st.recent, r)
		st.recent = st.recent[max(0, len(st.recent)-failoverRecentKept):]
	}
}

// observe takes one decision of an enabled policy: it keeps it, logs a change
// or an hour without a line (or a clock set back past the last line), and says a proposal once on entering it and again once per cooldown.
func (e *failoverEvaluator) observe(em events.Emitter, p api.Failover, on string, dec api.FailoverDecision, now time.Time) {
	st := e.state(p)
	rec := api.FailoverRecord{
		At: now, Decision: dec.String(), Detail: dec.Detail, Mode: p.Mode, On: on,
		From: dec.From, To: dec.To, Percent: dec.Percent, ReadAt: dec.ReadAt, ResetsAt: dec.ResetsAt,
	}
	st.decidedUnread(rec, dec.Kind == api.DecisionPropose)
	if n := len(st.recent); n == 0 || !sameFailoverDecision(st.recent[n-1], rec) || now.Sub(st.lastAt) > failoverRepeatAfter || now.Before(st.lastAt.Add(-failoverClockStep)) {
		e.keep(st, rec)
	}

	if st.proposal != nil && (dec.Kind != api.DecisionPropose || st.proposal.From != dec.From || st.proposal.To != dec.To) {
		e.endProposal(em, p, st, rec)
	}
	if dec.Kind == api.DecisionPropose {
		entering := st.proposal == nil
		if entering {
			entered := rec
			entered.Event = failoverProposalEntered
			e.record(st, failoverProposalsFile, entered)
			st.proposal = &entered
		}
		if entering || now.Sub(st.saidAt) >= p.Cooldown {
			st.saidAt = now
			kind := events.KindFailoverProposed
			if dec.Reason == "failback" {
				kind = events.KindFailbackProposed
			}
			em.Emit(events.Event{
				Kind: kind, Severity: events.SeverityWarning,
				Workspace: p.Workspace, Team: p.Team, Reason: rec.Decision,
				Message: failoverMessage(p, rec),
			})
		}
	}

	e.stuck(em, p, st, rec, dec, now)

	ev := &api.FailoverEvaluation{
		At: now, Decision: rec.Decision, Detail: rec.Detail, On: on, From: rec.From, To: rec.To,
		Percent: rec.Percent, ReadAt: rec.ReadAt, ResetsAt: rec.ResetsAt,
	}
	if st.proposal != nil {
		ev.ProposedSince = st.proposal.At
	}
	st.evaluation = ev
}

// stuck says once per stretch that a policy has wanted to move for
// failoverStuckAfter and could not read a target. A stale or missing reading
// of the current account says nothing about the targets, so it leaves the
// stretch as it was; any other evaluation without an unread target ends it.
func (e *failoverEvaluator) stuck(em events.Emitter, p api.Failover, st *failoverPolicyState, r api.FailoverRecord, dec api.FailoverDecision, now time.Time) {
	if dec.Kind == api.DecisionHold && (dec.Reason == "stale" || dec.Reason == "no-reading") {
		return
	}
	if len(dec.Unread) == 0 {
		st.stuckSince, st.stuckSaid = time.Time{}, false
		return
	}
	if st.stuckSince.IsZero() || now.Before(st.stuckSince) {
		st.stuckSince = now
	}
	if st.stuckSaid || now.Sub(st.stuckSince) < failoverStuckAfter {
		return
	}
	st.stuckSaid = true
	em.Emit(events.Event{
		Kind: events.KindFailoverNoTargetStuck, Severity: events.SeverityWarning,
		Workspace: p.Workspace, Team: p.Team, Reason: r.Decision,
		Message: fmt.Sprintf("failover policy %s: no target from %s since %s (%s); nothing has moved",
			p.Key(), r.On, st.stuckSince.UTC().Format(time.RFC3339), r.Detail),
	})
}

// disabled drops a disabled policy's evaluation, records once that it was
// disabled and ends its open proposal. A disabled policy is not evaluated.
func (e *failoverEvaluator) disabled(em events.Emitter, p api.Failover, now time.Time) {
	st := e.state(p)
	st.evaluation = nil
	st.stuckSince, st.stuckSaid = time.Time{}, false
	rec := api.FailoverRecord{At: now, Decision: api.DecisionDisabled, Mode: p.Mode}
	st.decidedUnread(rec, false)
	if n := len(st.recent); n > 0 && st.recent[n-1].Decision != api.DecisionDisabled {
		e.keep(st, rec)
	}
	if st.proposal != nil {
		e.endProposal(em, p, st, rec)
	}
}

// evaluateFailovers judges every stored policy and then lets the executor
// step. Only the daemon's own loop calls it: a step asks and shifts seats, and
// shutdown waits for the loop, not for a connection's handler.
func (d *Daemon) evaluateFailovers(now time.Time) {
	d.judgeFailovers(now)
	// With no policy too, to end what a stopped daemon left.
	if d.failoverRun != nil && d.failoverEval != nil {
		d.failoverRun.tick(d.failoverProposals(), now)
	}
}

// judgeFailovers runs one evaluation of every stored policy, then writes the
// lines it owes. It reads the store and the readings and writes to neither.
func (d *Daemon) judgeFailovers(now time.Time) {
	e := d.failoverEval
	if e == nil {
		return
	}
	// Deferred calls run last first, so the lock is released before drain.
	defer e.drain()
	e.mu.Lock()
	defer e.mu.Unlock()
	policies := d.store.ListFailovers()
	if len(policies) == 0 {
		return
	}
	accounts := map[string]api.Account{}
	for _, a := range d.store.ListAccounts() {
		accounts[a.Name] = a
	}
	for _, p := range policies {
		if !p.Enabled {
			e.disabled(d.events, p, now)
			continue
		}
		st := d.store.FailoverStateFor(p)
		on := st.Current
		if on == "" && len(p.Accounts) > 0 {
			on = p.Accounts[0]
		}
		e.observe(d.events, p, on, api.EvaluateFailover(p, accounts, d.accounts, st, now), now)
	}
}

// failoverListed reports whether an enabled policy lists an account with this
// key, so a new reading of it is worth an evaluation now.
func (d *Daemon) failoverListed(key api.AccountKey) bool {
	policies := d.store.ListFailovers()
	if len(policies) == 0 {
		return false
	}
	for _, a := range d.store.ListAccounts() {
		if a.AccountKey() != key {
			continue
		}
		for _, p := range policies {
			if p.Enabled && slices.Contains(p.Accounts, a.Name) {
				return true
			}
		}
	}
	return false
}

// failoverViews is the stored policies with what the last evaluation said.
func (d *Daemon) failoverViews() []api.FailoverView {
	views := d.store.ListFailoverViews()
	e := d.failoverEval
	if e == nil {
		return views
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range views {
		st, ok := e.policies[views[i].Key()]
		if !ok {
			continue
		}
		views[i].OwedLines = st.owedLines()
		if st.evaluation != nil && views[i].Enabled {
			ev := *st.evaluation
			views[i].Evaluation = &ev
		}
	}
	return views
}

// failoverDescription is describe failover: the policy as get failovers has it
// and the last decisions from its log, oldest first.
type failoverDescription struct {
	api.FailoverView
	Recent []api.FailoverRecord `json:"recent_decisions"`
}

// describeFailover takes "workspace/name".
func (d *Daemon) describeFailover(key string) (failoverDescription, error) {
	for _, v := range d.failoverViews() {
		if v.Key() != key {
			continue
		}
		out := failoverDescription{FailoverView: v, Recent: []api.FailoverRecord{}}
		if e := d.failoverEval; e != nil {
			e.mu.Lock()
			defer e.mu.Unlock()
			out.Recent = append(out.Recent, e.state(v.Failover).recent...)
		}
		return out, nil
	}
	return failoverDescription{}, fmt.Errorf("no failover policy %q; write workspace/name", key)
}
