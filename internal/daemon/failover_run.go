package daemon

import (
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// roleStepper is the team controller's role step (internal/team).
type roleStepper interface {
	AskRoleHandoffs(teamKey, role string) error
	RoleHandoffsOf(teamKey, role string) team.RoleHandoffs
	ShiftAskedRole(teamKey, role string) error
	DropRoleHandoffs(teamKey, role string) error
}

// failoverProposal is a policy's current proposal to fail over.
type failoverProposal struct {
	Policy   api.Failover
	From, To string
	Why      string
	ResetsAt time.Time
	// Reading is what the proposal was made on, for the before record.
	Reading *moveReading
}

// failoverShiftBound is how long a role's shift may take before the move is
// given up.
const failoverShiftBound = 15 * time.Minute

// failoverHandoffMargin is how long past the role's own handoff window a move
// waits for a handoff before it is given up.
const failoverHandoffMargin = 30 * time.Minute

// failoverRunner carries out moves, one role at a time. on is the host switch;
// off, it starts none and still ends what a stopped daemon left.
type failoverRunner struct {
	store  *api.Store
	teams  roleStepper
	events *events.Ring
	on     bool
	// dir is where the before and after records of a move are written.
	dir string

	mu sync.Mutex
	// mine are the records this runner began. Any other running record was
	// left by a daemon that stopped.
	mine map[string]bool
	// said is the last reason each policy's move was not started, so it is
	// reported once.
	said map[string]string
	// ending is why a move is being ended, kept until its fault is saved: the
	// stored record may still say running with nothing wrong.
	ending map[string]string
	// unshifted marks a role in hand whose shift never began, while the stored
	// record may still say it did.
	unshifted map[string]bool
}

func (r *failoverRunner) tick(proposals []failoverProposal, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mine == nil {
		r.mine = map[string]bool{}
	}
	for _, m := range r.store.ListFailoverMoves() {
		if m.State != api.FailoverMoveRunning {
			continue
		}
		if !r.mine[m.Key()] && m.Failing == "" {
			m.Failing = "the daemon stopped during the move"
		}
		if why, ok := r.ending[m.Key()]; ok {
			m.Failing = why
		}
		if r.unshifted[m.Key()] {
			m.ShiftedAt = time.Time{}
		}
		r.step(&m, now)
	}
	if !r.on {
		return
	}
	for _, p := range proposals {
		r.start(p, now)
	}
}

// start begins a move for a proposal the store allows. The store judges it, so
// a refusal starts nothing and says nothing: the proposal stands in the view.
func (r *failoverRunner) start(pr failoverProposal, now time.Time) {
	p := pr.Policy
	if !p.Enabled || p.Mode != api.FailoverModeEnabled || p.Action != api.FailoverActionRelogin || len(p.Roles) == 0 {
		return
	}
	tm, err := r.store.GetTeam(p.Workspace + "/" + p.Team)
	if err != nil {
		return
	}
	// One move at a time in a team.
	if slices.ContainsFunc(r.store.ListFailoverMoves(), func(m api.FailoverMove) bool {
		return m.State == api.FailoverMoveRunning && m.Workspace == p.Workspace && m.Team == p.Team
	}) {
		return
	}
	// Supervising roles go last, so the others have someone to report to.
	var first, last []string
	for _, name := range p.Roles {
		if slices.ContainsFunc(tm.Roles, func(x api.Role) bool { return x.Name == name && (api.IsSupervisorRole(x) || len(x.Supervises) > 0) }) {
			last = append(last, name)
		} else {
			first = append(first, name)
		}
	}
	p.Roles = append(first, last...)
	// What the store refuses stays unsaid here: the proposal stands in the view.
	if r.store.FailoverMoveRefusal(p, pr.From, pr.To) != nil {
		return
	}
	why := r.notReady(p, tm, pr.To)
	if why == "" {
		why = r.offFrom(p, pr.From)
	}
	if why != "" {
		r.notStarted(p, why)
		return
	}
	delete(r.said, p.Key())
	m := api.FailoverMove{
		Workspace: p.Workspace, Policy: p.Name, From: pr.From, To: pr.To, Why: pr.Why,
		State: api.FailoverMoveRunning, StartedAt: now, ResetAt: pr.ResetsAt,
	}
	if err := r.store.BeginFailoverMove(p, &m); err != nil {
		log.Printf("failover: %s: the move was not started: %v", p.Key(), err)
		return
	}
	r.mine[m.Key()] = true
	m.Team, m.Roles, m.Direction = p.Team, p.Roles, api.FailoverDirectionFailover
	// The before record is on disk before any seat is asked.
	if err := r.writeRecord(&m, "before", pr.Reading); err != nil {
		r.fail(&m, "the before record could not be written: "+err.Error())
		return
	}
	r.emit(events.KindFailoverStarted, m, "", fmt.Sprintf("moving %s from %s to %s: %s", strings.Join(m.Roles, ", "), m.From, m.To, m.Why))
	r.step(&m, now)
}

// home is the login directory the account declares, or "".
func (r *failoverRunner) home(account string) string {
	for _, a := range r.store.ListAccounts() {
		if a.Name == account && a.Env["CLAUDE_CONFIG_DIR"] != "" {
			return filepath.Clean(a.Env["CLAUDE_CONFIG_DIR"])
		}
	}
	return ""
}

// notReady is why a role of the scope could not be moved to the account, or "".
// It is asked before any seat is, so a move does not fault part way on it.
func (r *failoverRunner) notReady(p api.Failover, tm api.Team, to string) string {
	if r.home(to) == "" {
		return "account " + to + " declares no login, so a move onto it could not be confirmed"
	}
	for _, name := range p.Roles {
		i := slices.IndexFunc(tm.Roles, func(x api.Role) bool { return x.Name == name })
		if i < 0 || tm.Roles[i].Shift == nil || tm.Roles[i].Shift.Handoff == "" {
			return "role " + name + " declares no handoff"
		}
		if !slices.ContainsFunc(r.store.ListSessionsByTeamRole(p.Workspace, p.Team, name), func(s api.Session) bool {
			_, retiring := tm.Retiring[s.Key()]
			return !retiring && s.State.CountsAsAlive()
		}) {
			return "role " + name + " has no live seat"
		}
	}
	return ""
}

// blocked waits for another shift or replacement of the team to end, and
// reports whether the step has to wait. Past the bound the move is a fault.
func (r *failoverRunner) blocked(m *api.FailoverMove, key string, now time.Time) bool {
	tm, err := r.store.GetTeam(key)
	if err != nil {
		return false
	}
	_, standing := team.ReplacementRefusal(&tm)
	if tm.Shift.Phase == api.ShiftNone && !standing {
		if !m.BlockedSince.IsZero() {
			m.BlockedSince = time.Time{}
			r.save(m)
		}
		return false
	}
	switch {
	case m.BlockedSince.IsZero():
		m.BlockedSince = now
		r.save(m)
	case now.Sub(m.BlockedSince) > failoverShiftBound:
		r.fail(m, "another shift or replacement in the team did not end in "+failoverShiftBound.String())
	}
	return true
}

// handoffBound is how long the move waits for the role's handoffs.
func (r *failoverRunner) handoffBound(key, role string) time.Duration {
	var policy *api.ShiftPolicy
	if tm, err := r.store.GetTeam(key); err == nil {
		for _, x := range tm.Roles {
			if x.Name == role {
				policy = x.Shift
			}
		}
	}
	window := api.DefaultShiftHandoffWindow
	if policy != nil && policy.HandoffWindow > 0 {
		window = policy.HandoffWindow
	}
	return window + failoverHandoffMargin
}

// wayBack is what a person runs after a move that ended part way, or "". The
// roles to shift are those moved or being replaced, and every role when the
// move began off the primary, since clear takes that away from them too. A
// fault off the primary needs them even when no role has moved: clear leaves
// the seats on a login the next move does not start from.
func (r *failoverRunner) wayBack(m *api.FailoverMove, fault bool) string {
	var back []string
	for _, name := range m.Roles {
		if slices.Contains(m.Moved, name) || (name == m.Step && !m.ShiftedAt.IsZero()) {
			back = append(back, name)
		}
	}
	off := slices.ContainsFunc(r.store.ListFailovers(), func(p api.Failover) bool {
		return p.Workspace == m.Workspace && p.Name == m.Policy && len(p.Accounts) > 0 && m.From != p.Accounts[0]
	})
	if off && (fault || len(back) > 0) {
		back = m.Roles
	}
	// A team that is gone has no role to shift.
	if _, err := r.store.GetTeam(m.Workspace + "/" + m.Team); err != nil || len(back) == 0 {
		return ""
	}
	shifts := make([]string, len(back))
	for i, name := range back {
		shifts[i] = fmt.Sprintf("marvel shift %s/%s --role %s", m.Workspace, m.Team, name)
	}
	run := "run"
	if r.shiftRuns(m) {
		run = shiftFirst + ", then run"
	}
	return fmt.Sprintf("; to go back, %s marvel failover clear %s/%s, then these one at a time, each after the last has finished: %s; %s", run, m.Workspace, m.Policy, strings.Join(shifts, ", "), api.ManualShiftCost)
}

// shiftFirst comes before clear while a shift runs: its later seats would
// start on the account clear gives back.
const shiftFirst = "wait until the team's shift or seat replacement has ended"

func (r *failoverRunner) shiftRuns(m *api.FailoverMove) bool {
	tm, err := r.store.GetTeam(m.Workspace + "/" + m.Team)
	if err != nil {
		return false
	}
	_, standing := team.ReplacementRefusal(&tm)
	return standing || tm.Shift.Phase != api.ShiftNone
}

// offFrom is why a live seat of the scope is not shown to be on from, or "".
// An apply that changes the primary leaves from naming an account the seats
// are not on, which the store cannot see.
func (r *failoverRunner) offFrom(p api.Failover, from string) string {
	home := ""
	for _, a := range r.store.ListAccounts() {
		if a.Name == from {
			home = a.Env["CLAUDE_CONFIG_DIR"]
		}
	}
	for _, role := range p.Roles {
		for _, s := range r.store.ListSessionsByTeamRole(p.Workspace, p.Team, role) {
			switch {
			case !s.State.CountsAsAlive() || s.State == api.SessionPending:
			case s.HomePath == "":
				return fmt.Sprintf("seat %s of role %s recorded no login", s.Name, role)
			case home == "" || filepath.Clean(s.HomePath) != filepath.Clean(home):
				return fmt.Sprintf("seat %s of role %s is not on %s's login", s.Name, role, from)
			}
		}
	}
	return ""
}

func (r *failoverRunner) notStarted(p api.Failover, why string) {
	if r.said[p.Key()] == why {
		return
	}
	if r.said == nil {
		r.said = map[string]string{}
	}
	r.said[p.Key()] = why
	r.emit(events.KindFailoverStopped, api.FailoverMove{Workspace: p.Workspace, Policy: p.Name, Team: p.Team}, "", "not started: "+why)
}

// save keeps the record, and reports whether it was stored.
func (r *failoverRunner) save(m *api.FailoverMove) bool {
	if err := r.store.PutFailoverMove(m); err != nil {
		log.Printf("failover: %s/%s: %v", m.Workspace, m.Policy, err)
		return false
	}
	return true
}

func (r *failoverRunner) step(m *api.FailoverMove, now time.Time) {
	key := m.Workspace + "/" + m.Team
	switch {
	case m.Failing != "":
		r.fail(m, m.Failing)
	// With no role in hand a person's stop is not kept waiting: next reads it.
	case m.ShiftedAt.IsZero() && (m.Step != "" || (len(m.Moved) < len(m.Roles) && r.stopReason(m) == "")) && r.blocked(m, key, now):
	case m.Step == "":
		r.next(m, key, now)
	case m.ShiftedAt.IsZero():
		h := r.teams.RoleHandoffsOf(key, m.Step)
		switch {
		case len(h.Missing) > 0:
			r.fail(m, "no handoff from "+strings.Join(h.Missing, ", "))
		case len(h.Waiting) > 0:
			if bound := r.handoffBound(key, m.Step); now.Sub(m.AskedAt) > bound {
				r.fail(m, "no handoff from "+strings.Join(h.Waiting, ", ")+" in "+bound.String())
			}
		case len(h.Written) == 0:
			r.fail(m, "no seat is asked for a handoff any more")
		default:
			r.shift(m, key, now)
		}
	default:
		r.landed(m, key, now)
	}
}

// next asks the next role for its handoffs, or ends the move. A person's stop
// is read here, between roles, so a role in hand finishes.
func (r *failoverRunner) next(m *api.FailoverMove, key string, now time.Time) {
	i := slices.IndexFunc(m.Roles, func(name string) bool { return !slices.Contains(m.Moved, name) })
	if i < 0 {
		m.State, m.EndedAt = api.FailoverMoveDone, now
		if r.save(m) {
			r.after(m)
			r.emit(events.KindFailoverCompleted, *m, "", fmt.Sprintf("moved %s from %s to %s", strings.Join(m.Moved, ", "), m.From, m.To))
		}
		return
	}
	if why := r.stopReason(m); why != "" {
		m.State, m.EndedAt, m.Detail = api.FailoverMoveStopped, now, why+"; "+m.Placed()+r.wayBack(m, false)
		if r.save(m) {
			r.after(m)
			r.emit(events.KindFailoverStopped, *m, "", "stopped: "+m.Detail+r.recordNote(m))
		}
		return
	}
	// The step is stored before the ask, so a restart knows what to drop.
	m.Step, m.AskedAt = m.Roles[i], now
	if !r.save(m) {
		return
	}
	if err := r.teams.AskRoleHandoffs(key, m.Step); err != nil {
		r.fail(m, "the ask was refused: "+err.Error())
	}
}

// stopReason is why a person has stopped the move, or "".
func (r *failoverRunner) stopReason(m *api.FailoverMove) string {
	policies := r.store.ListFailovers()
	i := slices.IndexFunc(policies, func(p api.Failover) bool { return p.Workspace == m.Workspace && p.Name == m.Policy })
	if i < 0 {
		return "the policy is gone"
	}
	if p := policies[i]; !p.Enabled || p.Mode != api.FailoverModeEnabled {
		return "the policy is no longer enabled"
	} else if !slices.Contains(p.Accounts, m.To) {
		return "account " + m.To + " is no longer among the policy's accounts"
	}
	for _, h := range r.store.ListFailoverHolds() {
		switch {
		case h.Kind == api.FailoverHoldPolicy && h.Workspace == m.Workspace && h.Name == m.Policy:
			return "the policy is held"
		case h.Kind == api.FailoverHoldAccount && h.Name == m.To:
			return "account " + m.To + " is held"
		}
	}
	return ""
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "no role"
	}
	return strings.Join(names, ", ")
}

