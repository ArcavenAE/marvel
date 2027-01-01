package api

import (
	"strings"
	"time"
)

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
	// Unread names the metered targets a no-target hold refused for having
	// no reading, or only a stale one.
	Unread []string
}

// String is the decision as `get failovers` shows it: "hold: stale",
// "propose: failover", "disabled".
func (d FailoverDecision) String() string {
	if d.Kind == DecisionDisabled {
		return DecisionDisabled
	}
	return d.Kind + ": " + d.Reason
}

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
	// LastMoveAt is the start of the last move in either direction, for the
	// cooldown. MovesInWindow counts moves away from the primary whose
	// recorded reset is still ahead.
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

// failoverTargetBar is the percent a metered target must read below when the
// policy's failback is not `when: below`.
const failoverTargetBar = 80

// EvaluateFailover decides what a policy would do now. It is the table of
// design section 4: a hold on the policy first, then, for a scope on its
// primary or on a later account that can still fail over, no-reading, stale,
// below, near-reset, cooldown, no-target, fault and busy; for a scope off its
// primary, a failback that is due is judged by held, cooldown, fault and busy.
// A disabled policy is not evaluated.
func EvaluateFailover(p Failover, accounts map[string]Account, readings ReadingSource, st FailoverState, now time.Time) FailoverDecision {
	if !p.Enabled {
		return FailoverDecision{Kind: DecisionDisabled}
	}
	if st.Held {
		return holdOf("held", "the policy is held")
	}
	if len(p.Accounts) == 0 {
		return holdOf("no-reading", "the policy lists no account")
	}
	primary := p.Accounts[0]
	current := st.Current
	if current == "" {
		current = primary
	}
	if current != primary {
		if failbackDue(p, accounts, readings, st, primary, now) {
			return failbackDecision(p, st, current, primary, now)
		}
		if !canFailOver(p, accounts, current) {
			return holdOf("failback-wait", "the failback is not due")
		}
	}
	return failoverDecision(p, accounts, readings, st, current, now)
}

func holdOf(reason, detail string) FailoverDecision {
	return FailoverDecision{Kind: DecisionHold, Reason: reason, Detail: detail}
}

// canFailOver reports whether the current account has a trigger to read and a
// later account to move to.
func canFailOver(p Failover, accounts map[string]Account, current string) bool {
	i := accountIndex(p.Accounts, current)
	return i >= 0 && i < len(p.Accounts)-1 && accounts[current].Metered
}

func accountIndex(list []string, name string) int {
	for i, a := range list {
		if a == name {
			return i
		}
	}
	return -1
}

// triggerReading is the policy's window of one account's reading, when the
// reading can be used now: ok is false and reason says why not.
type triggerReading struct {
	percent  float64
	resetsAt time.Time
	readAt   time.Time
}

// readTrigger reads the policy's window of an account. A reading that is
// missing, has no such window, has no percent or no reset time gives
// no-reading with a Detail that says which; one that is old, or whose window
// reset since it was taken, gives stale.
func readTrigger(p Failover, accounts map[string]Account, readings ReadingSource, name string, now time.Time) (triggerReading, *FailoverDecision) {
	acct, ok := accounts[name]
	if !ok {
		d := holdOf("no-reading", "account "+name+" is not declared")
		return triggerReading{}, &d
	}
	r, state := readings.Reading(acct.AccountKey(), now)
	if state == ReadingNone {
		d := holdOf("no-reading", "no reading of "+name)
		return triggerReading{}, &d
	}
	var w *AccountWindow
	for i := range r.Windows {
		if r.Windows[i].Name == p.Window {
			w = &r.Windows[i]
			break
		}
	}
	if w == nil || w.UsedPercent == nil {
		d := holdOf("no-reading", "the reading of "+name+" has no "+p.Window+" figure")
		return triggerReading{}, &d
	}
	if w.ResetsAt.IsZero() {
		d := holdOf("no-reading", "the "+p.Window+" window of "+name+" has no reset time")
		return triggerReading{}, &d
	}
	tr := triggerReading{percent: *w.UsedPercent, resetsAt: w.ResetsAt, readAt: r.At}
	fresh := p.FreshWithin
	if fresh <= 0 {
		fresh = ReadingMaxAge
	}
	switch {
	case state == ReadingStale, now.Sub(r.At) > fresh:
		d := tr.hold("stale", "the reading of "+name+" is too old")
		return tr, &d
	case WindowResetPassed(w.ResetsAt, r.At, now, FailoverResetJitter):
		d := tr.hold("stale", "the "+p.Window+" window of "+name+" reset after the reading")
		return tr, &d
	}
	return tr, nil
}

func (t triggerReading) hold(reason, detail string) FailoverDecision {
	d := holdOf(reason, detail)
	pct := t.percent
	d.Percent, d.ReadAt, d.ResetsAt = &pct, t.readAt, t.resetsAt
	return d
}

