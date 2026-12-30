package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// The failover evaluator in the daemon (aae-orc-s4gir; design sections 2.2, 4
// and 4.1): it evaluates, records and says what it would do. It moves nothing.

var foT0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

const foKey = "demo/alpha-off-ultra"

// evalDaemon is failoverDaemon with a readings store and an evaluator that
// writes under dir. A second one over the same store and dir is a restart.
func evalDaemon(t *testing.T, store *api.Store, dir string) *Daemon {
	t.Helper()
	if store == nil {
		store = failoverDaemon(t).store
	}
	return &Daemon{
		store: store, events: events.NewRing(256), accounts: api.NewAccountReadings(),
		failoverEval: newFailoverEvaluator(dir),
	}
}

func foPolicy(t *testing.T, d *Daemon, change func(*api.Failover)) {
	t.Helper()
	p := api.Failover{
		Workspace: "demo", Name: "alpha-off-ultra", Enabled: true, Mode: api.FailoverModeDryRun,
		Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin,
		Window: "seven_day", AtOrAbove: 90, ResetMoreThan: 12 * time.Hour, FreshWithin: 15 * time.Minute,
		FailbackMode: api.FailbackAlert, FailbackWhen: api.FailbackWhenReset, FailbackBelow: 50,
		Cooldown: 2 * time.Hour, MaxMovesPerWindow: 1,
	}
	if change != nil {
		change(&p)
	}
	if err := d.store.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
}

func foRead(t *testing.T, d *Daemon, account string, pct float64, at time.Time) {
	t.Helper()
	for _, a := range d.store.ListAccounts() {
		if a.Name == account {
			w := api.AccountWindow{Name: "seven_day", UsedPercent: &pct, ResetsAt: foT0.Add(72 * time.Hour)}
			if !d.accounts.RecordObserved(a.AccountKey(), []api.AccountWindow{w}, "demo/seat", at, at) {
				t.Fatalf("reading of %s was not stored", account)
			}
			return
		}
	}
	t.Fatalf("no account %s", account)
}

// over puts the primary over the bar and the target under it, then evaluates.
func over(t *testing.T, d *Daemon, at time.Time) {
	t.Helper()
	foRead(t, d, "ultra-a", 95, at)
	foRead(t, d, "ultra-b", 10, at)
	d.evaluateFailovers(at)
}

func foView(t *testing.T, d *Daemon) api.FailoverEvaluation {
	t.Helper()
	for _, v := range d.failoverViews() {
		if v.Key() == foKey {
			if v.Evaluation == nil {
				return api.FailoverEvaluation{}
			}
			return *v.Evaluation
		}
	}
	t.Fatalf("no view of %s", foKey)
	return api.FailoverEvaluation{}
}

func foLines(t *testing.T, dir, file string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "demo", "alpha-off-ultra", file))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestFailoverEvaluationProposesOnceAndMovesNothing(t *testing.T) {
	for _, mode := range []string{api.FailoverModeDryRun, api.FailoverModeEnabled} {
		t.Run(mode, func(t *testing.T) {
			d := evalDaemon(t, nil, t.TempDir())
			foPolicy(t, d, func(p *api.Failover) { p.Mode = mode })
			for i := range 10 {
				over(t, d, foT0.Add(time.Duration(i)*time.Minute))
			}
			got := failoverEvents(d, events.KindFailoverProposed)
			if len(got) != 1 {
				t.Errorf("failover.proposed events = %d, want 1 for ten evaluations: %+v", len(got), got)
			} else if m := got[0].Message; !strings.Contains(m, foKey) || !strings.Contains(m, "ultra-a") || !strings.Contains(m, "ultra-b") || !strings.Contains(m, "95%") {
				t.Errorf("event message = %q, want the policy, both accounts and the percent", m)
			}
			v := foView(t, d)
			if v.Decision != "propose: failover" || v.On != "ultra-a" || !v.ProposedSince.Equal(foT0) {
				t.Errorf("evaluation = %+v, want propose: failover on ultra-a since %v", v, foT0)
			}
			if n := len(d.store.ListFailoverOverrides()); n != 0 {
				t.Errorf("overrides = %d, want none: nothing may move", n)
			}
			if env := d.store.AccountEnvForSeat("demo", "alpha", "worker"); env != nil {
				t.Errorf("seat env = %v, want none: nothing may move", env)
			}
		})
	}
}

