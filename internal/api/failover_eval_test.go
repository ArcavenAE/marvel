package api

import (
	"strings"
	"testing"
	"time"
)

// Fixtures for the evaluator: a primary metered login, a second metered one
// and an unmetered one, a policy over [ultra-a, enterprise], and a readings
// store the cases write into on a fixed clock.

var evalNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func evalAccounts() map[string]Account {
	return map[string]Account{
		"ultra-a":    {Name: "ultra-a", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/ultra-a"}, Metered: true},
		"ultra-b":    {Name: "ultra-b", Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/ultra-b"}, Metered: true},
		"enterprise": {Name: "enterprise", Harness: "claude", Metered: false},
	}
}

func evalPolicy() Failover {
	return Failover{
		Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: FailoverModeDryRun,
		Team: "alpha", Accounts: []string{"ultra-a", "enterprise"}, Action: FailoverActionRelogin,
		Window: "seven_day", AtOrAbove: 90, ResetMoreThan: 12 * time.Hour, FreshWithin: 15 * time.Minute,
		FailbackMode: FailbackAlert, FailbackWhen: FailbackWhenReset, FailbackBelow: 50,
		Cooldown: 12 * time.Hour, MaxMovesPerWindow: 1,
	}
}

// put records a reading of one window of a declared account, taken age ago.
func put(t *testing.T, r *AccountReadings, a Account, window string, pct float64, resets time.Time, age time.Duration) {
	t.Helper()
	w := AccountWindow{Name: window, UsedPercent: &pct, ResetsAt: resets}
	if !r.Record(a.AccountKey(), []AccountWindow{w}, "ws/seat", evalNow.Add(-age)) {
		t.Fatalf("reading of %s was not stored", a.Name)
	}
}

func eval(p Failover, r *AccountReadings, st FailoverState) FailoverDecision {
	return EvaluateFailover(p, evalAccounts(), r, st, evalNow)
}

// Every row of design section 4's table, in the failover direction, from one
// fixture each. A stale 92% is `hold: stale` and never a proposal.
func TestEvaluatorGivesEachRowOfTheDecisionTable(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	near := evalNow.Add(6 * time.Hour)
	for _, c := range []struct {
		name   string
		policy func(*Failover)
		setup  func(*testing.T, *AccountReadings)
		state  FailoverState
		want   string
	}{
		{"no reading at all", nil, func(*testing.T, *AccountReadings) {}, FailoverState{}, "hold: no-reading"},
		{"fresh and over the bar with a far reset", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{}, "propose: failover"},
		{"over the bar with the reset near", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, near, time.Minute)
		}, FailoverState{}, "hold: near-reset"},
		{"below the bar", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 50, far, time.Minute)
		}, FailoverState{}, "hold: below"},
		{"a stale 92 percent", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 92, far, 20*time.Minute)
		}, FailoverState{}, "hold: stale"},
		{"a reading older than fresh_within but inside the daemon's own age", func(p *Failover) { p.FreshWithin = 5 * time.Minute }, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, 10*time.Minute)
		}, FailoverState{}, "hold: stale"},
		{"the reading has no trigger window", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "five_hour", 95, far, time.Minute)
		}, FailoverState{}, "hold: no-reading"},
		{"the trigger window has no reset time", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, time.Time{}, time.Minute)
		}, FailoverState{}, "hold: no-reading"},
		{"inside the cooldown", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{LastMoveAt: evalNow.Add(-time.Hour)}, "hold: cooldown"},
		{"the window's move budget is used", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{LastMoveAt: evalNow.Add(-48 * time.Hour), MovesInWindow: 1}, "hold: cooldown"},
		{"the only target is held", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{HeldAccounts: map[string]bool{"enterprise": true}}, "hold: no-target"},
		{"the only target's last move ended in a fault", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{TargetFault: map[string]bool{"enterprise": true}}, "hold: no-target"},
		{"a metered target with no reading", func(p *Failover) { p.Accounts = []string{"ultra-a", "ultra-b"} }, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{}, "hold: no-target"},
		{"a metered target over the 80 percent default bar", func(p *Failover) { p.Accounts = []string{"ultra-a", "ultra-b"} }, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
			put(t, r, evalAccounts()["ultra-b"], "seven_day", 85, far, time.Minute)
		}, FailoverState{}, "hold: no-target"},
		{"a metered target below the bar", func(p *Failover) { p.Accounts = []string{"ultra-a", "ultra-b"} }, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
			put(t, r, evalAccounts()["ultra-b"], "seven_day", 40, far, time.Minute)
		}, FailoverState{}, "propose: failover"},
		{"a fault state", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{Fault: "both teams live"}, "hold: fault"},
		{"a move in progress", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{Busy: true}, "hold: busy"},
		{"a held policy is checked before every other row", nil, func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		}, FailoverState{Held: true}, "hold: held"},
	} {
		p := evalPolicy()
		if c.policy != nil {
			c.policy(&p)
		}
		r := NewAccountReadings()
		c.setup(t, r)
		if got := eval(p, r, c.state).String(); got != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, got, c.want)
		}
	}
}