// shift puts the role's account in the override and shifts it. On a refusal
// the override is put back as it was, so the role stays where it is.
func (r *failoverRunner) shift(m *api.FailoverMove, key string, now time.Time) {
	var before *api.FailoverOverride
	for _, o := range r.store.ListFailoverOverrides() {
		if o.Workspace == m.Workspace && o.Policy == m.Policy {
			before = &o
		}
	}
	next := r.overrideFor(m, before)
	// The step is on disk first: when it cannot be saved nothing has changed.
	m.ShiftedAt = now
	if !r.save(m) {
		m.ShiftedAt = time.Time{}
		return
	}
	if err := r.store.PutFailoverOverride(&next); err != nil {
		log.Printf("failover: %s/%s: %v", m.Workspace, m.Policy, err)
		m.ShiftedAt = time.Time{}
		if !r.save(m) {
			if r.ending == nil {
				r.ending = map[string]string{}
			}
			if r.unshifted == nil {
				r.unshifted = map[string]bool{}
			}
			r.ending[m.Key()], r.unshifted[m.Key()] = "the override was not stored: "+err.Error(), true
		}
		return
	}
	if err := r.teams.ShiftAskedRole(key, m.Step); err != nil {
		// An error does not mean no shift: the store changes the team before it
		// saves it. A running shift of this role keeps the role's account.
		if tm, terr := r.store.GetTeam(key); terr == nil && tm.Shift.Phase != api.ShiftNone && slices.Equal(tm.Shift.Roles, []string{m.Step}) {
			log.Printf("failover: %s/%s: the shift of role %s runs: %v", m.Workspace, m.Policy, m.Step, err)
			return
		}
		var undo error
		if before != nil {
			undo = r.store.PutFailoverOverride(before)
		} else {
			_, undo = r.store.ClearFailoverOverride(m.Workspace, m.Policy)
		}
		m.ShiftedAt = time.Time{}
		why := "the shift was refused: " + err.Error()
		if undo != nil {
			why += "; the override was not put back: " + undo.Error()
		}
		// The stored record may go on saying the shift began, if the fault
		// cannot be saved now.
		if r.unshifted == nil {
			r.unshifted = map[string]bool{}
		}
		r.unshifted[m.Key()] = true
		r.fail(m, why)
	}
}