func TestFailoverProposalIsSaidAgainOncePerCooldownAndEndsOnce(t *testing.T) {
	d := evalDaemon(t, nil, t.TempDir())
	foPolicy(t, d, nil)
	for _, after := range []time.Duration{0, time.Hour, 2 * time.Hour, 2*time.Hour + time.Minute, 4 * time.Hour} {
		over(t, d, foT0.Add(after))
	}
	if n := len(failoverEvents(d, events.KindFailoverProposed)); n != 3 {
		t.Errorf("failover.proposed events over 4h at a 2h cooldown = %d, want 3", n)
	}
	for i := range 3 {
		at := foT0.Add(5*time.Hour + time.Duration(i)*time.Minute)
		foRead(t, d, "ultra-a", 40, at)
		d.evaluateFailovers(at)
	}
	ended := failoverEvents(d, events.KindFailoverProposalEnded)
	if len(ended) != 1 || !strings.Contains(ended[0].Message, "hold: below") {
		t.Errorf("proposal-ended events = %+v, want one giving hold: below", ended)
	}
	if v := foView(t, d); !v.ProposedSince.IsZero() {
		t.Errorf("proposed since = %v after the proposal ended", v.ProposedSince)
	}
}

func TestFailoverStaleReadingNeverProposes(t *testing.T) {
	d := evalDaemon(t, nil, t.TempDir())
	foPolicy(t, d, nil)
	foRead(t, d, "ultra-a", 92, foT0.Add(-time.Hour))
	foRead(t, d, "ultra-b", 10, foT0)
	d.evaluateFailovers(foT0)
	if v := foView(t, d); v.Decision != "hold: stale" || v.Percent == nil || *v.Percent != 92 {
		t.Errorf("evaluation = %+v, want hold: stale with the last figure", v)
	}
	if n := len(failoverEvents(d, events.KindFailoverProposed)); n != 0 {
		t.Errorf("failover.proposed events = %d, want none", n)
	}
}

func TestFailoverRecordsOneLinePerChangeOfDecision(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	for i := range 5 {
		at := foT0.Add(time.Duration(i) * time.Minute)
		foRead(t, d, "ultra-a", 40+float64(i), at) // below, a new figure each time
		d.evaluateFailovers(at)
	}
	if n := len(foLines(t, dir, "decisions.jsonl")); n != 1 {
		t.Errorf("decision lines after five evaluations at hold: below = %d, want 1", n)
	}
	over(t, d, foT0.Add(10*time.Minute))
	over(t, d, foT0.Add(11*time.Minute))
	foRead(t, d, "ultra-a", 40, foT0.Add(12*time.Minute))
	d.evaluateFailovers(foT0.Add(12 * time.Minute))

	var decisions []string
	for _, l := range foLines(t, dir, "decisions.jsonl") {
		var r api.FailoverRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("decision line %q: %v", l, err)
		}
		decisions = append(decisions, r.Decision)
	}
	if got, want := strings.Join(decisions, "|"), "hold: below|propose: failover|hold: below"; got != want {
		t.Errorf("recorded decisions = %q, want %q", got, want)
	}
	proposals := foLines(t, dir, "proposals.jsonl")
	if len(proposals) != 2 || !strings.Contains(proposals[0], `"event":"entered"`) || !strings.Contains(proposals[1], `"event":"left"`) {
		t.Errorf("proposal log = %q, want one entered then one left", proposals)
	}
}

func TestFailoverProposalSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	first := evalDaemon(t, nil, dir)
	foPolicy(t, first, nil)
	over(t, first, foT0)

	second := evalDaemon(t, first.store, dir)
	over(t, second, foT0.Add(time.Minute))
	if n := len(failoverEvents(second, events.KindFailoverProposed)); n != 0 {
		t.Errorf("failover.proposed after a restart inside the cooldown = %d, want none", n)
	}
	if v := foView(t, second); !v.ProposedSince.Equal(foT0) {
		t.Errorf("proposed since = %v, want %v from the log", v.ProposedSince, foT0)
	}
	if n := len(foLines(t, dir, "proposals.jsonl")); n != 1 {
		t.Errorf("proposal lines = %d, want 1", n)
	}
	if n := len(foLines(t, dir, "decisions.jsonl")); n != 1 {
		t.Errorf("decision lines = %d, want 1: a restart is not a change", n)
	}
}

func TestFailoverDisabledPolicyIsNotEvaluatedAndEndsAProposal(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, func(p *api.Failover) { p.Enabled = false })
	over(t, d, foT0)
	if n := len(foLines(t, dir, "decisions.jsonl")); n != 0 {
		t.Errorf("decision lines for a disabled policy = %d, want none", n)
	}
	foPolicy(t, d, nil)
	over(t, d, foT0.Add(time.Minute))
	foPolicy(t, d, func(p *api.Failover) { p.Enabled = false })
	over(t, d, foT0.Add(2*time.Minute))
	over(t, d, foT0.Add(3*time.Minute))
	ended := failoverEvents(d, events.KindFailoverProposalEnded)
	if len(ended) != 1 || !strings.Contains(ended[0].Message, "disabled") {
		t.Errorf("proposal-ended events = %+v, want one giving disabled", ended)
	}
	if v := foView(t, d); v.Decision != "" {
		t.Errorf("a disabled policy shows %q, want no evaluation", v.Decision)
	}
}

func TestFailoverHeldPolicyShowsHeld(t *testing.T) {
	d := evalDaemon(t, nil, "")
	foPolicy(t, d, nil)
	if e := failoverCall(t, d.handleFailoverHold, daemonrpc.FailoverParams{Policy: foKey, By: "mike"}); e != "" {
		t.Fatal(e)
	}
	over(t, d, foT0)
	if v := foView(t, d); v.Decision != "hold: held" {
		t.Errorf("decision = %q, want hold: held", v.Decision)
	}
}