// A proposal says what it would do: from, to, and the reading it used.
func TestAProposalNamesTheMoveAndTheReadingItUsed(t *testing.T) {
	t.Parallel()
	r := NewAccountReadings()
	far := evalNow.Add(3 * 24 * time.Hour)
	put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, 2*time.Minute)
	d := eval(evalPolicy(), r, FailoverState{})
	if d.Kind != DecisionPropose || d.From != "ultra-a" || d.To != "enterprise" {
		t.Fatalf("decision = %+v, want a proposal from ultra-a to enterprise", d)
	}
	if d.Percent == nil || *d.Percent != 95 || !d.ResetsAt.Equal(far) || !d.ReadAt.Equal(evalNow.Add(-2*time.Minute)) {
		t.Errorf("reading used = %v at %v resetting %v, want 95 read 2m ago resetting %v", d.Percent, d.ReadAt, d.ResetsAt, far)
	}
}

// The mode decides what a person may do with a proposal, not whether the
// evaluator proposes: dry-run and enabled give the same decision.
func TestDryRunAndEnabledGiveTheSameDecision(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	for _, mode := range []string{FailoverModeDryRun, FailoverModeEnabled} {
		p := evalPolicy()
		p.Mode = mode
		r := NewAccountReadings()
		put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		if got := eval(p, r, FailoverState{}).String(); got != "propose: failover" {
			t.Errorf("mode %s: decision = %q, want propose: failover", mode, got)
		}
	}
}

