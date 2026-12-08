package api

import (
	"path/filepath"
	"testing"
	"time"
)

// The account override record, the env it gives a fresh seat, and the holds
// (I-1104 FO5, design sections 2.1 and 5.1). Nothing here moves a seat: the
// override is a record, and its env is read when a seat is spawned.

var overrideAt = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func alphaOverride(roles ...string) *FailoverOverride {
	return &FailoverOverride{
		Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", Roles: roles,
		From: "ultra-a", To: "ultra-b", ResetAt: overrideAt.Add(48 * time.Hour),
		RecordPath: "failover/alpha-off-ultra/before.json", SetAt: overrideAt,
	}
}

func storeWithPolicy(t *testing.T) *Store {
	t.Helper()
	s := NewStore()
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return s
}

func TestAnOverrideIsStoredAndListed(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	if err := s.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatalf("put: %v", err)
	}
	got := s.ListFailoverOverrides()
	if len(got) != 1 {
		t.Fatalf("overrides = %+v, want one", got)
	}
	o := got[0]
	if o.Key() != "demo/alpha-off-ultra" || o.From != "ultra-a" || o.To != "ultra-b" || !o.ResetAt.Equal(overrideAt.Add(48*time.Hour)) {
		t.Errorf("override = %+v", o)
	}
}

func TestOneOverridePerPolicyAndAReplacementKeepsOne(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	if err := s.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatal(err)
	}
	second := alphaOverride()
	second.To = "enterprise"
	if err := s.PutFailoverOverride(second); err != nil {
		t.Fatal(err)
	}
	got := s.ListFailoverOverrides()
	if len(got) != 1 || got[0].To != "enterprise" {
		t.Fatalf("overrides = %+v, want one, on enterprise", got)
	}
}

func TestAnOverrideSurvivesAnApplyThatOmitsItsPolicy(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	if err := s.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatal(err)
	}
	// A later apply of the workspace with no failovers section: the policy goes
	// disabled, and the override stays until a person clears it.
	m, err := ParseManifestBytes([]byte(failoverBase))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := s.ListFailoverOverrides(); len(got) != 1 {
		t.Fatalf("overrides after an apply = %+v, want the one kept", got)
	}
	// And an apply that names the policy again.
	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatal(err)
	}
	if got := s.ListFailoverOverrides(); len(got) != 1 {
		t.Fatalf("overrides after a second apply = %+v, want the one kept", got)
	}
}

func TestClearRemovesTheOverrideAndSaysWhetherThereWasOne(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	if err := s.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatal(err)
	}
	was, err := s.ClearFailoverOverride("demo", "alpha-off-ultra")
	if err != nil || !was {
		t.Fatalf("clear = %v, %v; want true, nil", was, err)
	}
	if got := s.ListFailoverOverrides(); len(got) != 0 {
		t.Errorf("overrides after clear = %+v", got)
	}
	was, err = s.ClearFailoverOverride("demo", "alpha-off-ultra")
	if err != nil || was {
		t.Errorf("second clear = %v, %v; want false, nil", was, err)
	}
}

func TestAnOverrideAndAHoldSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := mustFailovers(t, goodPolicy).Apply(s1); err != nil {
		t.Fatal(err)
	}
	if err := s1.PutFailoverOverride(alphaOverride("builder")); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.HoldFailover(FailoverHold{Kind: FailoverHoldPolicy, Workspace: "demo", Name: "alpha-off-ultra", By: "mike", At: overrideAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.HoldFailover(FailoverHold{Kind: FailoverHoldAccount, Name: "ultra-b", By: "mike", At: overrideAt}); err != nil {
		t.Fatal(err)
	}
	if err := s1.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	s2 := NewStore()
	if err := s2.OpenBolt(path); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = s2.CloseBolt() })
	if got := s2.ListFailoverOverrides(); len(got) != 1 || got[0].To != "ultra-b" || len(got[0].Roles) != 1 {
		t.Errorf("overrides after a restart = %+v", got)
	}
	if got := s2.ListFailoverHolds(); len(got) != 2 {
		t.Errorf("holds after a restart = %+v, want two", got)
	}
	if was, err := s2.ClearFailoverOverride("demo", "alpha-off-ultra"); err != nil || !was {
		t.Errorf("clear after a restart = %v, %v", was, err)
	}
}

func TestAClearedOverrideStaysClearedAfterARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := s1.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.ClearFailoverOverride("demo", "alpha-off-ultra"); err != nil {
		t.Fatal(err)
	}
	if err := s1.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	s2 := NewStore()
	if err := s2.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.CloseBolt() })
	if got := s2.ListFailoverOverrides(); len(got) != 0 {
		t.Errorf("a cleared override came back: %+v", got)
	}
}

