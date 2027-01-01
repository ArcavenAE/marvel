package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The move record and the refusals of the relogin executor (FO6,
// aae-orc-4kpzt): design sections 4 and 5.1. Nothing here moves a seat; the
// executor in internal/daemon writes the records.

// Move states. A state this build does not know blocks every policy over the
// record's roles.
const (
	FailoverMoveRunning = "running"
	FailoverMoveDone    = "done"
	FailoverMoveStopped = "stopped"
	FailoverMoveFault   = "fault"
)

// Move directions. A failover goes away from the primary, onward moves
// included; a failback goes to it.
const (
	FailoverDirectionFailover = "failover"
	FailoverDirectionFailback = "failback"
)

// failoverConfigHome is the env key that says which login a seat is on.
const failoverConfigHome = "CLAUDE_CONFIG_DIR"

// FailoverMove is the stored record of one move of a policy's scope. A policy
// has one record per start time, and records are kept: the cooldown and the
// window count are read from them.
type FailoverMove struct {
	Workspace string `json:"workspace"`
	Policy    string `json:"policy"`
	// Team and Roles are what the move covers, no role meaning the whole
	// team. Direction is which way it went. All three are set when the record
	// is first written, from the policy stored then, and do not follow it.
	Team      string    `json:"team"`
	Roles     []string  `json:"roles,omitempty"`
	Direction string    `json:"direction"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	State     string    `json:"state"`
	Detail    string    `json:"detail,omitempty"`
	ResetAt   time.Time `json:"reset_at,omitzero"`
	StartedAt time.Time `json:"started_at"`
	// Why is the reading that proposed the move. Step is the role in hand,
	// ShiftedAt when its shift began, Moved the roles on the target, and
	// Failing why a move whose requests are not yet dropped is ending.
	Why       string    `json:"why,omitempty"`
	Step      string    `json:"step,omitempty"`
	ShiftedAt time.Time `json:"shifted_at,omitzero"`
	Moved     []string  `json:"moved,omitempty"`
	Failing   string    `json:"failing,omitempty"`
	// AskedAt is when the role in hand was asked, and BlockedSince when
	// another shift in the team was first seen in the way.
	AskedAt      time.Time `json:"asked_at,omitzero"`
	BlockedSince time.Time `json:"blocked_since,omitzero"`
	// EndedAt is when the move stopped running.
	EndedAt time.Time `json:"ended_at,omitzero"`
	// ClearedAt is when a person ran clear after the move.
	ClearedAt time.Time `json:"cleared_at,omitzero"`
}

// Key is the store key of the record.
func (m FailoverMove) Key() string {
	return m.Workspace + "/" + m.Policy + "/" + strconv.FormatInt(m.StartedAt.UnixNano(), 10)
}

func (m FailoverMove) of(p Failover) bool { return m.Workspace == p.Workspace && m.Policy == p.Name }

// open reports whether the record stops another move over its roles.
func (m FailoverMove) open() bool {
	return m.State != FailoverMoveDone && m.State != FailoverMoveStopped
}

// unknown reports whether the record is in a state this release does not know.
func (m FailoverMove) unknown() bool {
	return m.open() && m.State != FailoverMoveRunning && m.State != FailoverMoveFault
}

func (m FailoverMove) unknownError() error {
	return fmt.Errorf("the move to %s is in state %q, which this release does not know", m.To, m.State)
}

// UnknownFailoverMove is why a person's clear must leave the policy's records
// alone, or nil: such a move may be one a newer release has running.
func (s *Store) UnknownFailoverMove(workspace, policy string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.unknownLocked(Failover{Workspace: workspace, Name: policy})
}

func (s *Store) unknownLocked(p Failover) error {
	for _, m := range s.failoverMoves {
		if m.of(p) && m.unknown() {
			return m.unknownError()
		}
	}
	return nil
}

// blocks reports whether the record bears on the policy: it wrote it, or it
// covers a role the policy covers.
func (m FailoverMove) blocks(p Failover) bool {
	if m.of(p) {
		return true
	}
	if m.Workspace != p.Workspace || m.Team != p.Team {
		return false
	}
	return len(m.Roles) == 0 || len(p.Roles) == 0 || slices.ContainsFunc(p.Roles, func(r string) bool {
		return slices.Contains(m.Roles, r)
	})
}

// blockLocked is why the records stop a move of the policy, or nil. except is
// the key of a record being replaced.
func (s *Store) blockLocked(p Failover, except string) error {
	for key, m := range s.failoverMoves {
		if key == except || !m.blocks(p) || !m.open() {
			continue
		}
		var err error
		switch m.State {
		case FailoverMoveRunning:
			err = fmt.Errorf("a move to %s is running", m.To)
		case FailoverMoveFault:
			err = fmt.Errorf("the move to %s ended in a fault; run marvel failover clear after looking", m.To)
		default:
			err = m.unknownError()
		}
		if !m.of(p) {
			err = fmt.Errorf("policy %s over the same roles: %w", m.Policy, err)
		}
		return err
	}
	return nil
}

// check is what a record must hold for marvel to keep or to read it. Any state
// passes, and so does an account or a role that no longer exists.
func (m FailoverMove) check() error {
	for name, v := range map[string]string{"workspace": m.Workspace, "policy": m.Policy, "team": m.Team, "from": m.From, "to": m.To, "state": m.State} {
		if v == "" {
			return fmt.Errorf("no %s", name)
		}
	}
	switch {
	case m.StartedAt.IsZero():
		return fmt.Errorf("no start time")
	case m.Direction != FailoverDirectionFailover && m.Direction != FailoverDirectionFailback:
		return fmt.Errorf("direction %q", m.Direction)
	case m.Direction == FailoverDirectionFailover && m.ResetAt.IsZero():
		return fmt.Errorf("a failover with no reset time, which the window count needs")
	}
	return nil
}

// fillLocked sets what a record covers and which way it went: from the record
// it replaces, else from the policy stored now.
func (s *Store) fillLocked(m *FailoverMove) {
	if prev, ok := s.failoverMoves[m.Key()]; ok {
		m.Team, m.Roles, m.Direction = prev.Team, slices.Clone(prev.Roles), prev.Direction
		return
	}
	p, ok := s.failovers[m.Workspace+"/"+m.Policy]
	if !ok {
		return
	}
	if m.Team == "" {
		m.Team, m.Roles = p.Team, slices.Clone(p.Roles)
	}
	if m.Direction == "" {
		m.Direction = FailoverDirectionFailover
		if len(p.Accounts) > 0 && m.To == p.Accounts[0] {
			m.Direction = FailoverDirectionFailback
		}
	}
}

// PutFailoverMove stores a move record, replacing the one with its policy and
// start time. A running record replaces only a running one, and is refused
// while another record over the same roles is running or faulted.
func (s *Store) PutFailoverMove(m *FailoverMove) error {
	switch m.State {
	case FailoverMoveRunning, FailoverMoveDone, FailoverMoveStopped, FailoverMoveFault:
	default:
		return fmt.Errorf("failover move: unknown state %q", m.State)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putMoveLocked(m)
}

func (s *Store) putMoveLocked(m *FailoverMove) error {
	c := cloneMove(m)
	prev, replacing := s.failoverMoves[c.Key()]
	switch {
	case !replacing && c.Team == "" && len(c.Roles) > 0:
		// The team and the roles are taken from the policy together.
		return fmt.Errorf("failover move: roles %v with no team", c.Roles)
	case replacing && prev.unknown():
		return fmt.Errorf("failover move: %w", prev.unknownError())
	case replacing && prev.State != FailoverMoveRunning && c.State == FailoverMoveRunning:
		return fmt.Errorf("failover move: the record is %s, and a running move does not replace it", prev.State)
	}
	s.fillLocked(&c)
	if err := c.check(); err != nil {
		return fmt.Errorf("failover move: %w", err)
	}
	if c.State == FailoverMoveRunning {
		if err := s.blockLocked(Failover{Workspace: c.Workspace, Name: c.Policy, Team: c.Team, Roles: c.Roles}, c.Key()); err != nil {
			return fmt.Errorf("failover move: %w", err)
		}
	}
	if err := s.persistPut(bucketFailoverMoves, c.Key(), c); err != nil {
		return err
	}
	s.failoverMoves[c.Key()] = &c
	return nil
}

// BeginFailoverMove judges a move and writes its running record under one
// lock, so nothing changes between the two. The record's team, roles and
// direction are the ones judged, whatever the caller set.
func (s *Store) BeginFailoverMove(p Failover, m *FailoverMove) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case m.Workspace != p.Workspace || m.Policy != p.Name:
		return fmt.Errorf("failover move: the record is of policy %s/%s, not %s", m.Workspace, m.Policy, p.Key())
	case m.State != FailoverMoveRunning:
		return fmt.Errorf("failover move: a move begins running, not %q", m.State)
	}
	if _, ok := s.failoverMoves[m.Key()]; ok {
		return fmt.Errorf("failover move %s: that start is already recorded", p.Key())
	}
	if err := s.refusalLocked(p, m.From, m.To); err != nil {
		return s.stoppedAdviceLocked(p, err)
	}
	stored := s.failovers[p.Key()]
	c := *m
	c.Team, c.Roles, c.Direction = stored.Team, p.Roles, FailoverDirectionFailover
	if len(c.Roles) == 0 {
		c.Roles = stored.Roles
	}
	if m.To == stored.Accounts[0] {
		c.Direction = FailoverDirectionFailback
	}
	return s.putMoveLocked(&c)
}

// ClearFailover removes the policy's override and ends its faulted moves under
// one lock, and reports which of the two there was. It refuses while a move of
// the policy is running or one is in a state this release does not know. The
// override goes first: a daemon stopped between the two leaves the fault, which
// blocks.
func (s *Store) ClearFailover(workspace, policy string) (removed *FailoverOverride, fault bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := Failover{Workspace: workspace, Name: policy}
	for _, m := range s.failoverMoves {
		if m.of(p) && m.State == FailoverMoveRunning {
			return nil, false, fmt.Errorf("has a move running; clear does not end it; run it again when the move has ended")
		}
	}
	if err := s.unknownLocked(p); err != nil {
		return nil, false, fmt.Errorf("%w; upgrade marvel to the release that wrote it", err)
	}
	var had *FailoverOverride
	if o, ok := s.failoverOverrides[FailoverOverride{Workspace: workspace, Policy: policy}.Key()]; ok {
		c := cloneFailoverOverride(o)
		had = &c
	}
	was, err := s.clearOverrideLocked(workspace, policy)
	if err != nil {
		return nil, false, err
	}
	fault, err = s.endFaultLocked(p)
	if was {
		removed = had
	}
	if err == nil && (was || fault) {
		if _, serr := s.stampClearedLocked(p); serr != nil {
			err = fmt.Errorf("%w: %v", ErrClearNotRecorded, serr)
		}
	}
	return removed, fault, err
}

// ErrClearNotRecorded is a clear that was done and whose mark on the move was
// not written.
var ErrClearNotRecorded = errors.New("the clear is done and was not recorded on the move; run clear again")

// RecordFailoverClear marks the policy's newest move as cleared when it has
// ended and carries no mark, and reports whether it did: what a clear that was
// not recorded left behind.
func (s *Store) RecordFailoverClear(workspace, policy string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stampClearedLocked(Failover{Workspace: workspace, Name: policy})
}

// stampClearedLocked marks the policy's newest move. A running move, or one in
// a state this release does not know, is never marked.
func (s *Store) stampClearedLocked(p Failover) (bool, error) {
	var last *FailoverMove
	for _, m := range s.failoverMoves {
		if m.of(p) && (last == nil || m.StartedAt.After(last.StartedAt)) {
			last = m
		}
	}
	if last == nil || !last.ClearedAt.IsZero() || (last.State != FailoverMoveDone && last.State != FailoverMoveStopped) {
		return false, nil
	}
	c := cloneMove(last)
	c.ClearedAt = time.Now().UTC()
	if err := s.putMoveLocked(&c); err != nil {
		return false, err
	}
	return true, nil
}

func cloneMove(m *FailoverMove) FailoverMove {
	c := *m
	c.Roles = slices.Clone(m.Roles)
	c.Moved = slices.Clone(m.Moved)
	return c
}

// ListFailoverMoves returns snapshots of the stored move records, sorted by
// key.
func (s *Store) ListFailoverMoves() []FailoverMove {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FailoverMove, 0, len(s.failoverMoves))
	for _, m := range s.failoverMoves {
		out = append(out, cloneMove(m))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// EndFailoverFault marks the policy's faulted moves stopped and reports whether
// there was one. The records stay, and a running move is not touched. A record
// in an unknown state refuses the call and nothing changes.
func (s *Store) EndFailoverFault(workspace, policy string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := Failover{Workspace: workspace, Name: policy}
	if err := s.unknownLocked(p); err != nil {
		return false, err
	}
	return s.endFaultLocked(p)
}

func (s *Store) endFaultLocked(p Failover) (bool, error) {
	ended := false
	for key, m := range s.failoverMoves {
		if !m.of(p) || m.State != FailoverMoveFault {
			continue
		}
		c := *m
		c.State = FailoverMoveStopped
		if err := s.persistPut(bucketFailoverMoves, key, c); err != nil {
			return ended, err
		}
		s.failoverMoves[key] = &c
		ended = true
	}
	return ended, nil
}

// moveStateLocked adds what the policy's move records say to its state.
func (s *Store) moveStateLocked(p Failover, st *FailoverState, now time.Time) {
	for _, m := range s.failoverMoves {
		// The cooldown and the window count are the policy's own history,
		// stopped and faulted moves included. An open record bears on every policy over its roles.
		if m.of(p) {
			if m.StartedAt.After(st.LastMoveAt) {
				st.LastMoveAt = m.StartedAt
			}
			if m.Direction == FailoverDirectionFailover && m.ResetAt.After(now) {
				st.MovesInWindow++
			}
		}
		switch {
		case !m.blocks(p):
		case m.State == FailoverMoveRunning:
			st.Busy = true
		case m.open():
			st.Fault = fmt.Sprintf("the move of policy %s from %s to %s is not finished", m.Policy, m.From, m.To)
			if st.TargetFault == nil {
				st.TargetFault = map[string]bool{}
			}
			st.TargetFault[m.To] = true
		}
	}
}

// switchRefusal is why the policy's own switches forbid a move. Only the exact
// values move: unset and unknown do not.
func switchRefusal(p Failover, from, to string) error {
	switch {
	case !p.Enabled:
		return fmt.Errorf("the policy is disabled")
	case p.Mode != FailoverModeEnabled:
		return fmt.Errorf("the policy is not in mode enabled (dry-run, unset or unknown)")
	case p.Action != FailoverActionRelogin:
		return fmt.Errorf("the policy's action is not relogin")
	case from == to:
		return fmt.Errorf("from and to are the same account, %s", to)
	case !slices.Contains(p.Accounts, from):
		return fmt.Errorf("account %s is not in the policy's list", from)
	case !slices.Contains(p.Accounts, to):
		return fmt.Errorf("account %s is not in the policy's list", to)
	}
	return nil
}

// FailoverMoveRefusal is the standing refusal of a move of the policy's scope
// from one account to another, or nil. Nil does not admit a move: a current
// decision from the evaluator (cooldown, window count, readings, direction) is
// needed as well. The stored policy is always judged. The one
// handed in must pass the same switches, and may narrow the scope and never
// widen it.
func (s *Store) FailoverMoveRefusal(p Failover, from, to string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stoppedAdviceLocked(p, s.refusalLocked(p, from, to))
}

// stoppedAdviceLocked adds the way back to a refusal of a policy whose newest
// move was stopped part way and whose override still stands: the moved roles
// are on the target, and no narrower move can be proposed.
func (s *Store) stoppedAdviceLocked(p Failover, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := s.failoverOverrides[FailoverOverride{Workspace: p.Workspace, Policy: p.Name}.Key()]; !ok {
		return err
	}
	var last *FailoverMove
	for _, m := range s.failoverMoves {
		if m.of(p) && (last == nil || m.StartedAt.After(last.StartedAt)) {
			last = m
		}
	}
	if last == nil || last.State != FailoverMoveStopped || len(last.Moved) == 0 {
		return err
	}
	// A move that began off the primary left its waiting roles off it too, and
	// clear takes that away from them.
	back := last.Moved
	if stored, ok := s.failovers[p.Key()]; ok && len(stored.Accounts) > 0 && last.From != stored.Accounts[0] {
		back = last.Roles
	}
	shifts := make([]string, len(back))
	for i, role := range back {
		shifts[i] = fmt.Sprintf("marvel shift %s/%s --role %s", p.Workspace, last.Team, role)
	}
	return fmt.Errorf("%w; a move stopped after %s: wait until the team's shift or seat replacement has ended, run marvel failover clear %s, then these one at a time, each after the last has finished: %s; %s. That puts the policy's roles back on their first login, and marvel can propose the move again after the cooldown and, with the default limit of one move in a window, not before the recorded reset",
		err, strings.Join(last.Moved, ", "), p.Key(), strings.Join(shifts, ", "), ManualShiftCost)
}

func (s *Store) refusalLocked(p Failover, from, to string) error {
	refuse := func(err error) error { return fmt.Errorf("failover move %s: %w", p.Key(), err) }

	stored, ok := s.failovers[p.Key()]
	if !ok {
		return refuse(fmt.Errorf("no such policy is stored"))
	}
	for _, pol := range []Failover{*stored, p} {
		if err := switchRefusal(pol, from, to); err != nil {
			return refuse(err)
		}
	}
	if p.Team != stored.Team {
		return refuse(fmt.Errorf("team %s is not the stored policy's team", p.Team))
	}
	if _, held := s.failoverHolds[FailoverHold{Kind: FailoverHoldPolicy, Workspace: p.Workspace, Name: p.Name}.Key()]; held {
		return refuse(fmt.Errorf("the policy is held"))
	}
	if _, held := s.failoverHolds[FailoverHold{Kind: FailoverHoldAccount, Name: to}.Key()]; held {
		return refuse(fmt.Errorf("account %s is held", to))
	}
	var target Account
	for _, name := range []string{from, to} {
		a, ok := s.accounts[name]
		switch {
		case !ok:
			return refuse(fmt.Errorf("account %s is not declared", name))
		case a.Harness == "codex":
			return refuse(fmt.Errorf("account %s: %s", name, errCodexFailover))
		}
		target = *a
	}
	if !target.Metered {
		return refuse(fmt.Errorf("account %s is not metered, and no move goes onto an unmetered account", to))
	}

	team, ok := s.teams[p.Workspace+"/"+p.Team]
	if !ok {
		return refuse(fmt.Errorf("team %s is not stored", p.Team))
	}
	switch {
	case team.Shift.Phase != ShiftNone:
		return refuse(fmt.Errorf("team %s has a shift in progress", p.Team))
	case team.Pruning != nil:
		return refuse(fmt.Errorf("team %s is being pruned", p.Team))
	}
	roles := p.Roles
	if len(roles) == 0 {
		roles = stored.Roles
	}
	if len(roles) == 0 {
		for _, r := range team.Roles {
			roles = append(roles, r.Name)
		}
	}
	if err := s.blockLocked(Failover{Workspace: p.Workspace, Name: p.Name, Team: stored.Team, Roles: roles}, ""); err != nil {
		return refuse(err)
	}
	if len(roles) == 0 {
		return refuse(fmt.Errorf("the scope holds no role"))
	}
	var override *FailoverOverride
	if o, ok := s.failoverOverrides[p.Key()]; ok {
		override = o
	}
	// A role the standing override holds and this move does not cover would be
	// listed as waiting, and taken to this move's from, which may be spent. A
	// waiting role is judged against the scope handed in, a moved one against
	// the stored scope, which an edit has to narrow to leave it behind.
	if override != nil && override.Team == p.Team && len(stored.Accounts) > 0 {
		for _, name := range append(slices.Clone(override.Roles), override.Pending...) {
			scope := roles
			if slices.Contains(override.Roles, name) {
				// A stored policy that names no role covers the whole team.
				if len(stored.Roles) == 0 {
					continue
				}
				scope = stored.Roles
			}
			on := override.accountOf(name)
			if on == "" {
				on = stored.Accounts[0]
			}
			if on != from && !slices.Contains(scope, name) {
				return refuse(fmt.Errorf("role %s is on %s outside this scope; run marvel failover clear %s first", name, on, p.Key()))
			}
		}
	}
	for _, name := range roles {
		if len(stored.Roles) > 0 && !slices.Contains(stored.Roles, name) {
			return refuse(fmt.Errorf("role %s is outside the stored policy's scope", name))
		}
		i := slices.IndexFunc(team.Roles, func(r Role) bool { return r.Name == name })
		if i < 0 {
			return refuse(fmt.Errorf("team %s has no role %s", p.Team, name))
		}
		r := team.Roles[i]
		harness := r.Runtime.Name
		if harness == "" {
			harness = filepath.Base(r.Runtime.Command)
		}
		switch {
		case harness == "codex":
			return refuse(fmt.Errorf("role %s: %s", name, errCodexFailover))
		case harness != target.Harness:
			return refuse(fmt.Errorf("role %s runs %s, and account %s is for %s", name, harness, to, target.Harness))
		case r.Held != "":
			return refuse(fmt.Errorf("role %s is held: %s", name, r.Held))
		case team.Hibernate.Covers(name):
			return refuse(fmt.Errorf("role %s is hibernated", name))
		case !stored.AllowNoHandoff && (r.Shift == nil || r.Shift.Handoff == ""):
			return refuse(fmt.Errorf("role %s declares no handoff", name))
		}
		// Every spawn reads the lowest-keyed override covering the seat, so
		// another policy's override would decide this role, during the move
		// or after it.
		for _, key := range slices.Sorted(maps.Keys(s.failoverOverrides)) {
			if o := s.failoverOverrides[key]; key != p.Key() && o.covers(p.Workspace, p.Team, name) {
				return refuse(fmt.Errorf("policy %s overrides role %s; run marvel failover clear %s first", o.Policy, name, key))
			}
		}
		// The login the role is on now: its own env, under the override that
		// covers it. A move must change that.
		now := r.Runtime.Env[failoverConfigHome]
		if override != nil && override.covers(p.Workspace, p.Team, name) {
			if a, ok := s.accounts[override.accountOf(name)]; ok && a.Env[failoverConfigHome] != "" {
				now = a.Env[failoverConfigHome]
			}
		}
		next := r.Runtime.Env[failoverConfigHome]
		if v := target.Env[failoverConfigHome]; v != "" {
			next = v
		}
		if configHomeSpelling(now) == configHomeSpelling(next) {
			return refuse(fmt.Errorf("account %s changes nothing for role %s: it would stay on the login it is on", to, name))
		}
		// A definition's env reaches a seat and not the role's runtime env, so
		// the home a live seat recorded is judged too. A role with no live
		// seat, or a seat that recorded no home, shows nothing here. The home
		// judged is the target's, or the role's own where the target declares
		// none; an empty one is never matched.
		if seat := s.seatOnHomeLocked(p.Workspace, p.Team, name, configHomeSpelling(next)); seat != "" {
			return refuse(fmt.Errorf("account %s changes nothing for role %s: seat %s is already on that login; if the role's own setting does not name it, run marvel shift %s/%s --role %s and try again", to, name, seat, p.Workspace, p.Team, name))
		}
	}
	// The account each role is on: the stored policy's own override where it
	// covers the role, else the primary. An apply can leave an override over
	// another team or fewer roles than the move holds.
	for _, name := range roles {
		on := stored.Accounts[0]
		if override != nil && override.covers(p.Workspace, p.Team, name) && override.accountOf(name) != "" {
			on = override.accountOf(name)
		}
		if from == on {
			continue
		}
		err := fmt.Errorf("role %s is on %s, not %s", name, on, from)
		if override != nil {
			err = fmt.Errorf("%w; if that override is left over, run marvel failover clear %s", err, p.Key())
		}
		return refuse(err)
	}
	return nil
}

// seatOnHomeLocked names a live seat of the role whose recorded home is the
// one given, or "".
func (s *Store) seatOnHomeLocked(workspace, team, role, home string) string {
	if home == "" {
		return ""
	}
	for _, key := range slices.Sorted(maps.Keys(s.sessions)) {
		x := s.sessions[key]
		if x.Workspace == workspace && x.Team == team && x.Role == role && x.State.CountsAsAlive() && configHomeSpelling(x.HomePath) == home {
			return x.Name
		}
	}
	return ""
}

// configHomeSpelling is one spelling per directory; unset stays empty.
func configHomeSpelling(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir)
}

// loadFailoverMoves reads the move records. A record that does not read, or
// fails its check, stops
// the open: a move must never start over a record marvel cannot read.
func (s *Store) loadFailoverMoves(tx *bolt.Tx) error {
	return tx.Bucket(bucketFailoverMoves).ForEach(func(k, v []byte) error {
		var m FailoverMove
		if err := json.Unmarshal(v, &m); err != nil {
			return fmt.Errorf("unmarshal failover move %s: %w", k, err)
		}
		if err := m.check(); err != nil {
			return fmt.Errorf("failover move %s: %w", k, err)
		}
		if m.Key() != string(k) {
			return fmt.Errorf("failover move %s: the record says %s", k, m.Key())
		}
		s.failoverMoves[string(k)] = &m
		return nil
	})
}

// Placed says which roles are on which account. A role whose shift has begun
// is on neither for sure, so it is named apart.
func (m *FailoverMove) Placed() string {
	hand := ""
	if !m.ShiftedAt.IsZero() {
		hand = m.Step
	}
	var left []string
	for _, name := range m.Roles {
		if name != hand && !slices.Contains(m.Moved, name) {
			left = append(left, name)
		}
	}
	list := func(names []string) string {
		if len(names) == 0 {
			return "no role"
		}
		return strings.Join(names, ", ")
	}
	out := fmt.Sprintf("on %s: %s; on %s: %s", m.To, list(m.Moved), m.From, list(left))
	if hand != "" {
		out += "; being replaced onto " + m.To + ", not confirmed: " + hand
	}
	return out
}

// ManualShiftCost is what a way back by marvel shift does that a move does not.
const ManualShiftCost = "a manual shift asks only the role's oldest live seat for its handoff and ends the others unasked, so save their work first"