// A reading whose window reset has passed since it was read says nothing about
// the window now: it is stale, never a proposal, however fresh by age
// (director ruling 2026-12-04, from the stale RESETS finding).
func TestAReadingWhoseResetHasPassedIsStaleNeverAProposal(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		resets time.Time
		want   string
	}{
		{"the reset passed a minute ago", evalNow.Add(-time.Minute), "hold: stale"},
		{"the reset passed two seconds ago", evalNow.Add(-2 * time.Second), "hold: stale"},
		{"the reset passed half a second ago, inside the jitter", evalNow.Add(-500 * time.Millisecond), "hold: near-reset"},
	} {
		r := NewAccountReadings()
		put(t, r, evalAccounts()["ultra-a"], "seven_day", 92, c.resets, 2*time.Minute)
		if got := eval(evalPolicy(), r, FailoverState{}).String(); got != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWindowResetPassed(t *testing.T) {
	t.Parallel()
	read := evalNow.Add(-2 * time.Minute)
	for _, c := range []struct {
		name      string
		resets    time.Time
		readAt    time.Time
		tolerance time.Duration
		want      bool
	}{
		{"reset in the future", evalNow.Add(time.Hour), read, 0, false},
		{"reset passed since the reading", evalNow.Add(-time.Minute), read, 0, true},
		{"reset exactly now, no tolerance", evalNow, read, 0, true},
		{"reset 500ms ago inside a 1s tolerance", evalNow.Add(-500 * time.Millisecond), read, time.Second, false},
		{"reset 2s ago past a 1s tolerance", evalNow.Add(-2 * time.Second), read, time.Second, true},
		{"reset before the reading was taken", evalNow.Add(-time.Hour), read, 0, false},
		// A reading taken at the reset time is already of the new window, so the reset has not passed since it.
		{"reading taken exactly at the reset time, no tolerance", evalNow.Add(-time.Minute), evalNow.Add(-time.Minute), 0, false},
		{"reading taken inside the tolerance after the reset", evalNow.Add(-2 * time.Second), evalNow.Add(-1500 * time.Millisecond), time.Second, false},
		{"reset one nanosecond short of a 1s tolerance", evalNow.Add(-time.Second + time.Nanosecond), read, time.Second, false},
		{"reading taken one nanosecond before the reset", evalNow.Add(-time.Minute), evalNow.Add(-time.Minute - time.Nanosecond), 0, true},
		{"reading taken 400ms after the reset, inside a 1s tolerance", evalNow.Add(-2 * time.Second), evalNow.Add(-1600 * time.Millisecond), time.Second, false},
		{"reading taken exactly a tolerance after the reset", evalNow.Add(-2 * time.Second), evalNow.Add(-time.Second), time.Second, false},
		{"no reset time", time.Time{}, read, 0, false},
	} {
		if got := WindowResetPassed(c.resets, c.readAt, evalNow, c.tolerance); got != c.want {
			t.Errorf("%s: WindowResetPassed = %v, want %v", c.name, got, c.want)
		}
	}
}

// Only an enabled or dry-run policy is live. A disabled one is not evaluated:
// it never proposes, at any reading (director, belt and braces after FO3).
func TestADisabledPolicyIsNotEvaluated(t *testing.T) {
	t.Parallel()
	r := NewAccountReadings()
	put(t, r, evalAccounts()["ultra-a"], "seven_day", 99, evalNow.Add(3*24*time.Hour), time.Minute)
	p := evalPolicy()
	p.Enabled = false
	d := eval(p, r, FailoverState{})
	if d.Kind != DecisionDisabled || d.String() != "disabled" {
		t.Errorf("a disabled policy gave %+v (%q), want the decision disabled", d, d.String())
	}
}

// A policy on its primary has nothing to fail back from, and a policy off its
// primary is judged for failback: with `when: reset` the recorded reset has to
// have come; with `when: below` the primary's fresh reading has to be under
// the bar; `failback.mode: none` never proposes the way back.
func TestFailbackRows(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	ultra := evalAccounts()["ultra-a"]
	for _, c := range []struct {
		name   string
		policy func(*Failover)
		setup  func(*testing.T, *AccountReadings)
		state  FailoverState
		want   string
	}{
		{
			"when reset, the recorded reset has come", nil, func(*testing.T, *AccountReadings) {},
			FailoverState{Current: "enterprise", RecordedResetAt: evalNow.Add(-time.Minute)},
			"propose: failback",
		},
		{
			"when reset, the recorded reset is ahead", nil, func(*testing.T, *AccountReadings) {},
			FailoverState{Current: "enterprise", RecordedResetAt: evalNow.Add(time.Hour)},
			"hold: failback-wait",
		},
		{
			"when reset, no recorded reset", nil, func(*testing.T, *AccountReadings) {},
			FailoverState{Current: "enterprise"},
			"hold: failback-wait",
		},
		{"when below, the primary reads under the bar", func(p *Failover) { p.FailbackWhen = FailbackWhenBelow }, func(t *testing.T, r *AccountReadings) {
			put(t, r, ultra, "seven_day", 40, far, time.Minute)
		}, FailoverState{Current: "enterprise"}, "propose: failback"},
		{"when below, the primary reads over the bar", func(p *Failover) { p.FailbackWhen = FailbackWhenBelow }, func(t *testing.T, r *AccountReadings) {
			put(t, r, ultra, "seven_day", 60, far, time.Minute)
		}, FailoverState{Current: "enterprise"}, "hold: failback-wait"},
		{"when below, the primary reading is stale", func(p *Failover) { p.FailbackWhen = FailbackWhenBelow }, func(t *testing.T, r *AccountReadings) {
			put(t, r, ultra, "seven_day", 40, far, 20*time.Minute)
		}, FailoverState{Current: "enterprise"}, "hold: failback-wait"},
		{
			"failback none never proposes the way back", func(p *Failover) { p.FailbackMode = FailbackNone }, func(*testing.T, *AccountReadings) {},
			FailoverState{Current: "enterprise", RecordedResetAt: evalNow.Add(-time.Minute)},
			"hold: failback-wait",
		},
	} {
		p := evalPolicy()
		if c.policy != nil {
			c.policy(&p)
		}
		r := NewAccountReadings()
		c.setup(t, r)
		d := eval(p, r, c.state)
		if d.String() != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, d.String(), c.want)
		}
		if c.want == "propose: failback" && (d.From != "enterprise" || d.To != "ultra-a") {
			t.Errorf("%s: moves %s to %s, want enterprise to ultra-a", c.name, d.From, d.To)
		}
	}
}

