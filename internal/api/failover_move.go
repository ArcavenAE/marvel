package api

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The move record and the refusals of the relogin executor (FO6,
// aae-orc-4kpzt): design sections 4 and 5.1. Nothing here moves a seat, and
// nothing outside the tests writes a move record yet.

// Move states. A state this build does not know blocks the policy.
const (
	FailoverMoveRunning = "running"
	FailoverMoveDone    = "done"
	FailoverMoveStopped = "stopped"
	FailoverMoveFault   = "fault"
)

// failoverConfigHome is the env key that says which login a seat is on.
const failoverConfigHome = "CLAUDE_CONFIG_DIR"

// FailoverMove is the stored record of one move of a policy's scope. A policy
// has one record per start time, and records are kept: the cooldown and the
// window count are read from them.
type FailoverMove struct {
	Workspace string    `json:"workspace"`
	Policy    string    `json:"policy"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	State     string    `json:"state"`
	Detail    string    `json:"detail,omitempty"`
	ResetAt   time.Time `json:"reset_at,omitzero"`
	StartedAt time.Time `json:"started_at"`
}

// Key is the store key of the record.
func (m FailoverMove) Key() string {
	return m.Workspace + "/" + m.Policy + "/" + strconv.FormatInt(m.StartedAt.UnixNano(), 10)
}

func (m FailoverMove) of(p Failover) bool { return m.Workspace == p.Workspace && m.Policy == p.Name }

// open reports whether the record stops another move of its policy.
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

// blockLocked is why the policy's records stop a move, or nil. except is the
// key of a record being replaced.
func (s *Store) blockLocked(p Failover, except string) error {
	for key, m := range s.failoverMoves {
		if key == except || !m.of(p) || !m.open() {
			continue
		}
		switch m.State {
		case FailoverMoveRunning:
			return fmt.Errorf("a move to %s is running", m.To)
		case FailoverMoveFault:
			return fmt.Errorf("the move to %s ended in a fault; run marvel failover clear after looking", m.To)
		default:
			return m.unknownError()
		}
	}
	return nil
}

// PutFailoverMove stores a move record, replacing the one with its policy and
// start time. A running move is refused while another record of the policy is
// running or faulted.
func (s *Store) PutFailoverMove(m *FailoverMove) error {
	switch m.State {
	case FailoverMoveRunning, FailoverMoveDone, FailoverMoveStopped, FailoverMoveFault:
	default:
		return fmt.Errorf("failover move: unknown state %q", m.State)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *m
	if c.State == FailoverMoveRunning {
		if err := s.blockLocked(Failover{Workspace: c.Workspace, Name: c.Policy}, c.Key()); err != nil {
			return fmt.Errorf("failover move: %w", err)
		}
	}
	if err := s.persistPut(bucketFailoverMoves, c.Key(), c); err != nil {
		return err
	}
	s.failoverMoves[c.Key()] = &c
	return nil
}

// ListFailoverMoves returns the stored move records, sorted by key.
func (s *Store) ListFailoverMoves() []FailoverMove {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FailoverMove, 0, len(s.failoverMoves))
	for _, m := range s.failoverMoves {
		out = append(out, *m)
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
		if !m.of(p) {
			continue
		}
		if m.StartedAt.After(st.LastMoveAt) {
			st.LastMoveAt = m.StartedAt
		}
		if len(p.Accounts) > 0 && m.From == p.Accounts[0] && m.ResetAt.After(now) {
			st.MovesInWindow++
		}
		switch {
		case m.State == FailoverMoveRunning:
			st.Busy = true
		case m.open():
			st.Fault = fmt.Sprintf("the move from %s to %s is not finished", m.From, m.To)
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
	case !slices.Contains(p.Accounts, from):
		return fmt.Errorf("account %s is not in the policy's list", from)
	case !slices.Contains(p.Accounts, to):
		return fmt.Errorf("account %s is not in the policy's list", to)
	}
	return nil
}

// FailoverMoveRefusal is why a move of the policy's scope from one account to
// another may not start, or nil. The stored policy is always judged. The one
// handed in must pass the same switches, and may narrow the scope and never
// widen it.
func (s *Store) FailoverMoveRefusal(p Failover, from, to string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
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
	if err := s.blockLocked(p, ""); err != nil {
		return refuse(err)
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
	var override *FailoverOverride
	if o, ok := s.failoverOverrides[p.Key()]; ok {
		override = o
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
		// The login the role is on now: its own env, under the override that
		// covers it. A move must change that.
		now := r.Runtime.Env[failoverConfigHome]
		if override != nil && override.covers(p.Workspace, p.Team, name) {
			if a, ok := s.accounts[override.To]; ok && a.Env[failoverConfigHome] != "" {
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
	}
	return nil
}

// configHomeSpelling is one spelling per directory; unset stays empty.
func configHomeSpelling(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir)
}

// loadFailoverMoves reads the move records. A record that does not read stops
// the open: a move must never start over a record marvel cannot read.
func (s *Store) loadFailoverMoves(tx *bolt.Tx) error {
	return tx.Bucket(bucketFailoverMoves).ForEach(func(k, v []byte) error {
		var m FailoverMove
		if err := json.Unmarshal(v, &m); err != nil {
			return fmt.Errorf("unmarshal failover move %s: %w", k, err)
		}
		s.failoverMoves[string(k)] = &m
		return nil
	})
}
