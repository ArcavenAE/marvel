package api

import (
	"maps"
	"slices"
	"sort"
	"time"
)

// The failover override record and the holds (I-1104 FO5, aae-orc-yzukv):
// design sections 2.1 and 5.1.

// FailoverOverride says a policy's scope runs on another account. It lives in
// the daemon's store, not in the manifest, so an apply does not clear it.
type FailoverOverride struct {
	Workspace  string    `json:"workspace"`
	Policy     string    `json:"policy"`
	Team       string    `json:"team"`
	Roles      []string  `json:"roles,omitempty"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	ResetAt    time.Time `json:"reset_at,omitempty"`
	RecordPath string    `json:"record_path,omitempty"`
	SetAt      time.Time `json:"set_at"`
	// Pending are the roles of a move not yet shifted, which stay on Prior
	// ("" for the role's own env). With any pending, Roles are exactly the
	// roles already on To.
	Pending []string `json:"pending,omitempty"`
	Prior   string   `json:"prior,omitempty"`
}

// Key is the store key: one override per policy.
func (o FailoverOverride) Key() string { return o.Workspace + "/" + o.Policy }

// Hold kinds.
const (
	FailoverHoldPolicy  = "policy"
	FailoverHoldAccount = "account"
)

// FailoverHold is a hold set by a person on the host: on one policy, or on one
// account as a target.
type FailoverHold struct {
	Kind      string    `json:"kind"`
	Workspace string    `json:"workspace,omitempty"`
	Name      string    `json:"name"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
}

// Key is the store key: a policy hold is "policy/<workspace>/<name>" and an
// account hold is "account/<name>".
func (h FailoverHold) Key() string {
	if h.Kind == FailoverHoldAccount {
		return FailoverHoldAccount + "/" + h.Name
	}
	return FailoverHoldPolicy + "/" + h.Workspace + "/" + h.Name
}

// PutFailoverOverride stores an override, replacing one of the same policy.
func (s *Store) PutFailoverOverride(o *FailoverOverride) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := cloneFailoverOverride(o)
	if err := s.persistPut(bucketFailoverOverrides, c.Key(), c); err != nil {
		return err
	}
	s.failoverOverrides[c.Key()] = &c
	return nil
}

func cloneFailoverOverride(o *FailoverOverride) FailoverOverride {
	out := *o
	out.Roles = slices.Clone(o.Roles)
	out.Pending = slices.Clone(o.Pending)
	return out
}

// ListFailoverOverrides returns snapshots of the stored overrides, sorted by
// key.
func (s *Store) ListFailoverOverrides() []FailoverOverride {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FailoverOverride, 0, len(s.failoverOverrides))
	for _, o := range s.failoverOverrides {
		out = append(out, cloneFailoverOverride(o))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// ClearFailoverOverride removes a policy's override and reports whether there
// was one. It removes the record only: no hold, policy or seat changes.
func (s *Store) ClearFailoverOverride(workspace, policy string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clearOverrideLocked(workspace, policy)
}

func (s *Store) clearOverrideLocked(workspace, policy string) (bool, error) {
	key := FailoverOverride{Workspace: workspace, Policy: policy}.Key()
	if _, ok := s.failoverOverrides[key]; !ok {
		return false, nil
	}
	if err := s.persistDelete(bucketFailoverOverrides, key); err != nil {
		return false, err
	}
	delete(s.failoverOverrides, key)
	return true, nil
}

// covers reports whether the override's scope holds a seat of the role.
func (o *FailoverOverride) covers(workspace, team, role string) bool {
	if o.Workspace != workspace || o.Team != team {
		return false
	}
	// No role named either way means the whole team. With any pending, the
	// two lists are the scope, though none may have moved yet.
	if len(o.Roles) == 0 && len(o.Pending) == 0 {
		return true
	}
	return slices.Contains(o.Roles, role) || slices.Contains(o.Pending, role)
}

// accountOf is the account the override puts a role it covers on, "" for the
// role's own env.
func (o *FailoverOverride) accountOf(role string) string {
	if slices.Contains(o.Pending, role) {
		return o.Prior
	}
	return o.To
}

// AccountEnvForSeat is the env of the account a seat's role is overridden onto,
// or nil when no override covers the seat or the account declares no env.
func (s *Store) AccountEnvForSeat(workspace, team, role string) map[string]string {
	_, env := s.AccountForSeat(workspace, team, role)
	return env
}

// AccountForSeat is the name and env of the account a seat's role is overridden
// onto, read together so the two always describe the same account. Both are
// empty when no override covers the seat. When two overrides cover one seat, the
// one with the lower key wins; scopes do not overlap within a manifest source,
// so this only orders a rare cross-source case.
func (s *Store) AccountForSeat(workspace, team, role string) (string, map[string]string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	first, name := "", ""
	for k, o := range s.failoverOverrides {
		if o.covers(workspace, team, role) && (first == "" || k < first) {
			first, name = k, o.accountOf(role)
		}
	}
	a, ok := s.accounts[name]
	if !ok {
		return name, nil
	}
	return name, maps.Clone(a.Env)
}

// HoldFailover stores a hold and reports whether it was new. A hold already
// held keeps its first holder and time.
func (s *Store) HoldFailover(h FailoverHold) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.failoverHolds[h.Key()]; ok {
		return false, nil
	}
	if err := s.persistPut(bucketFailoverHolds, h.Key(), h); err != nil {
		return false, err
	}
	s.failoverHolds[h.Key()] = &h
	return true, nil
}