func failoverDecision(p Failover, accounts map[string]Account, readings ReadingSource, st FailoverState, current string, now time.Time) FailoverDecision {
	if !accounts[current].Metered {
		return holdOf("no-reading", "the current account "+current+" is not metered")
	}
	tr, bad := readTrigger(p, accounts, readings, current, now)
	if bad != nil {
		return *bad
	}
	switch {
	case tr.percent < p.AtOrAbove:
		return tr.hold("below", "")
	case tr.resetsAt.Sub(now) <= p.ResetMoreThan:
		return tr.hold("near-reset", "")
	case inCooldown(p, st, true, now):
		return tr.hold("cooldown", "")
	}
	to, refused, unread := firstEligibleTarget(p, accounts, readings, st, current, now)
	if to == "" {
		d := tr.hold("no-target", refused)
		d.Unread = unread
		return d
	}
	switch {
	case st.Fault != "":
		return tr.hold("fault", st.Fault)
	case st.Busy:
		return tr.hold("busy", "")
	}
	d := tr.hold("", "")
	d.Kind, d.Reason, d.From, d.To = DecisionPropose, "failover", current, to
	return d
}

// inCooldown reports whether the last move is less than cooldown ago or, for a
// failover, the window's move budget is used. A failback is not a move away
// from the primary, so the budget does not count against it.
func inCooldown(p Failover, st FailoverState, counts bool, now time.Time) bool {
	if !st.LastMoveAt.IsZero() && now.Sub(st.LastMoveAt) < p.Cooldown {
		return true
	}
	return counts && p.MaxMovesPerWindow > 0 && st.MovesInWindow >= p.MaxMovesPerWindow
}

// firstEligibleTarget is the first account after the current one, in the order
// the policy lists them, that may take the scope: not held, its last move not
// ended in a fault, and, when metered, a fresh reading below the bar. With
// none it says why each was refused, with no figure in the text: a new text is
// a new line in the decision log. unread names those refused for want of a
// usable reading.
func firstEligibleTarget(p Failover, accounts map[string]Account, readings ReadingSource, st FailoverState, current string, now time.Time) (to, refused string, unread []string) {
	bar := float64(failoverTargetBar)
	if p.FailbackWhen == FailbackWhenBelow {
		bar = p.FailbackBelow
	}
	var why []string
	for _, name := range p.Accounts[accountIndex(p.Accounts, current)+1:] {
		acct, ok := accounts[name]
		reason := ""
		switch {
		case !ok:
			reason = "not declared"
		case st.HeldAccounts[name]:
			reason = "held"
		case st.TargetFault[name]:
			reason = "last move faulted"
		case acct.Metered:
			tr, bad := readTrigger(p, accounts, readings, name, now)
			switch {
			case bad != nil && bad.Reason == "stale":
				reason = "stale"
				unread = append(unread, name)
			case bad != nil:
				reason = "no reading"
				unread = append(unread, name)
			case tr.percent >= bar:
				reason = "too full"
			}
		}
		if reason == "" {
			return name, "", nil
		}
		why = append(why, name+": "+reason)
	}
	return "", strings.Join(why, "; "), unread
}

// failbackDue reports whether the way back to the primary may be proposed:
// not `failback.mode: none`, and `when` met. With `when: reset` the reset
// recorded at failover has to have come; with `when: below` a fresh reading
// of the primary has to be under the bar.
func failbackDue(p Failover, accounts map[string]Account, readings ReadingSource, st FailoverState, primary string, now time.Time) bool {
	if p.FailbackMode == FailbackNone {
		return false
	}
	if p.FailbackWhen == FailbackWhenBelow {
		tr, bad := readTrigger(p, accounts, readings, primary, now)
		return bad == nil && tr.percent < p.FailbackBelow
	}
	return !st.RecordedResetAt.IsZero() && !now.Before(st.RecordedResetAt)
}

func failbackDecision(p Failover, st FailoverState, current, primary string, now time.Time) FailoverDecision {
	switch {
	case st.HeldAccounts[primary]:
		return holdOf("no-target", "the primary account "+primary+" is held")
	case inCooldown(p, st, false, now):
		return holdOf("cooldown", "")
	case st.Fault != "":
		return holdOf("fault", st.Fault)
	case st.Busy:
		return holdOf("busy", "")
	}
	return FailoverDecision{Kind: DecisionPropose, Reason: "failback", From: current, To: primary}
}

// FailoverResetJitter is the tolerance the evaluator gives WindowResetPassed:
// resets_at jitters by up to a second across reads.
const FailoverResetJitter = time.Second

// WindowResetPassed reports whether a window's reset time has come since the
// reading was taken: the reading is of the window before the reset, so its
// figure is never current. tolerance absorbs the one-second jitter of
// resets_at across reads; zero compares exactly. A zero readAt counts as
// taken before the reset.
func WindowResetPassed(resetsAt, readAt, now time.Time, tolerance time.Duration) bool {
	return !resetsAt.IsZero() && !now.Before(resetsAt.Add(tolerance)) && readAt.Before(resetsAt)
}