// The boundaries of design section 4, each from a case on the line and a case
// one step past it. The reading of the words, which the design table gets
// from "at or above", "more than", "older than" and "less than ... ago":
// exactly at_or_above acts; a reset exactly reset_more_than away is near;
// a reading exactly fresh_within old is fresh; a move exactly cooldown ago is
// out of the cooldown.
func TestEvaluatorBoundaries(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	for _, c := range []struct {
		name   string
		pct    float64
		resets time.Time
		age    time.Duration
		state  FailoverState
		want   string
	}{
		{"exactly at the bar", 90, far, time.Minute, FailoverState{}, "propose: failover"},
		{"just under the bar", 89.9, far, time.Minute, FailoverState{}, "hold: below"},
		{"the reset exactly reset_more_than away", 95, evalNow.Add(12 * time.Hour), time.Minute, FailoverState{}, "hold: near-reset"},
		{"the reset a second past reset_more_than", 95, evalNow.Add(12*time.Hour + time.Second), time.Minute, FailoverState{}, "propose: failover"},
		{"the reading exactly fresh_within old", 95, far, 15 * time.Minute, FailoverState{}, "propose: failover"},
		{"the reading a second past fresh_within", 95, far, 15*time.Minute + time.Second, FailoverState{}, "hold: stale"},
		{"the last move exactly cooldown ago", 95, far, time.Minute, FailoverState{LastMoveAt: evalNow.Add(-12 * time.Hour)}, "propose: failover"},
		{"the last move a second inside the cooldown", 95, far, time.Minute, FailoverState{LastMoveAt: evalNow.Add(-12*time.Hour + time.Second)}, "hold: cooldown"},
		{"the reset exactly the jitter ago", 92, evalNow.Add(-FailoverResetJitter), 2 * time.Minute, FailoverState{}, "hold: stale"},
		{"the reset just inside the jitter", 92, evalNow.Add(-FailoverResetJitter + time.Millisecond), 2 * time.Minute, FailoverState{}, "hold: near-reset"},
	} {
		r := NewAccountReadings()
		put(t, r, evalAccounts()["ultra-a"], "seven_day", c.pct, c.resets, c.age)
		if got := eval(evalPolicy(), r, c.state).String(); got != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, got, c.want)
		}
	}
}

// The jitter is one second, written once: the evaluator tolerates it, and the
// budgets rows and window events, which call WindowResetPassed with zero, do
// not.
func TestTheResetJitterIsOneSecond(t *testing.T) {
	t.Parallel()
	if FailoverResetJitter != time.Second {
		t.Errorf("FailoverResetJitter = %v, want 1s", FailoverResetJitter)
	}
	read := evalNow.Add(-2 * time.Minute)
	if !WindowResetPassed(evalNow.Add(-time.Second), read, evalNow, time.Second) {
		t.Error("a reset exactly the tolerance ago has passed: now is resets_at plus the tolerance")
	}
	if WindowResetPassed(evalNow.Add(-time.Second+time.Millisecond), read, evalNow, time.Second) {
		t.Error("a reset a millisecond inside the tolerance has not passed")
	}
}

// A metered target needs a fresh reading below failback.below, or below 80
// percent when failback is not `below` (design section 4, no-target). The
// fixture policy carries below=50 under `when: reset` on purpose: an evaluator
// that read the bar from failback.below there would refuse the 70.
func TestTheTargetBarFollowsFailbackWhen(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	for _, c := range []struct {
		name   string
		policy func(*Failover)
		pct    float64
		age    time.Duration
		want   string
	}{
		{"when reset, a target at 70 is under the 80 default", nil, 70, time.Minute, "propose: failover"},
		{"when reset, a target at 79.9", nil, 79.9, time.Minute, "propose: failover"},
		{"when reset, a target exactly at 80", nil, 80, time.Minute, "hold: no-target"},
		{"when below with below=50, a target at 70", func(p *Failover) { p.FailbackWhen = FailbackWhenBelow }, 70, time.Minute, "hold: no-target"},
		{"when below with below=50, a target at 49.9", func(p *Failover) { p.FailbackWhen = FailbackWhenBelow }, 49.9, time.Minute, "propose: failover"},
		{"when below with below=50, a target exactly at 50", func(p *Failover) { p.FailbackWhen = FailbackWhenBelow }, 50, time.Minute, "hold: no-target"},
		{"a target reading that is stale", nil, 40, 20 * time.Minute, "hold: no-target"},
	} {
		p := evalPolicy()
		p.Accounts = []string{"ultra-a", "ultra-b"}
		if c.policy != nil {
			c.policy(&p)
		}
		r := NewAccountReadings()
		put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		put(t, r, evalAccounts()["ultra-b"], "seven_day", c.pct, far, c.age)
		if got := eval(p, r, FailoverState{}).String(); got != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, got, c.want)
		}
	}
}