// overrideFor is the override with the role in hand on the target: the moved
// roles on it, every other role of the scope still where it was. A scope that
// is already off its primary keeps the reset recorded when it left it.
func (r *failoverRunner) overrideFor(m *api.FailoverMove, before *api.FailoverOverride) api.FailoverOverride {
	o := api.FailoverOverride{
		Workspace: m.Workspace, Policy: m.Policy, Team: m.Team, From: m.From, To: m.To,
		ResetAt: m.ResetAt, SetAt: m.StartedAt,
	}
	scope := slices.Clone(m.Roles)
	if before != nil && before.Team == m.Team {
		for _, name := range append(slices.Clone(before.Roles), before.Pending...) {
			if !slices.Contains(scope, name) {
				scope = append(scope, name)
			}
		}
		if !before.ResetAt.IsZero() {
			o.ResetAt = before.ResetAt
		}
	}
	for _, p := range r.store.ListFailovers() {
		if p.Workspace == m.Workspace && p.Name == m.Policy && len(p.Accounts) > 0 && m.From != p.Accounts[0] {
			o.Prior = m.From
		}
	}
	for _, name := range scope {
		if name == m.Step || slices.Contains(m.Moved, name) {
			o.Roles = append(o.Roles, name)
		} else {
			o.Pending = append(o.Pending, name)
		}
	}
	return o
}

