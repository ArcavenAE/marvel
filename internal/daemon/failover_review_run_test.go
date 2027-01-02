package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// Cases from the review of the executor.

func saidInEvents(d *Daemon, want ...string) bool {
	return slices.ContainsFunc(d.events.Snapshot(events.Filter{}, 0), func(ev events.Event) bool {
		return !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(ev.Message, w) })
	})
}

func editTeam(t *testing.T, x *runFixture, edit func(*api.Team)) {
	t.Helper()
	if err := x.d.store.UpdateTeam("demo/alpha", func(tm *api.Team) error { edit(tm); return nil }); err != nil {
		t.Fatal(err)
	}
}

func editPolicy(t *testing.T, x *runFixture, edit func(*api.Failover)) {
	t.Helper()
	p := x.d.store.ListFailovers()[0]
	edit(&p)
	if err := x.d.store.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
	x.p = p
}

func theMove(t *testing.T, x *runFixture) api.FailoverMove {
	t.Helper()
	got := x.d.store.ListFailoverMoves()
	if len(got) != 1 {
		t.Fatalf("moves = %+v, want one", got)
	}
	return got[0]
}

func notStarted(t *testing.T, x *runFixture, want ...string) {
	t.Helper()
	x.run(3)
	if got := x.d.store.ListFailoverMoves(); len(got) != 0 {
		t.Errorf("moves = %+v, want none started", got)
	}
	if !saidInEvents(x.d, append(want, "not started")...) {
		t.Errorf("no event says not started with %q", want)
	}
}

func TestAMoveDoesNotStartWithARoleThatDeclaresNoHandoff(t *testing.T) {
	x := newRunFixture(t)
	editTeam(t, x, func(tm *api.Team) { tm.Roles[1].Shift = nil })
	editPolicy(t, x, func(p *api.Failover) { p.AllowNoHandoff = true })
	notStarted(t, x, "role builder", "declares no handoff")
}

func TestAMoveDoesNotStartWithARoleThatHasNoLiveSeat(t *testing.T) {
	x := newRunFixture(t)
	endSeats(t, x, "builder")
	notStarted(t, x, "role builder", "no live seat")
}

func TestARoleInHandIsNamedApart(t *testing.T) {
	x := newRunFixture(t)
	x.f.stall = true
	x.run(3)
	x.now = x.now.Add(time.Hour)
	x.run(2)
	m := theMove(t, x)
	if !strings.Contains(m.Detail, "being replaced onto ultra-b, not confirmed: builder") || strings.Contains(m.Detail, "on ultra-a: builder") {
		t.Errorf("detail = %q, want builder named as being replaced, not as on ultra-a", m.Detail)
	}
	for _, want := range []string{"marvel failover clear demo/alpha-off-ultra", "marvel shift demo/alpha --role builder"} {
		if !strings.Contains(m.Detail, want) {
			t.Errorf("detail lacks %q: %q", want, m.Detail)
		}
	}
}

// The step is on disk before the shift, and no shift starts when it cannot be
// saved.
func TestNoShiftStartsBeforeItsStepIsSaved(t *testing.T) {
	x, g := newGateFixture(t)
	saved := false
	g.shift = func(_, _ string) (bool, error) {
		saved = !theMove(t, x).ShiftedAt.IsZero()
		return false, nil
	}
	x.run(3)
	if !saved {
		t.Error("the shift began before the record said so")
	}

	x, g = newGateFixture(t)
	g.handoffs = func(_, role string) (team.RoleHandoffs, bool) {
		m := theMove(t, x)
		m.State = api.FailoverMoveFault
		if err := x.d.store.PutFailoverMove(&m); err != nil {
			t.Fatal(err)
		}
		return team.RoleHandoffs{Written: []string{"demo/" + role}}, true
	}
	x.run(3)
	if g.did("shift builder") {
		t.Errorf("calls = %v, want no shift when the step cannot be saved", g.calls)
	}
}

// A shift that begins in the team during a move is waited for, with a bound.
func TestAnotherShiftInTheTeamIsAWait(t *testing.T) {
	x := newRunFixture(t)
	x.run(1)
	setPhase(t, x, api.ShiftLaunching)
	x.run(3)
	if m := theMove(t, x); m.State != api.FailoverMoveRunning || slices.Contains(x.f.calls, "shift builder") {
		t.Errorf("state = %s, calls = %v, want running with nothing shifted", m.State, x.f.calls)
	}
	setPhase(t, x, api.ShiftNone)
	x.run(12)
	if got := x.state(); got != api.FailoverMoveDone {
		t.Errorf("state = %s after the other shift ended, want done", got)
	}

	x = newRunFixture(t)
	x.run(1)
	setPhase(t, x, api.ShiftLaunching)
	x.run(2)
	x.now = x.now.Add(2 * time.Hour)
	x.run(2)
	if m := theMove(t, x); m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "another shift") {
		t.Errorf("state = %s, detail = %q, want a fault naming the shift in the way", m.State, m.Detail)
	}
}

func TestASecondPolicyWaitsWhileItsTeamHasAMoveRunning(t *testing.T) {
	x := newRunFixture(t)
	editPolicy(t, x, func(p *api.Failover) { p.Roles = []string{"builder"} })
	other := x.p
	other.Name, other.Roles = "beta-off", []string{"supervisor"}
	if err := x.d.store.PutFailover(&other); err != nil {
		t.Fatal(err)
	}
	offer := x.offer()
	second := offer
	second.Policy = other
	x.r.tick([]failoverProposal{offer, second}, x.now)
	if got := x.d.store.ListFailoverMoves(); len(got) != 1 {
		t.Errorf("moves = %+v, want one while the team has a move running", got)
	}
}