// With three accounts the target is the first later account that is eligible,
// in the order the policy lists them.
func TestTheTargetIsTheFirstEligibleLaterAccount(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	for _, c := range []struct {
		name  string
		setup func(*testing.T, *AccountReadings)
		state FailoverState
		to    string
	}{
		{"the middle account has no reading", func(*testing.T, *AccountReadings) {}, FailoverState{}, "enterprise"},
		{"the middle account is over the bar", func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-b"], "seven_day", 85, far, time.Minute)
		}, FailoverState{}, "enterprise"},
		{"the middle account is held", func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-b"], "seven_day", 40, far, time.Minute)
		}, FailoverState{HeldAccounts: map[string]bool{"ultra-b": true}}, "enterprise"},
		{"the middle account's last move ended in a fault", func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-b"], "seven_day", 40, far, time.Minute)
		}, FailoverState{TargetFault: map[string]bool{"ultra-b": true}}, "enterprise"},
		{"the middle account is eligible", func(t *testing.T, r *AccountReadings) {
			put(t, r, evalAccounts()["ultra-b"], "seven_day", 40, far, time.Minute)
		}, FailoverState{}, "ultra-b"},
	} {
		p := evalPolicy()
		p.Accounts = []string{"ultra-a", "ultra-b", "enterprise"}
		r := NewAccountReadings()
		put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, far, time.Minute)
		c.setup(t, r)
		d := eval(p, r, FailoverState{HeldAccounts: c.state.HeldAccounts, TargetFault: c.state.TargetFault})
		if d.String() != "propose: failover" || d.From != "ultra-a" || d.To != c.to {
			t.Errorf("%s: decision = %q from %q to %q, want propose: failover from ultra-a to %s", c.name, d.String(), d.From, d.To, c.to)
		}
	}
}

// The order of the rows when more than one holds: a hold on the policy comes
// first, and a missing reading of the current account comes before a fault or
// a move in progress, because marvel never acts, or reports a state, on an
// account it has not read (design section 4, "Never").
func TestHoldAndFaultOrderWithNoReading(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		state FailoverState
		want  string
	}{
		{"held with no reading", FailoverState{Held: true}, "hold: held"},
		{"a fault with no reading", FailoverState{Fault: "both teams live"}, "hold: no-reading"},
		{"a move in progress with no reading", FailoverState{Busy: true}, "hold: no-reading"},
	} {
		if got := eval(evalPolicy(), NewAccountReadings(), c.state).String(); got != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, got, c.want)
		}
	}
}

// Failback judges cooldown, fault, busy and held the way failover does, and a
// failback is not a move away from the primary, so the window's move budget
// does not count against it.
func TestFailbackHonoursTheSameHolds(t *testing.T) {
	t.Parallel()
	due := evalNow.Add(-time.Minute)
	for _, c := range []struct {
		name  string
		state FailoverState
		want  string
	}{
		{"inside the cooldown", FailoverState{Current: "enterprise", RecordedResetAt: due, LastMoveAt: evalNow.Add(-time.Hour)}, "hold: cooldown"},
		{"exactly cooldown after the move", FailoverState{Current: "enterprise", RecordedResetAt: due, LastMoveAt: evalNow.Add(-12 * time.Hour)}, "propose: failback"},
		{"a fault", FailoverState{Current: "enterprise", RecordedResetAt: due, Fault: "a move left part done"}, "hold: fault"},
		{"a move in progress", FailoverState{Current: "enterprise", RecordedResetAt: due, Busy: true}, "hold: busy"},
		{"a hold on the policy", FailoverState{Current: "enterprise", RecordedResetAt: due, Held: true}, "hold: held"},
		{"the move budget used", FailoverState{Current: "enterprise", RecordedResetAt: due, LastMoveAt: evalNow.Add(-48 * time.Hour), MovesInWindow: 1}, "propose: failback"},
	} {
		if got := eval(evalPolicy(), NewAccountReadings(), c.state).String(); got != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, got, c.want)
		}
	}
}