// landed waits for the role's shift to end, then requires every live seat of
// the role to be on the target, and one to be there.
func (r *failoverRunner) landed(m *api.FailoverMove, key string, now time.Time) {
	tm, err := r.store.GetTeam(key)
	if err != nil {
		r.fail(m, "the team is gone")
		return
	}
	late := now.Sub(m.ShiftedAt) > failoverShiftBound
	if tm.Shift.Phase != api.ShiftNone {
		if late {
			r.fail(m, "the shift did not finish in "+failoverShiftBound.String())
		}
		return
	}
	target := ""
	for _, a := range r.store.ListAccounts() {
		if a.Name == m.To {
			target = a.Env["CLAUDE_CONFIG_DIR"]
		}
	}
	if target == "" {
		r.fail(m, "account "+m.To+" declares no login, so the move cannot be confirmed")
		return
	}
	up := 0
	for _, s := range r.store.ListSessionsByTeamRole(m.Workspace, m.Team, m.Step) {
		if _, retiring := tm.Retiring[s.Key()]; retiring || !s.State.CountsAsAlive() {
			continue
		}
		switch {
		case s.State == api.SessionPending:
			continue
		case s.HomePath == "" || filepath.Clean(s.HomePath) != filepath.Clean(target):
			r.fail(m, fmt.Sprintf("seat %s does not record %s's login", s.Name, m.To))
			return
		}
		up++
	}
	if up == 0 {
		if late {
			r.fail(m, "no seat came up on "+m.To)
		}
		return
	}
	role := m.Step
	m.Moved, m.Step, m.ShiftedAt = append(m.Moved, role), "", time.Time{}
	if r.save(m) {
		r.emit(events.KindFailoverRoleMoved, *m, role, fmt.Sprintf("role %s moved from %s to %s: %s", role, m.From, m.To, m.Why))
	}
}

