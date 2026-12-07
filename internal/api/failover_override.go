package api

import "time"

// The failover override record and the holds (I-1104 FO5, aae-orc-yzukv):
// design sections 2.1 and 5.1. These are declaration-only stubs for the red
// tests; the green fills them in.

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
}

// Key is the store key: one override per policy.
func (o FailoverOverride) Key() string { return "" }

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

// Key is the store key.
func (h FailoverHold) Key() string { return "" }

// PutFailoverOverride stores an override, replacing one of the same policy.
func (s *Store) PutFailoverOverride(o *FailoverOverride) error { return nil }

// ListFailoverOverrides returns snapshots of the stored overrides.
func (s *Store) ListFailoverOverrides() []FailoverOverride { return nil }

// ClearFailoverOverride removes a policy's override and reports whether there
// was one.
func (s *Store) ClearFailoverOverride(workspace, policy string) (bool, error) { return false, nil }

// AccountEnvForSeat is the env of the account a seat's role is overridden onto,
// or nil when no override covers the seat.
func (s *Store) AccountEnvForSeat(workspace, team, role string) map[string]string { return nil }

// HoldFailover stores a hold and reports whether it was new.
func (s *Store) HoldFailover(h FailoverHold) (bool, error) { return false, nil }

// ReleaseFailover removes a hold and reports whether there was one.
func (s *Store) ReleaseFailover(kind, workspace, name string) (bool, error) { return false, nil }

// ListFailoverHolds returns snapshots of the stored holds.
func (s *Store) ListFailoverHolds() []FailoverHold { return nil }

// FailoverStateFor is what the store knows of a policy's scope: the account an
// override puts it on, the reset recorded then, the hold on the policy and the
// held accounts.
func (s *Store) FailoverStateFor(p Failover) FailoverState { return FailoverState{} }

// FailoverView is a stored policy as get failovers shows it: the policy, the
// hold on it, and the holds on the accounts it lists.
type FailoverView struct {
	Failover
	Hold         *FailoverHold  `json:"hold,omitempty"`
	HeldAccounts []FailoverHold `json:"held_accounts,omitempty"`
}

// ListFailoverViews returns a view per stored policy, sorted by key.
func (s *Store) ListFailoverViews() []FailoverView { return nil }