func TestAccountEnvForSeatFollowsTheOverrideScope(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	want := map[string]string{"CLAUDE_CONFIG_DIR": "/logins/ultra-b"}
	check := func(label, ws, team, role string, wantEnv map[string]string) {
		t.Helper()
		got := s.AccountEnvForSeat(ws, team, role)
		if len(got) != len(wantEnv) || got["CLAUDE_CONFIG_DIR"] != wantEnv["CLAUDE_CONFIG_DIR"] {
			t.Errorf("%s: env = %v, want %v", label, got, wantEnv)
		}
	}
	check("no override", "demo", "alpha", "builder", nil)

	if err := s.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatal(err)
	}
	check("whole team, builder", "demo", "alpha", "builder", want)
	check("whole team, supervisor", "demo", "alpha", "supervisor", want)
	check("another team", "demo", "beta", "worker", nil)
	check("another workspace", "other", "alpha", "builder", nil)

	if err := s.PutFailoverOverride(alphaOverride("builder")); err != nil {
		t.Fatal(err)
	}
	check("roles narrowed, in scope", "demo", "alpha", "builder", want)
	check("roles narrowed, out of scope", "demo", "alpha", "supervisor", nil)

	if _, err := s.ClearFailoverOverride("demo", "alpha-off-ultra"); err != nil {
		t.Fatal(err)
	}
	check("after clear", "demo", "alpha", "builder", nil)
}

func TestAnOverrideOntoAnAccountWithNoEnvGivesNoEnv(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	o := alphaOverride()
	o.To = "enterprise"
	if err := s.PutFailoverOverride(o); err != nil {
		t.Fatal(err)
	}
	if got := s.AccountEnvForSeat("demo", "alpha", "builder"); len(got) != 0 {
		t.Errorf("env = %v, want none: enterprise declares no env", got)
	}
}

func TestAHeldPolicyReadsHeldAndAnApplyDoesNotReleaseIt(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	p := s.ListFailovers()[0]
	isNew, err := s.HoldFailover(FailoverHold{Kind: FailoverHoldPolicy, Workspace: "demo", Name: "alpha-off-ultra", By: "mike", At: overrideAt})
	if err != nil || !isNew {
		t.Fatalf("hold = %v, %v; want new", isNew, err)
	}
	if again, _ := s.HoldFailover(FailoverHold{Kind: FailoverHoldPolicy, Workspace: "demo", Name: "alpha-off-ultra", By: "sam", At: overrideAt.Add(time.Hour)}); again {
		t.Error("a second hold on the same policy reported as new")
	}
	holds := s.ListFailoverHolds()
	if len(holds) != 1 || holds[0].By != "mike" || !holds[0].At.Equal(overrideAt) {
		t.Fatalf("holds = %+v, want the first one, with who and when", holds)
	}

	if err := mustFailovers(t, goodPolicy).Apply(s); err != nil {
		t.Fatal(err)
	}
	st := s.FailoverStateFor(p)
	if !st.Held {
		t.Fatal("a held policy's state is not Held after an apply")
	}
	if d := EvaluateFailover(p, evalAccounts(), nil, st, evalNow); d.String() != "hold: held" {
		t.Errorf("decision = %q, want hold: held", d.String())
	}

	was, err := s.ReleaseFailover(FailoverHoldPolicy, "demo", "alpha-off-ultra")
	if err != nil || !was {
		t.Fatalf("release = %v, %v", was, err)
	}
	if s.FailoverStateFor(p).Held {
		t.Error("a released policy still reads Held")
	}
	if was, _ := s.ReleaseFailover(FailoverHoldPolicy, "demo", "alpha-off-ultra"); was {
		t.Error("a second release reported a hold")
	}
}

func TestAHoldOnAnotherPolicyOrWorkspaceDoesNotHoldThisOne(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	p := s.ListFailovers()[0]
	for _, h := range []FailoverHold{
		{Kind: FailoverHoldPolicy, Workspace: "demo", Name: "another", By: "mike", At: overrideAt},
		{Kind: FailoverHoldPolicy, Workspace: "other", Name: "alpha-off-ultra", By: "mike", At: overrideAt},
	} {
		if _, err := s.HoldFailover(h); err != nil {
			t.Fatal(err)
		}
	}
	if s.FailoverStateFor(p).Held {
		t.Error("a hold on another policy holds this one")
	}
}