// A trigger window with no reset time is held as no-reading, and the Detail
// says which of the two causes it is: a reading with no seven_day window and
// a seven_day window with no reset time look the same in the reason, and a
// person reading `describe failover` must be able to tell them apart.
func TestNoResetTimeIsLabeledInTheDetail(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	noReset := NewAccountReadings()
	put(t, noReset, evalAccounts()["ultra-a"], "seven_day", 95, time.Time{}, time.Minute)
	noWindow := NewAccountReadings()
	put(t, noWindow, evalAccounts()["ultra-a"], "five_hour", 95, far, time.Minute)

	a := eval(evalPolicy(), noReset, FailoverState{})
	b := eval(evalPolicy(), noWindow, FailoverState{})
	if a.String() != "hold: no-reading" || b.String() != "hold: no-reading" {
		t.Fatalf("decisions = %q and %q, want hold: no-reading for both", a.String(), b.String())
	}
	if !strings.Contains(a.Detail, "no reset time") {
		t.Errorf("a window with no reset time: Detail = %q, want it to say no reset time", a.Detail)
	}
	if strings.Contains(b.Detail, "no reset time") || b.Detail == "" {
		t.Errorf("a reading with no trigger window: Detail = %q, want its own label", b.Detail)
	}
}

// A failback onto an account-held primary does not run. Section 2.1 reads two
// ways on whether a hold on an account stops a move onto it only as a failover
// target or as a failback target too; the chosen reading is the conservative
// one: no move onto a held account, failback included. It shows as
// `hold: no-target`, the label 2.1 gives an account hold, and `hold: held` is
// kept for a hold on the policy.
func TestFailbackOntoAnAccountHeldPrimaryIsNoTarget(t *testing.T) {
	t.Parallel()
	st := FailoverState{
		Current: "enterprise", RecordedResetAt: evalNow.Add(-time.Minute),
		HeldAccounts: map[string]bool{"ultra-a": true},
	}
	if got := eval(evalPolicy(), NewAccountReadings(), st).String(); got != "hold: no-target" {
		t.Errorf("failback onto a held primary: decision = %q, want hold: no-target", got)
	}
	st.HeldAccounts = map[string]bool{"ultra-b": true}
	if got := eval(evalPolicy(), NewAccountReadings(), st).String(); got != "propose: failback" {
		t.Errorf("a hold on an account the failback does not touch: decision = %q, want propose: failback", got)
	}
	st.HeldAccounts = nil
	st.Held = true
	if got := eval(evalPolicy(), NewAccountReadings(), st).String(); got != "hold: held" {
		t.Errorf("a hold on the policy: decision = %q, want hold: held", got)
	}
}

// When two reasons hold at once in a failback, the row read first wins, in the
// order failover reads its rows: whether the failback is due (failback-wait),
// then the cooldown, then a fault, then a move in progress.
func TestFailbackRowOrder(t *testing.T) {
	t.Parallel()
	due := evalNow.Add(-time.Minute)
	notDue := evalNow.Add(time.Hour)
	inCooldown := evalNow.Add(-time.Hour)
	for _, c := range []struct {
		name  string
		state FailoverState
		want  string
	}{
		{"cooldown and not due", FailoverState{Current: "enterprise", RecordedResetAt: notDue, LastMoveAt: inCooldown}, "hold: failback-wait"},
		{"cooldown and a fault", FailoverState{Current: "enterprise", RecordedResetAt: due, LastMoveAt: inCooldown, Fault: "a move left part done"}, "hold: cooldown"},
		{"not due and a fault", FailoverState{Current: "enterprise", RecordedResetAt: notDue, Fault: "a move left part done"}, "hold: failback-wait"},
		{"a fault and a move in progress", FailoverState{Current: "enterprise", RecordedResetAt: due, Fault: "a move left part done", Busy: true}, "hold: fault"},
		{"a hold on the policy and every other reason", FailoverState{Current: "enterprise", RecordedResetAt: notDue, LastMoveAt: inCooldown, Fault: "x", Busy: true, Held: true}, "hold: held"},
	} {
		if got := eval(evalPolicy(), NewAccountReadings(), c.state).String(); got != c.want {
			t.Errorf("%s: decision = %q, want %q", c.name, got, c.want)
		}
	}
}

