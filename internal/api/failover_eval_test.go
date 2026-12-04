package api

import (
	"os"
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

// The one definition of a passed reset serves the evaluator, the budgets rows
// and the window events: they carry no copy of it.
func TestThePassedResetCheckIsNotCopied(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"../daemon/account_rows.go", "../daemon/account_events.go"} {
		src := readSource(t, file)
		if strings.Contains(src, "!now.Before(w.ResetsAt) && reading.At.Before(w.ResetsAt)") ||
			strings.Contains(src, "!now.Before(w.ResetsAt) && readAt.Before(w.ResetsAt)") {
			t.Errorf("%s still spells the passed-reset check out; it must call api.WindowResetPassed", file)
		}
		if !strings.Contains(src, "api.WindowResetPassed(") {
			t.Errorf("%s does not call api.WindowResetPassed", file)
		}
	}
}

func readSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
