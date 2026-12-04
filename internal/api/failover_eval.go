package api

import "time"

// The failover evaluator (I-1076 FO4, aae-orc-s4gir): one decision per policy,
// from the policy, the declared accounts, the readings and what the daemon
// knows of the scope, on a given clock. It reads and reports. It starts no
// move, sends nothing and stores nothing; design section 4 is the table it
// follows.

// Decision kinds.
const (
	DecisionHold     = "hold"
	DecisionPropose  = "propose"
	DecisionDisabled = "disabled"
)

// FailoverDecision is the outcome of one evaluation.
type FailoverDecision struct {
	Kind   string
	Reason string
	Detail string
	From   string
	To     string
	// Percent, ReadAt and ResetsAt are the reading the decision used, when it
	// used one.
	Percent  *float64
	ReadAt   time.Time
	ResetsAt time.Time
}

// String is the decision as `get failovers` shows it: "hold: stale",
// "propose: failover", "disabled".
func (d FailoverDecision) String() string { return "" }

// ReadingSource is what the evaluator reads accounts from; *AccountReadings is
// one.
type ReadingSource interface {
	Reading(key AccountKey, now time.Time) (AccountReading, ReadingState)
}

// FailoverState is what the daemon knows of a policy's scope beyond its
// readings. The zero value is a scope on its primary account, never moved,
// with nothing held and nothing running.
type FailoverState struct {
	// Current is the account the scope runs on now; empty is the primary.
	Current string
	// LastMoveAt and MovesInWindow count moves away from the primary.
	LastMoveAt    time.Time
	MovesInWindow int
	// RecordedResetAt is the primary's reset recorded when the scope moved
	// off it, which a failback with when: reset waits for.
	RecordedResetAt time.Time
	// Held is a hold on the policy; HeldAccounts holds accounts as targets.
	Held         bool
	HeldAccounts map[string]bool
	// Fault is a fault state of the policy, empty when none. TargetFault
	// names accounts whose last move ended in a fault.
	Fault       string
	TargetFault map[string]bool
	// Busy is a shift, a move or an apply in progress in the scope.
	Busy bool
}

// EvaluateFailover decides what a policy would do now.
func EvaluateFailover(p Failover, accounts map[string]Account, readings ReadingSource, st FailoverState, now time.Time) FailoverDecision {
	return FailoverDecision{}
}

// FailoverResetJitter is the tolerance the evaluator gives WindowResetPassed:
// resets_at jitters by up to a second across reads. The stub is zero.
const FailoverResetJitter time.Duration = 0

// WindowResetPassed reports whether a window's reset time has come since the
// reading was taken: the reading is of the window before the reset, so its
// figure is never current. tolerance absorbs the one-second jitter of
// resets_at across reads; zero compares exactly.
func WindowResetPassed(resetsAt, readAt, now time.Time, tolerance time.Duration) bool {
	return false
}