// fail ends the role step and faults the move. The requests are dropped first,
// so the role's own triggers are on again; until they are, the record stays
// running and the drop is tried again.
func (r *failoverRunner) fail(m *api.FailoverMove, why string) {
	key := m.Workspace + "/" + m.Team
	if r.ending == nil {
		r.ending = map[string]string{}
	}
	r.ending[m.Key()] = why
	roles := []string{m.Step}
	if m.Step == "" {
		roles = m.Roles
	}
	// A team that is gone has no request left to drop, and clear does not end
	// a running record, so the move ends here.
	if _, err := r.store.GetTeam(key); err != nil {
		roles = nil
	}
	var dropErr error
	for _, role := range roles {
		if err := r.teams.DropRoleHandoffs(key, role); err != nil {
			dropErr = err
		}
	}
	if dropErr != nil {
		log.Printf("failover: %s/%s: drop the asked handoffs: %v", m.Workspace, m.Policy, dropErr)
		m.Failing = why
		r.save(m)
		return
	}
	role := m.Step
	if len(roles) == 0 {
		roles = m.Roles
	}
	m.State, m.EndedAt, m.Failing, m.Detail = api.FailoverMoveFault, time.Now().UTC(), "", why+"; "+m.Placed()+r.wayBack(m, true)
	if r.save(m) {
		delete(r.ending, m.Key())
		delete(r.unshifted, m.Key())
		r.after(m)
		then := "run"
		if r.shiftRuns(m) {
			then = shiftFirst + ", then run"
		}
		r.emit(events.KindFailoverFault, *m, role, fmt.Sprintf("role %s: %s%s; %s marvel failover clear %s/%s after looking", orNone(roles), m.Detail, r.recordNote(m), then, m.Workspace, m.Policy))
	}
}

func (r *failoverRunner) emit(kind events.Kind, m api.FailoverMove, role, msg string) {
	r.events.Emit(events.Event{
		Kind: kind, Severity: events.SeverityWarning, Workspace: m.Workspace, Team: m.Team, Role: role,
		Reason:  string(kind),
		Message: fmt.Sprintf("failover policy %s/%s: %s", m.Workspace, m.Policy, msg),
	})
}