func TestTheWaitForAHandoffIsBounded(t *testing.T) {
	x, g := newGateFixture(t)
	g.handoffs = func(_, _ string) (team.RoleHandoffs, bool) {
		return team.RoleHandoffs{Waiting: []string{"demo/builder-g1-0"}}, true
	}
	x.run(3)
	x.now = x.now.Add(time.Hour)
	x.run(2)
	if m := theMove(t, x); m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "demo/builder-g1-0") || !g.did("drop builder") {
		t.Errorf("state = %s, detail = %q, calls = %v, want a fault naming the seat, its request dropped", m.State, m.Detail, g.calls)
	}
}

// After a stop the event and the listing carry both commands.
func TestAStoppedMoveCarriesTheWayBack(t *testing.T) {
	x := newRunFixture(t)
	x.run(2)
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(8)
	listing, err := json.Marshal(x.d.failoverViews())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"marvel failover clear demo/alpha-off-ultra", "marvel shift demo/alpha --role builder"} {
		if !strings.Contains(string(listing), want) {
			t.Errorf("the listing lacks %q: %s", want, listing)
		}
		if !saidInEvents(x.d, "stopped", want) {
			t.Errorf("no stopped event carries %q", want)
		}
	}
}

func TestATargetThatLostItsHomeIsNotTakenAsMoved(t *testing.T) {
	x, g := newGateFixture(t)
	g.shift = func(key, role string) (bool, error) {
		err := g.fakeStep.ShiftAskedRole(key, role)
		for _, a := range x.d.store.ListAccounts() {
			if a.Name == "ultra-b" {
				a.Env = nil
				if err := x.d.store.PutAccount(&a); err != nil {
					t.Fatal(err)
				}
			}
		}
		return true, err
	}
	x.run(5)
	if m := theMove(t, x); m.State != api.FailoverMoveFault || len(m.Moved) != 0 {
		t.Errorf("state = %s, moved = %v, want a fault with no role moved", m.State, m.Moved)
	}
}

func TestATargetDroppedFromThePolicyStopsTheMove(t *testing.T) {
	x := newRunFixture(t)
	x.run(2)
	c := api.Account{Name: "ultra-c", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"}}
	if err := x.d.store.PutAccount(&c); err != nil {
		t.Fatal(err)
	}
	editPolicy(t, x, func(p *api.Failover) { p.Accounts = []string{"ultra-a", "ultra-c"} })
	x.run(8)
	if m := theMove(t, x); m.State != api.FailoverMoveStopped || !strings.Contains(m.Detail, "ultra-b is no longer") {
		t.Errorf("state = %s, detail = %q, want stopped because ultra-b left the accounts", m.State, m.Detail)
	}
}

// A supervisor by global_role goes last, whatever the names say.
func TestASupervisorByGlobalRoleGoesLast(t *testing.T) {
	x := newRunFixture(t)
	editTeam(t, x, func(tm *api.Team) {
		tm.Roles[0].GlobalRole, tm.Roles[1].GlobalRole = "worker", api.GlobalRoleSupervisor
	})
	x.run(1)
	if want := []string{"ask supervisor"}; !slices.Equal(x.f.calls, want) {
		t.Errorf("calls = %v, want %v", x.f.calls, want)
	}
}

// Only the daemon's own loop steps a move: a report handled on a connection is
// outside what shutdown waits for.
func TestAnAccountReportDoesNotStepAMove(t *testing.T) {
	d := newHandlerDaemon(t)
	token := tokenedSession(t, d, "seat")
	d.failoverEval = newFailoverEvaluator(t.TempDir())
	if err := d.store.UpdateSession("ws/seat", func(s *api.Session) error {
		s.BackendCredentialSource = "ambient"
		s.AccountHome = "/logins/a"
		return s.SetHome(api.HomeFromAccount, "/logins/a")
	}); err != nil {
		t.Fatal(err)
	}
	sess, err := d.store.GetSession("ws/seat")
	if err != nil {
		t.Fatal(err)
	}
	a := api.Account{Name: "ultra-a", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/a"}}
	b := api.Account{Name: "ultra-b", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/b"}}
	for _, acc := range []*api.Account{&a, &b} {
		if err := d.store.PutAccount(acc); err != nil {
			t.Fatal(err)
		}
	}
	if a.AccountKey() != api.AccountKeyOf(sess) {
		t.Fatalf("setup: account key %s is not the seat's %s", a.AccountKey(), api.AccountKeyOf(sess))
	}
	if err := d.store.PutFailover(&api.Failover{
		Workspace: "demo", Name: "p", Enabled: true, Mode: api.FailoverModeDryRun, Team: "alpha",
		Accounts: []string{"ultra-a", "ultra-b"}, Action: api.FailoverActionRelogin,
	}); err != nil {
		t.Fatal(err)
	}
	switchTeam(t, d.store)
	leftRunning(t, d.store, foT0)
	d.failoverRun = &failoverRunner{store: d.store, teams: &fakeStep{t: t, store: d.store}, events: d.events}
	postReading(t, d, token, "five_hour", 30, acctT0.Add(time.Hour), acctT0)
	if got := d.store.ListFailoverMoves()[0].State; got != api.FailoverMoveRunning {
		t.Errorf("state = %s after an account report, want still running", got)
	}
	d.evaluateFailovers(acctT0)
	if got := d.store.ListFailoverMoves()[0].State; got != api.FailoverMoveFault {
		t.Errorf("control: state = %s after the loop's evaluation, want fault", got)
	}
}
