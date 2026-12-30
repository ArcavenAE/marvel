package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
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
	// The proposal log's two events.
	failoverProposalEntered = "entered"
	failoverProposalLeft    = "left"

	failoverDecisionsFile = "decisions.jsonl"
	failoverProposalsFile = "proposals.jsonl"
)

// failoverPolicyState is what the evaluator remembers of one policy.
type failoverPolicyState struct {
	evaluation *api.FailoverEvaluation
	// recent is the newest failoverRecentKept lines of the decision log, oldest
	// first.
	recent []api.FailoverRecord
	// proposal is the open proposal, nil when there is none.
	proposal *api.FailoverRecord
	// saidAt is when the open proposal was last put on the event ring.
	saidAt time.Time
}

// failoverEvaluator holds the per-policy state. dir is the root of the logs,
// failover/ under the marvel home; empty keeps everything in memory.
type failoverEvaluator struct {
	mu       sync.Mutex
	dir      string
	policies map[string]*failoverPolicyState
}

func newFailoverEvaluator(dir string) *failoverEvaluator {
	return &failoverEvaluator{dir: dir, policies: map[string]*failoverPolicyState{}}
}

// state returns a policy's state, reading its logs back on first sight so a
// restart repeats neither a line nor an event. The caller holds e.mu.
func (e *failoverEvaluator) state(p api.Failover) *failoverPolicyState {
	if st, ok := e.policies[p.Key()]; ok {
		return st
	}
	st := &failoverPolicyState{recent: e.read(p, failoverDecisionsFile)}
	st.recent = st.recent[max(0, len(st.recent)-failoverRecentKept):]
	if lines := e.read(p, failoverProposalsFile); len(lines) > 0 {
		if last := lines[len(lines)-1]; last.Event == failoverProposalEntered {
			st.proposal, st.saidAt = &last, last.At
		}
	}
	e.policies[p.Key()] = st
	return st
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
// last write) is skipped.
func (e *failoverEvaluator) read(p api.Failover, file string) []api.FailoverRecord {
	path := e.path(p, file)
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("warning: failover %s: read %s: %v", p.Key(), file, err)
		}
		return nil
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
	return out
}

// append adds one line to a log. A write that fails is said in the daemon log;
// the decision stays in memory.
func (e *failoverEvaluator) append(p api.Failover, file string, r api.FailoverRecord) {
	path := e.path(p, file)
	if path == "" {
		return
	}
	err := func() error {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), paths.ModeDir); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, werr := f.Write(append(line, '\n'))
		return errors.Join(werr, f.Close())
	}()
	if err != nil {
		log.Printf("warning: failover %s: append to %s: %v", p.Key(), file, err)
	}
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
	e.append(p, failoverProposalsFile, r)
	st.proposal, st.saidAt = nil, time.Time{}
	em.Emit(events.Event{
		Kind: events.KindFailoverProposalEnded, Severity: events.SeverityInfo,
		Workspace: p.Workspace, Team: p.Team, Reason: r.Decision,
		Message: fmt.Sprintf("failover policy %s: the proposal from %s to %s ended; the decision is now %s", p.Key(), was.From, was.To, r.Decision),
	})
}

// observe takes one decision of an enabled policy: it keeps it, logs a change,
// and says a proposal once on entering it and again once per cooldown.
func (e *failoverEvaluator) observe(em events.Emitter, p api.Failover, on string, dec api.FailoverDecision, now time.Time) {
	st := e.state(p)
	rec := api.FailoverRecord{
		At: now, Decision: dec.String(), Detail: dec.Detail, Mode: p.Mode, On: on,
		From: dec.From, To: dec.To, Percent: dec.Percent, ReadAt: dec.ReadAt, ResetsAt: dec.ResetsAt,
	}
	same := func(o api.FailoverRecord) bool {
		return o.Decision == rec.Decision && o.From == rec.From && o.To == rec.To && o.On == rec.On && o.Mode == rec.Mode
	}
	if n := len(st.recent); n == 0 || !same(st.recent[n-1]) {
		e.append(p, failoverDecisionsFile, rec)
		st.recent = append(st.recent, rec)
		st.recent = st.recent[max(0, len(st.recent)-failoverRecentKept):]
	}

	if st.proposal != nil && (dec.Kind != api.DecisionPropose || st.proposal.From != dec.From || st.proposal.To != dec.To) {
		e.endProposal(em, p, st, rec)
	}
	if dec.Kind == api.DecisionPropose {
		entering := st.proposal == nil
		if entering {
			entered := rec
			entered.Event = failoverProposalEntered
			e.append(p, failoverProposalsFile, entered)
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

	ev := &api.FailoverEvaluation{
		At: now, Decision: rec.Decision, Detail: rec.Detail, On: on, From: rec.From, To: rec.To,
		Percent: rec.Percent, ReadAt: rec.ReadAt, ResetsAt: rec.ResetsAt,
	}
	if st.proposal != nil {
		ev.ProposedSince = st.proposal.At
	}
	st.evaluation = ev
}

// disabled drops a disabled policy's evaluation and ends its open proposal. A
// disabled policy is not evaluated and writes no decision.
func (e *failoverEvaluator) disabled(em events.Emitter, p api.Failover, now time.Time) {
	st := e.state(p)
	st.evaluation = nil
	if st.proposal != nil {
		e.endProposal(em, p, st, api.FailoverRecord{At: now, Decision: api.DecisionDisabled, Mode: p.Mode})
	}
}

// evaluateFailovers runs one evaluation of every stored policy. It reads the
// store and the readings and writes to neither.
func (d *Daemon) evaluateFailovers(now time.Time) {
	e := d.failoverEval
	if e == nil {
		return
	}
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
		if st, ok := e.policies[views[i].Key()]; ok && st.evaluation != nil && views[i].Enabled {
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