func TestAnAccountHoldReachesEveryPoliciesStateAndStopsMovesOntoIt(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	p := s.ListFailovers()[0]
	if isNew, err := s.HoldFailover(FailoverHold{Kind: FailoverHoldAccount, Name: "enterprise", By: "mike", At: overrideAt}); err != nil || !isNew {
		t.Fatalf("hold = %v, %v", isNew, err)
	}
	st := s.FailoverStateFor(p)
	if st.Held || !st.HeldAccounts["enterprise"] || st.HeldAccounts["ultra-a"] {
		t.Fatalf("state = %+v, want only enterprise held as a target and the policy not held", st)
	}
	// ultra-a at 95%, fresh, reset far away: a failover to enterprise would be
	// proposed, and the held target makes it no-target.
	r := NewAccountReadings()
	put(t, r, evalAccounts()["ultra-a"], "seven_day", 95, evalNow.Add(48*time.Hour), time.Minute)
	if d := EvaluateFailover(p, evalAccounts(), r, st, evalNow); d.String() != "hold: no-target" {
		t.Errorf("decision = %q, want hold: no-target", d.String())
	}
	if was, err := s.ReleaseFailover(FailoverHoldAccount, "", "enterprise"); err != nil || !was {
		t.Fatalf("release = %v, %v", was, err)
	}
	if got := s.FailoverStateFor(p).HeldAccounts; len(got) != 0 {
		t.Errorf("held accounts after release = %v", got)
	}
}

func TestTheStateReadsTheOverrideAsTheCurrentAccount(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	p := s.ListFailovers()[0]
	if st := s.FailoverStateFor(p); st.Current != "" || !st.RecordedResetAt.IsZero() {
		t.Fatalf("a scope with no override has state %+v", st)
	}
	if err := s.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatal(err)
	}
	st := s.FailoverStateFor(p)
	if st.Current != "ultra-b" || !st.RecordedResetAt.Equal(overrideAt.Add(48*time.Hour)) {
		t.Errorf("state = %+v, want current ultra-b and the recorded reset", st)
	}
}

func TestTheViewCarriesTheHoldOnThePolicyAndOnItsAccounts(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	views := s.ListFailoverViews()
	if len(views) != 1 || views[0].Name != "alpha-off-ultra" || views[0].Hold != nil || len(views[0].HeldAccounts) != 0 {
		t.Fatalf("views with no hold = %+v", views)
	}
	for _, h := range []FailoverHold{
		{Kind: FailoverHoldPolicy, Workspace: "demo", Name: "alpha-off-ultra", By: "mike", At: overrideAt},
		{Kind: FailoverHoldAccount, Name: "enterprise", By: "sam", At: overrideAt},
		{Kind: FailoverHoldAccount, Name: "codex-a", By: "sam", At: overrideAt}, // not in this policy
	} {
		if _, err := s.HoldFailover(h); err != nil {
			t.Fatal(err)
		}
	}
	v := s.ListFailoverViews()[0]
	if v.Hold == nil || v.Hold.By != "mike" || !v.Hold.At.Equal(overrideAt) {
		t.Errorf("policy hold = %+v, want mike at the hold time", v.Hold)
	}
	if len(v.HeldAccounts) != 1 || v.HeldAccounts[0].Name != "enterprise" || v.HeldAccounts[0].By != "sam" {
		t.Errorf("held accounts = %+v, want only enterprise, which the policy lists", v.HeldAccounts)
	}
}

// The map a caller gets is its own: writing to it must not change the account
// the store holds, or one seat's spawn would alter the env of the next.
func TestAccountEnvForSeatReturnsACopyOfTheAccountEnv(t *testing.T) {
	t.Parallel()
	s := storeWithPolicy(t)
	if err := s.PutFailoverOverride(alphaOverride()); err != nil {
		t.Fatal(err)
	}
	got := s.AccountEnvForSeat("demo", "alpha", "builder")
	if got["CLAUDE_CONFIG_DIR"] != "/logins/ultra-b" {
		t.Fatalf("env = %v, want the ultra-b login", got)
	}
	got["CLAUDE_CONFIG_DIR"] = "/tampered"
	got["EXTRA"] = "x"
	again := s.AccountEnvForSeat("demo", "alpha", "builder")
	if again["CLAUDE_CONFIG_DIR"] != "/logins/ultra-b" || again["EXTRA"] != "" {
		t.Errorf("env after a caller wrote to its copy = %v, want the stored account env unchanged", again)
	}
}