// A new reading of a listed account evaluates at once, and the once-a-minute
// account pass evaluates without one.
func TestFailoverIsEvaluatedOnAReadingAndOnTheTick(t *testing.T) {
	d := newHandlerDaemon(t)
	d.failoverEval = newFailoverEvaluator("")
	for _, a := range []api.Account{
		{Name: "ultra-a", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/a"}},
		{Name: "ultra-b", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/b"}},
	} {
		if err := d.store.PutAccount(&a); err != nil {
			t.Fatal(err)
		}
	}
	foPolicy(t, d, nil)
	d.accountEventsPass(foT0)
	if v := foView(t, d); v.Decision != "hold: no-reading" {
		t.Errorf("after the tick: %q, want hold: no-reading", v.Decision)
	}

	token, hash, err := api.NewHeartbeatToken()
	if err != nil {
		t.Fatal(err)
	}
	key := d.store.ListAccounts()[0].AccountKey()
	sess := accountSession("seat", "claude")
	sess.BackendCredentialSource, sess.AccountHome, sess.HeartbeatTokenHash = key.CredentialSource, key.ConfigHome, hash
	if err := d.store.CreateSession(&sess); err != nil {
		t.Fatal(err)
	}
	now, pct := time.Now().UTC(), 40.0
	resp := d.recordAccountLimits(api.AccountLimitsRequest{
		Session: sess.Key(), SessionToken: token, ObservedAt: now,
		Windows: []api.AccountWindow{{Name: "seven_day", UsedPercent: &pct, ResetsAt: now.Add(72 * time.Hour)}},
	}, now)
	if resp.Error != "" {
		t.Fatalf("report a reading: %s", resp.Error)
	}
	if v := foView(t, d); v.Decision != "hold: below" {
		t.Errorf("after the reading: %q, want hold: below", v.Decision)
	}
}

func TestDescribeFailoverGivesTheLastTwentyDecisions(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	for i := range 26 {
		at := foT0.Add(time.Duration(i) * time.Minute)
		pct := 40.0
		if i%2 == 1 {
			pct = 95
		}
		foRead(t, d, "ultra-a", pct, at)
		foRead(t, d, "ultra-b", 10, at)
		d.evaluateFailovers(at)
	}
	raw, err := json.Marshal(daemonrpc.DescribeParams{ResourceType: "failover", Name: foKey})
	if err != nil {
		t.Fatal(err)
	}
	for name, daemon := range map[string]*Daemon{"live": d, "restarted": evalDaemon(t, d.store, dir)} {
		resp := daemon.handleDescribe(raw)
		if resp.Error != "" {
			t.Errorf("%s: describe: %s", name, resp.Error)
			continue
		}
		var got struct {
			Name   string               `json:"name"`
			Recent []api.FailoverRecord `json:"recent_decisions"`
		}
		if err := json.Unmarshal(resp.Result, &got); err != nil {
			t.Fatal(err)
		}
		if got.Name != "alpha-off-ultra" || len(got.Recent) != 20 {
			t.Errorf("%s: describe = %q with %d decisions, want the policy with 20", name, got.Name, len(got.Recent))
			continue
		}
		if last := got.Recent[19]; !last.At.Equal(foT0.Add(25*time.Minute)) || last.Decision != "propose: failover" {
			t.Errorf("%s: newest decision = %+v, want the last one, at the end", name, last)
		}
	}
}

// foState is everything a move would change, as one string: the overrides, the
// holds, the accounts, the policies, the teams and the sessions.
func foState(t *testing.T, d *Daemon) string {
	t.Helper()
	b, err := json.Marshal([]any{
		d.store.ListFailoverOverrides(), d.store.ListFailoverHolds(), d.store.ListAccounts(),
		d.store.ListFailovers(), d.store.ListTeams(), d.store.ListSessions(),
		d.store.AccountEnvForSeat("demo", "alpha", "worker"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func foTeam(t *testing.T, d *Daemon) {
	t.Helper()
	if err := d.store.CreateWorkspace(&api.Workspace{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateTeam(&api.Team{Name: "alpha", Workspace: "demo", Generation: 3, Roles: []api.Role{{Name: "worker", Replicas: 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateSession(&api.Session{Name: "alpha-worker-g3-0", Workspace: "demo", Team: "alpha", Role: "worker", Generation: 3, State: api.SessionRunning}); err != nil {
		t.Fatal(err)
	}
}

// A proposal in either direction leaves the store as it was: no shift, no
// restart, no override written, rewritten or cleared.
func TestFailoverProposalChangesNoState(t *testing.T) {
	for _, mode := range []string{api.FailoverModeDryRun, api.FailoverModeEnabled} {
		for _, c := range []struct {
			name, on, want string
			kind           events.Kind
		}{
			{"failover", "", "propose: failover", events.KindFailoverProposed},
			{"failback", "ultra-b", "propose: failback", events.KindFailbackProposed},
		} {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				d := evalDaemon(t, nil, t.TempDir())
				foPolicy(t, d, func(p *api.Failover) { p.Mode = mode })
				foTeam(t, d)
				if c.on != "" {
					if err := d.store.PutFailoverOverride(&api.FailoverOverride{
						Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha",
						From: "ultra-a", To: c.on, ResetAt: foT0.Add(-time.Hour), SetAt: foT0.Add(-24 * time.Hour),
					}); err != nil {
						t.Fatal(err)
					}
				}
				before := foState(t, d)
				for i := range 3 {
					at := foT0.Add(time.Duration(i) * time.Minute)
					if c.on == "" {
						over(t, d, at)
						continue
					}
					foRead(t, d, "ultra-a", 5, at)
					foRead(t, d, "ultra-b", 20, at)
					d.evaluateFailovers(at)
				}
				if v := foView(t, d); v.Decision != c.want {
					t.Errorf("decision = %q, want %q", v.Decision, c.want)
				}
				if n := len(failoverEvents(d, c.kind)); n != 1 {
					t.Errorf("%s events = %d, want 1", c.kind, n)
				}
				if after := foState(t, d); after != before {
					t.Errorf("the store changed:\nbefore %s\nafter  %s", before, after)
				}
			})
		}
	}
}