// A second failover, from the account the first one moved to onward, is a
// move away from the primary too and counts against max_moves_per_window.
func TestASecondFailoverCountsAgainstTheMoveBudget(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	for _, c := range []struct {
		name  string
		max   int
		moves int
		want  string
		to    string
	}{
		{"one move allowed, one made", 1, 1, "hold: cooldown", ""},
		{"two moves allowed, one made", 2, 1, "propose: failover", "enterprise"},
		{"two moves allowed, two made", 2, 2, "hold: cooldown", ""},
	} {
		p := evalPolicy()
		p.Accounts = []string{"ultra-a", "ultra-b", "enterprise"}
		p.MaxMovesPerWindow = c.max
		r := NewAccountReadings()
		put(t, r, evalAccounts()["ultra-b"], "seven_day", 95, far, time.Minute)
		st := FailoverState{Current: "ultra-b", LastMoveAt: evalNow.Add(-48 * time.Hour), MovesInWindow: c.moves}
		d := eval(p, r, st)
		if d.String() != c.want || d.To != c.to {
			t.Errorf("%s: decision = %q to %q, want %q to %q", c.name, d.String(), d.To, c.want, c.to)
		}
		if c.want == "propose: failover" && d.From != "ultra-b" {
			t.Errorf("%s: moves from %q, want ultra-b", c.name, d.From)
		}
	}
}

// A failback that is due is read before the failover rows of a scope on a
// middle account: with accounts [ultra-a, ultra-b, enterprise] on ultra-b over
// the bar, a reset recorded a minute ago moves the scope back to the primary,
// not forward to enterprise.
func TestADueFailbackBeatsAFailoverFromAMiddleAccount(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	p := evalPolicy()
	p.Accounts = []string{"ultra-a", "ultra-b", "enterprise"}
	r := NewAccountReadings()
	put(t, r, evalAccounts()["ultra-b"], "seven_day", 95, far, time.Minute)
	st := FailoverState{Current: "ultra-b", RecordedResetAt: evalNow.Add(-time.Minute)}
	d := eval(p, r, st)
	if d.String() != "propose: failback" || d.From != "ultra-b" || d.To != "ultra-a" {
		t.Errorf("decision = %q from %q to %q, want propose: failback from ultra-b to ultra-a", d.String(), d.From, d.To)
	}
}

// A policy whose primary is not metered has no reading to trigger on: it holds
// as no-reading, and the Detail says the account is not metered, so a person
// does not look for a missing reading.
func TestAnUnmeteredPrimaryHoldsAsNoReading(t *testing.T) {
	t.Parallel()
	p := evalPolicy()
	p.Accounts = []string{"enterprise", "ultra-a"}
	d := eval(p, NewAccountReadings(), FailoverState{})
	if d.String() != "hold: no-reading" {
		t.Errorf("decision = %q, want hold: no-reading", d.String())
	}
	if !strings.Contains(d.Detail, "not metered") {
		t.Errorf("Detail = %q, want it to say the account is not metered", d.Detail)
	}
}

// Reading 6 of the design (section 4): a failback that is not due leaves the
// failover rows in force when the current account is metered AND has a later
// account, and otherwise shows hold: failback-wait. canFailOver joins the two
// halves with an AND, so each half has its own case: the first has a metered
// account with no later one, the second an unmetered account with a later one.

// The current account is metered but is the last of the list, so there is
// nowhere to fail over to and the decision is failback-wait. A reading of it at
// 95%, fresh and far from its reset, must not change that.
func TestFailbackWaitWhenTheCurrentAccountIsMeteredButLast(t *testing.T) {
	t.Parallel()
	p := evalPolicy()
	p.Accounts = []string{"ultra-a", "ultra-b"}
	r := NewAccountReadings()
	put(t, r, evalAccounts()["ultra-b"], "seven_day", 95, evalNow.Add(3*24*time.Hour), time.Minute)
	d := eval(p, r, FailoverState{Current: "ultra-b"})
	if d.String() != "hold: failback-wait" {
		t.Errorf("decision = %q, want hold: failback-wait: ultra-b is the last account, so it has no later one to move to", d.String())
	}
}