// ReleaseFailover removes a hold and reports whether there was one. For an
// account hold the workspace is ignored.
func (s *Store) ReleaseFailover(kind, workspace, name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := FailoverHold{Kind: kind, Workspace: workspace, Name: name}.Key()
	if _, ok := s.failoverHolds[key]; !ok {
		return false, nil
	}
	if err := s.persistDelete(bucketFailoverHolds, key); err != nil {
		return false, err
	}
	delete(s.failoverHolds, key)
	return true, nil
}

// ListFailoverHolds returns snapshots of the stored holds, sorted by key.
func (s *Store) ListFailoverHolds() []FailoverHold {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FailoverHold, 0, len(s.failoverHolds))
	for _, h := range s.failoverHolds {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// FailoverStateFor is what the store knows of a policy's scope: the account an
// override puts it on, the reset recorded then, the hold on the policy and the
// held accounts, and what its move records say.
func (s *Store) FailoverStateFor(p Failover) FailoverState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.failoverStateLocked(p)
}

func (s *Store) failoverStateLocked(p Failover) FailoverState {
	var st FailoverState
	if o, ok := s.failoverOverrides[p.Key()]; ok {
		st.Current = o.To
		st.RecordedResetAt = o.ResetAt
	}
	s.moveStateLocked(p, &st, time.Now())
	_, st.Held = s.failoverHolds[FailoverHold{Kind: FailoverHoldPolicy, Workspace: p.Workspace, Name: p.Name}.Key()]
	for _, h := range s.failoverHolds {
		if h.Kind == FailoverHoldAccount {
			if st.HeldAccounts == nil {
				st.HeldAccounts = map[string]bool{}
			}
			st.HeldAccounts[h.Name] = true
		}
	}
	return st
}

// FailoverRecord is one line of a policy's decision log or proposal log
// (design section 4.1). Event is set on a proposal log line only: entered or
// left.
type FailoverRecord struct {
	At       time.Time `json:"at"`
	Event    string    `json:"event,omitempty"`
	Decision string    `json:"decision"`
	Detail   string    `json:"detail,omitempty"`
	Mode     string    `json:"mode,omitempty"`
	On       string    `json:"on,omitempty"`
	From     string    `json:"from,omitempty"`
	To       string    `json:"to,omitempty"`
	Percent  *float64  `json:"percent,omitempty"`
	ReadAt   time.Time `json:"read_at,omitzero"`
	ResetsAt time.Time `json:"resets_at,omitzero"`
}

// FailoverView is a stored policy as get failovers shows it: the policy, the
// hold on it, and the holds on the accounts it lists.
type FailoverView struct {
	Failover
	Hold         *FailoverHold  `json:"hold,omitempty"`
	HeldAccounts []FailoverHold `json:"held_accounts,omitempty"`
	// Evaluation is what the daemon's last evaluation of the policy said,
	// absent before the first one and for a disabled policy.
	Evaluation *FailoverEvaluation `json:"evaluation,omitempty"`
	// OwedLines is how many lines the policy's logs could not yet be written.
	OwedLines int `json:"owed_lines,omitempty"`
	// Move is the policy's newest move record, which says where a stopped or
	// faulted move left each role.
	Move *FailoverMove `json:"move,omitempty"`
	// MoveCleared says a person ran clear after that move, or nothing of it
	// stands, so where it left the roles and the way back are old. Clear
	// moves no seat.
	MoveCleared bool `json:"move_cleared,omitempty"`
}

// FailoverEvaluation is one evaluation of a policy: the decision, the reading
// it used and the account the scope runs on. ProposedSince is set while the
// decision is a proposal.
type FailoverEvaluation struct {
	At            time.Time `json:"at"`
	Decision      string    `json:"decision"`
	Detail        string    `json:"detail,omitempty"`
	On            string    `json:"on,omitempty"`
	From          string    `json:"from,omitempty"`
	To            string    `json:"to,omitempty"`
	Percent       *float64  `json:"percent,omitempty"`
	ReadAt        time.Time `json:"read_at,omitzero"`
	ResetsAt      time.Time `json:"resets_at,omitzero"`
	ProposedSince time.Time `json:"proposed_since,omitzero"`
}

// ListFailoverViews returns a view per stored policy, sorted by key. A view
// carries the hold on the policy and the holds on the accounts it lists.
func (s *Store) ListFailoverViews() []FailoverView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FailoverView, 0, len(s.failovers))
	for _, f := range s.failovers {
		v := FailoverView{Failover: cloneFailover(f)}
		for _, m := range s.failoverMoves {
			if m.of(*f) && (v.Move == nil || m.StartedAt.After(v.Move.StartedAt)) {
				c := cloneMove(m)
				v.Move = &c
			}
		}
		if m := v.Move; m != nil && (m.State == FailoverMoveDone || m.State == FailoverMoveStopped) {
			_, stands := s.failoverOverrides[FailoverOverride{Workspace: f.Workspace, Policy: f.Name}.Key()]
			// A record with no clear on it is judged by what stands. That cannot
			// tell a cleared move that touched no role.
			v.MoveCleared = !m.ClearedAt.IsZero() || (!stands && (len(m.Moved) > 0 || !m.ShiftedAt.IsZero()))
		}
		if h, ok := s.failoverHolds[FailoverHold{Kind: FailoverHoldPolicy, Workspace: f.Workspace, Name: f.Name}.Key()]; ok {
			c := *h
			v.Hold = &c
		}
		for _, a := range f.Accounts {
			if h, ok := s.failoverHolds[FailoverHold{Kind: FailoverHoldAccount, Name: a}.Key()]; ok {
				v.HeldAccounts = append(v.HeldAccounts, *h)
			}
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}