// The current account has a later account but is not metered, so it sends no
// reading to trigger on and the decision is failback-wait, not a failover row.
func TestFailbackWaitWhenTheCurrentAccountHasALaterOneButIsNotMetered(t *testing.T) {
	t.Parallel()
	p := evalPolicy()
	p.Accounts = []string{"ultra-a", "enterprise", "ultra-b"}
	d := eval(p, NewAccountReadings(), FailoverState{Current: "enterprise"})
	if d.String() != "hold: failback-wait" {
		t.Errorf("decision = %q, want hold: failback-wait: enterprise is unmetered, so it has no trigger to read", d.String())
	}
}

// The tolerance applies to the reset side only: whether the reading came before
// the reset is decided by readAt against resetsAt, whatever the tolerance.
func TestWindowResetPassedReadSideIgnoresTolerance(t *testing.T) {
	t.Parallel()
	resets := evalNow.Add(-time.Minute)
	for _, tol := range []time.Duration{0, time.Nanosecond, time.Second} {
		for _, d := range []time.Duration{
			-time.Nanosecond, 0, time.Nanosecond, tol / 2, tol - time.Nanosecond, tol, tol + time.Nanosecond,
		} {
			readAt := resets.Add(d)
			want := readAt.Before(resets)
			if got := WindowResetPassed(resets, readAt, evalNow, tol); got != want {
				t.Errorf("tolerance %v, reading %v from the reset: WindowResetPassed = %v, want %v", tol, d, got, want)
			}
		}
	}
}

// The now side is compared at full resolution, and a reading with no time was
// not taken after the reset.
func TestWindowResetPassedNowResolutionAndZeroReadTime(t *testing.T) {
	t.Parallel()
	if !WindowResetPassed(evalNow.Add(100*time.Millisecond), evalNow.Add(-time.Minute), evalNow.Add(300*time.Millisecond), 0) {
		t.Error("now 200ms past a reset that is not on a whole second: want true")
	}
	if !WindowResetPassed(evalNow.Add(100*time.Millisecond+500*time.Nanosecond), evalNow.Add(-time.Minute), evalNow.Add(100*time.Millisecond+700*time.Nanosecond), 0) {
		t.Error("now 200ns past a reset with a sub-millisecond part: want true")
	}
	r := evalNow.Add(123456787 * time.Nanosecond)
	if !WindowResetPassed(r, evalNow.Add(-time.Minute), r.Add(time.Nanosecond), 0) {
		t.Error("now one nanosecond past a reset off every decimal grain: want true")
	}
	if WindowResetPassed(r, evalNow.Add(-time.Minute), r.Add(-time.Nanosecond), 0) {
		t.Error("now one nanosecond short of a reset off every decimal grain: want false")
	}
	if !WindowResetPassed(evalNow.Add(-time.Minute), time.Time{}, evalNow, 0) {
		t.Error("zero reading time: want true")
	}
}

// `hold: no-target` says why each later account was refused, with no figure in
// it: a line is written when the text changes.
func TestEvaluatorNoTargetSaysWhyEachTargetWasRefused(t *testing.T) {
	t.Parallel()
	far := evalNow.Add(3 * 24 * time.Hour)
	accounts := evalAccounts()
	for _, name := range []string{"b-held", "b-none", "b-old", "b-full", "b-fault"} {
		accounts[name] = Account{Name: name, Harness: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/" + name}, Metered: true}
	}
	p := evalPolicy()
	p.Accounts = []string{"ultra-a", "b-held", "b-none", "b-old", "b-full", "b-fault"}
	r := NewAccountReadings()
	put(t, r, accounts["ultra-a"], "seven_day", 95, far, time.Minute)
	put(t, r, accounts["b-old"], "seven_day", 10, far, 20*time.Minute)
	put(t, r, accounts["b-full"], "seven_day", 85, far, time.Minute)
	st := FailoverState{HeldAccounts: map[string]bool{"b-held": true}, TargetFault: map[string]bool{"b-fault": true}}

	got := EvaluateFailover(p, accounts, r, st, evalNow)
	want := "b-held: held; b-none: no reading; b-old: stale; b-full: too full; b-fault: last move faulted"
	if got.String() != "hold: no-target" || got.Detail != want {
		t.Errorf("decision = %q detail %q, want hold: no-target with %q", got.String(), got.Detail, want)
	}
}
