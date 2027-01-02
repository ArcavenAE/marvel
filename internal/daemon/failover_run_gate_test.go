package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// Added cases for the executor: what a wrong one could do and still pass
// failover_run_test.go. Accounts are made up.

// gateStep is fakeStep with the answers a test sets. A nil hook, or a hook
// that returns false, leaves the answer to fakeStep.
type gateStep struct {
	*fakeStep
	ask      func(teamKey, role string) (bool, error)
	handoffs func(teamKey, role string) (team.RoleHandoffs, bool)
	shift    func(teamKey, role string) (bool, error)
}

func (g *gateStep) AskRoleHandoffs(key, role string) error {
	if g.ask != nil {
		if mine, err := g.ask(key, role); mine {
			g.calls = append(g.calls, "ask "+role)
			return err
		}
	}
	return g.fakeStep.AskRoleHandoffs(key, role)
}

func (g *gateStep) RoleHandoffsOf(key, role string) team.RoleHandoffs {
	if g.handoffs != nil {
		if h, mine := g.handoffs(key, role); mine {
			return h
		}
	}
	return g.fakeStep.RoleHandoffsOf(key, role)
}

func (g *gateStep) ShiftAskedRole(key, role string) error {
	if g.shift != nil {
		if mine, err := g.shift(key, role); mine {
			g.calls = append(g.calls, "shift "+role)
			return err
		}
	}
	return g.fakeStep.ShiftAskedRole(key, role)
}

func (g *gateStep) did(call string) bool { return slices.Contains(g.calls, call) }

func newGateFixture(t *testing.T) (*runFixture, *gateStep) {
	t.Helper()
	x := newRunFixture(t)
	g := &gateStep{fakeStep: x.f}
	x.r.teams = g
	return x, g
}

// offer is the proposal run makes, whatever the store holds.
func (x *runFixture) offer() failoverProposal {
	return failoverProposal{Policy: x.p, From: "ultra-a", To: "ultra-b", Why: "seven_day at 95 percent", ResetsAt: x.now.Add(48 * time.Hour)}
}

func (x *runFixture) hold(t *testing.T, h api.FailoverHold) {
	t.Helper()
	if _, err := x.d.store.HoldFailover(h); err != nil {
		t.Fatal(err)
	}
}

func setPhase(t *testing.T, x *runFixture, phase api.ShiftPhase) {
	t.Helper()
	if err := x.d.store.UpdateTeam("demo/alpha", func(tm *api.Team) error { tm.Shift.Phase = phase; return nil }); err != nil {
		t.Fatal(err)
	}
}

func endSeats(t *testing.T, x *runFixture, role string) {
	t.Helper()
	for _, s := range x.d.store.ListSessionsByTeamRole("demo", "alpha", role) {
		if err := x.d.store.DeleteSession(s.Key()); err != nil {
			t.Fatal(err)
		}
	}
}

// A handoff takes as long as its window allows, which may be longer than the
// bound on a shift. Until the last seat has answered, nothing is shifted and
// nothing is a fault.
func TestAMoveWaitsForEveryHandoffHoweverLong(t *testing.T) {
	x, g := newGateFixture(t)
	waiting := true
	g.handoffs = func(_, role string) (team.RoleHandoffs, bool) {
		return team.RoleHandoffs{Written: []string{"demo/" + role + "-g1-0"}, Waiting: []string{"demo/" + role + "-g1-1"}}, waiting
	}
	x.run(3)
	x.now = x.now.Add(20 * time.Minute)
	x.run(3)
	if x.state() != api.FailoverMoveRunning || g.did("shift builder") || g.did("drop builder") {
		t.Fatalf("state = %s, calls = %v, want running with builder neither shifted nor dropped", x.state(), g.calls)
	}
	waiting = false
	x.run(12)
	if x.state() != api.FailoverMoveDone {
		t.Errorf("state = %s, want done once the handoffs are in", x.state())
	}
}

func TestOneMissingHandoffStopsTheWholeRole(t *testing.T) {
	x, g := newGateFixture(t)
	g.handoffs = func(_, role string) (team.RoleHandoffs, bool) {
		return team.RoleHandoffs{Written: []string{"demo/" + role + "-g1-0"}, Missing: []string{"demo/" + role + "-g1-1"}}, true
	}
	x.run(8)
	if x.state() != api.FailoverMoveFault || g.did("shift builder") {
		t.Errorf("state = %s, calls = %v, want fault with builder not shifted", x.state(), g.calls)
	}
}

// While a shift runs the old seat is still there beside the new one. That is
// neither the role moved nor a seat on the wrong login.
func TestARoleCountsAsMovedOnlyWhenItsShiftHasEnded(t *testing.T) {
	x, g := newGateFixture(t)
	g.shift = func(_, role string) (bool, error) {
		if role != "builder" {
			return false, nil
		}
		setPhase(t, x, api.ShiftLaunching)
		g.seat(role, role+"-g2-0", "/logins/b")
		return true, nil
	}
	x.run(8)
	if !g.did("shift builder") || x.state() != api.FailoverMoveRunning || g.did("ask supervisor") {
		t.Fatalf("state = %s, calls = %v, want running on builder while its shift runs", x.state(), g.calls)
	}
	if got := failoverEvents(x.d, events.KindFailoverRoleMoved); len(got) != 0 {
		t.Errorf("role-moved events = %d during the shift, want 0", len(got))
	}
	if err := x.d.store.DeleteSession("demo/builder-g1-0"); err != nil {
		t.Fatal(err)
	}
	setPhase(t, x, api.ShiftNone)
	x.run(10)
	if x.state() != api.FailoverMoveDone {
		t.Errorf("state = %s, want done after the shift ended", x.state())
	}
}

// A shift that ended is not enough: every live seat of the role is on the new
// login, and there is one.
func TestARoleIsNotMovedUntilEveryLiveSeatIsOnTheNewLogin(t *testing.T) {
	for name, seats := range map[string]func(*testing.T, *runFixture, *gateStep){
		"one of two seats on the old login": func(t *testing.T, x *runFixture, g *gateStep) {
			endSeats(t, x, "builder")
			g.seat("builder", "builder-g2-0", "/logins/b")
			g.seat("builder", "builder-g2-1", "/logins/a")
		},
		"no seat came up": func(t *testing.T, x *runFixture, g *gateStep) { endSeats(t, x, "builder") },
		"the new seat failed": func(t *testing.T, x *runFixture, g *gateStep) {
			endSeats(t, x, "builder")
			s := &api.Session{Workspace: "demo", Team: "alpha", Role: "builder", Name: "builder-g2-0", State: api.SessionFailed, CreatedAt: x.now}
			if err := s.SetHome(api.HomeFromAccount, "/logins/b"); err != nil {
				t.Fatal(err)
			}
			if err := x.d.store.CreateSession(s); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			x, g := newGateFixture(t)
			g.shift = func(_, _ string) (bool, error) { seats(t, x, g); return true, nil }
			x.run(8)
			x.now = x.now.Add(16 * time.Minute)
			x.run(2)
			if x.state() != api.FailoverMoveFault || !g.did("shift builder") || g.did("ask supervisor") {
				t.Errorf("state = %s, calls = %v, want fault after builder with the supervisor not asked", x.state(), g.calls)
			}
			if got := failoverEvents(x.d, events.KindFailoverRoleMoved); len(got) != 0 {
				t.Errorf("role-moved events = %d, want 0", len(got))
			}
		})
	}
}

func TestTheBoundOnAShiftIsFifteenMinutes(t *testing.T) {
	x, g := newGateFixture(t)
	g.stall = true
	for range 8 {
		if x.run(1); g.did("shift builder") {
			break
		}
	}
	started := x.now
	x.now = started.Add(14 * time.Minute)
	x.run(1)
	if x.state() != api.FailoverMoveRunning {
		t.Fatalf("state = %s at 14 minutes, want running", x.state())
	}
	x.now = started.Add(15*time.Minute + 30*time.Second)
	x.run(1)
	if x.state() != api.FailoverMoveFault {
		t.Errorf("state = %s past 15 minutes, want fault", x.state())
	}
	// The shift may still finish, and its seats start on what the override says.
	if x.on("builder") != "ultra-b" || x.on("supervisor") != "" {
		t.Errorf("builder on %q, supervisor on %q, want ultra-b and its own", x.on("builder"), x.on("supervisor"))
	}
}

func TestARefusedAskFaultsTheMoveAndDropsWhatWasAsked(t *testing.T) {
	x, g := newGateFixture(t)
	g.ask = func(_, _ string) (bool, error) { return true, errors.New("handoff path unreadable") }
	x.run(8)
	if x.state() != api.FailoverMoveFault || !g.did("drop builder") || g.did("shift builder") {
		t.Errorf("state = %s, calls = %v, want fault with builder dropped and not shifted", x.state(), g.calls)
	}
}

// A refusal on a later role takes back that role alone, and the fault says
// which role and why.
func TestARefusalOnTheSecondRoleLeavesTheFirstWhereItMoved(t *testing.T) {
	x, g := newGateFixture(t)
	g.shift = func(_, role string) (bool, error) {
		return role == "supervisor", errors.New("restart budget")
	}
	x.run(12)
	if x.state() != api.FailoverMoveFault || x.on("builder") != "ultra-b" || x.on("supervisor") != "" {
		t.Errorf("state %s, builder on %q, supervisor on %q, want fault, ultra-b and its own", x.state(), x.on("builder"), x.on("supervisor"))
	}
	if !g.did("drop supervisor") {
		t.Errorf("calls = %v, want the supervisor's requests dropped", g.calls)
	}
	got := failoverEvents(x.d, events.KindFailoverFault)
	if len(got) != 1 {
		t.Fatalf("fault events = %d, want 1", len(got))
	}
	if ev := got[0]; !strings.Contains(ev.Role+ev.Message, "supervisor") || !strings.Contains(ev.Message, "restart budget") {
		t.Errorf("fault on role %q says %q, want the supervisor and the cause", ev.Role, ev.Message)
	}
	if m := x.d.store.ListFailoverMoves(); len(m) != 1 || !strings.Contains(m[0].Detail, "restart budget") {
		t.Errorf("records = %+v, want one that keeps the cause", m)
	}
}

// What a stopped daemon or a restarting seat reads is in the store before it
// can be needed: the record before the first ask, the role's account before its
// shift, and no account for a role whose turn has not come.
func TestTheStoreIsWrittenBeforeEachStep(t *testing.T) {
	x, g := newGateFixture(t)
	resets := x.now.Add(48 * time.Hour)
	g.ask = func(_, role string) (bool, error) {
		if x.state() != api.FailoverMoveRunning {
			t.Errorf("ask %s: record is %s, want running", role, x.state())
		}
		if got := x.on(role); got != "" {
			t.Errorf("ask %s: the role is on %q before its shift, want its own", role, got)
		}
		return false, nil
	}
	g.shift = func(_, role string) (bool, error) {
		if got := x.on(role); got != "ultra-b" {
			t.Errorf("shift %s: the role is on %q, want ultra-b", role, got)
		}
		return false, nil
	}
	// The same proposal at every tick, the ones after the end included.
	for range 20 {
		x.now = x.now.Add(5 * time.Second)
		x.f.now = x.now
		p := x.offer()
		p.ResetsAt = resets
		x.r.tick([]failoverProposal{p}, x.now)
	}
	if n := len(failoverEvents(x.d, events.KindFailoverStarted)); n != 1 || x.state() != api.FailoverMoveDone {
		t.Fatalf("started events = %d, state %s, want one move, done", n, x.state())
	}
	m := x.d.store.ListFailoverMoves()[0]
	if m.From != "ultra-a" || m.To != "ultra-b" || !m.ResetAt.Equal(resets) || m.Direction != api.FailoverDirectionFailover {
		t.Errorf("record = %+v, want ultra-a to ultra-b, a failover, with the proposal's reset", m)
	}
	o := x.d.store.ListFailoverOverrides()
	if len(o) != 1 || o[0].From != "ultra-a" || o[0].To != "ultra-b" || !o[0].ResetAt.Equal(resets) || len(o[0].Pending) != 0 {
		t.Errorf("overrides = %+v, want one from ultra-a to ultra-b with the proposal's reset and nothing pending", o)
	}
}

// The store's refusals stand whatever the proposal's copy of the policy says,
// and a refused move leaves no trace.
func TestAMoveTheStoreRefusesLeavesNothing(t *testing.T) {
	stored := func(change func(*api.Failover)) func(*testing.T, *runFixture) {
		return func(t *testing.T, x *runFixture) {
			p := x.p
			change(&p)
			if err := x.d.store.PutFailover(&p); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, change := range map[string]func(*testing.T, *runFixture){
		"disabled since": stored(func(p *api.Failover) { p.Enabled = false }),
		"dry-run since":  stored(func(p *api.Failover) { p.Mode = api.FailoverModeDryRun }),
		"held": func(t *testing.T, x *runFixture) {
			x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
		},
		"target held": func(t *testing.T, x *runFixture) {
			x.hold(t, api.FailoverHold{Kind: api.FailoverHoldAccount, Name: "ultra-b"})
		},
		"a shift in hand":   func(t *testing.T, x *runFixture) { setPhase(t, x, api.ShiftDraining) },
		"already on target": func(t *testing.T, x *runFixture) { x.f.seat("builder", "builder-g1-1", "/logins/b") },
	} {
		t.Run(name, func(t *testing.T) {
			x, g := newGateFixture(t)
			change(t, x)
			x.run(5)
			if len(g.calls) != 0 || len(x.d.store.ListFailoverMoves()) != 0 || len(x.d.store.ListFailoverOverrides()) != 0 {
				t.Errorf("calls %v, records %+v, overrides %+v, want none", g.calls, x.d.store.ListFailoverMoves(), x.d.store.ListFailoverOverrides())
			}
			for _, kind := range []events.Kind{events.KindFailoverStarted, events.KindFailoverRoleMoved, events.KindFailoverCompleted, events.KindFailoverStopped} {
				if got := failoverEvents(x.d, kind); len(got) != 0 {
					t.Errorf("%s events = %d, want 0", kind, len(got))
				}
			}
		})
	}
}

// A hold set while a role waits for its handoff lets that role finish, and the
// record says a hold ended the move.
func TestAHoldLetsTheRoleInHandFinish(t *testing.T) {
	x, g := newGateFixture(t)
	waiting := true
	g.handoffs = func(_, role string) (team.RoleHandoffs, bool) {
		return team.RoleHandoffs{Waiting: []string{"demo/" + role + "-g1-0"}}, waiting
	}
	x.run(3)
	if !g.did("ask builder") {
		t.Fatalf("calls = %v, want builder asked", g.calls)
	}
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(2)
	waiting = false
	x.run(8)
	if x.state() != api.FailoverMoveStopped || x.on("builder") != "ultra-b" || x.on("supervisor") != "" {
		t.Fatalf("state %s, builder on %q, supervisor on %q, want stopped, ultra-b and its own", x.state(), x.on("builder"), x.on("supervisor"))
	}
	if m := x.d.store.ListFailoverMoves()[0]; !strings.Contains(m.Detail, "held") {
		t.Errorf("record says %q, want that the policy is held", m.Detail)
	}
	if s, f := len(failoverEvents(x.d, events.KindFailoverStopped)), len(failoverEvents(x.d, events.KindFailoverFault)); s != 1 || f != 0 {
		t.Errorf("stopped events = %d, fault events = %d, want 1 and 0", s, f)
	}
}

// A daemon stopped while a role was asked leaves that role's triggers off. The
// next one drops the requests, tries again if it cannot, and only then ends the
// record. It does so with the host switch off too: clear does not end a running
// record, so nothing else would.
func TestARestartDropsWhatTheLastDaemonAsked(t *testing.T) {
	for name, on := range map[string]bool{"switch on": true, "switch off": false} {
		t.Run(name, func(t *testing.T) {
			x, g := newGateFixture(t)
			g.handoffs = func(_, role string) (team.RoleHandoffs, bool) {
				return team.RoleHandoffs{Waiting: []string{"demo/" + role + "-g1-0"}}, true
			}
			x.run(3)
			if !g.did("ask builder") {
				t.Fatalf("calls = %v, want builder asked", g.calls)
			}
			g.calls, g.dropErr = nil, errors.New("store write")
			x.r = &failoverRunner{store: x.d.store, teams: g, events: x.d.events, on: on, dir: t.TempDir()}
			x.run(2)
			if x.state() != api.FailoverMoveRunning || len(g.calls) == 0 {
				t.Fatalf("state = %s, calls = %v, want running while the drop fails", x.state(), g.calls)
			}
			g.dropErr = nil
			x.run(3)
			if x.state() != api.FailoverMoveFault || !g.did("drop builder") {
				t.Errorf("state = %s, calls = %v, want fault with builder dropped", x.state(), g.calls)
			}
			if got := failoverEvents(x.d, events.KindFailoverFault); len(got) != 1 {
				t.Errorf("fault events = %d, want 1", len(got))
			}
		})
	}
}

// The role that waits on a second move stays on the account the first one put
// it on, not on the role's own.
func TestASecondMoveKeepsTheWaitingRoleOnTheFirstMovesAccount(t *testing.T) {
	x, g := newGateFixture(t)
	if err := x.d.store.PutAccount(&api.Account{Name: "ultra-c", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"}}); err != nil {
		t.Fatal(err)
	}
	x.p.Accounts = []string{"ultra-a", "ultra-b", "ultra-c"}
	if err := x.d.store.PutFailover(&x.p); err != nil {
		t.Fatal(err)
	}
	if err := x.d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: x.p.Name, Team: "alpha", Roles: x.p.Roles, From: "ultra-a", To: "ultra-b"}); err != nil {
		t.Fatal(err)
	}
	for _, role := range x.p.Roles {
		endSeats(t, x, role)
		g.seat(role, role+"-g1-0", "/logins/b")
	}
	g.ask = func(_, role string) (bool, error) {
		if got := x.on(role); got != "ultra-b" {
			t.Errorf("ask %s: the role is on %q, want ultra-b until its shift", role, got)
		}
		return false, nil
	}
	for range 12 {
		x.now = x.now.Add(5 * time.Second)
		x.f.now = x.now
		p := x.offer()
		p.From, p.To = "ultra-b", "ultra-c"
		x.r.tick([]failoverProposal{p}, x.now)
	}
	if x.state() != api.FailoverMoveDone || x.on("builder") != "ultra-c" || x.on("supervisor") != "ultra-c" {
		t.Errorf("state %s, builder on %q, supervisor on %q, want done and both on ultra-c", x.state(), x.on("builder"), x.on("supervisor"))
	}
}

// Two policies over two teams both finish; one move is not the other's
// leftover.
func TestTwoTeamsMoveWithoutFaultingEachOther(t *testing.T) {
	x, g := newGateFixture(t)
	if err := x.d.store.CreateTeam(&api.Team{Workspace: "demo", Name: "beta", Roles: []api.Role{{Name: "worker", Runtime: api.Runtime{Name: "claude", Command: "sleep"}, Shift: &api.ShiftPolicy{Handoff: "/h/{session}.md"}}}}); err != nil {
		t.Fatal(err)
	}
	q := x.p
	q.Name, q.Team, q.Roles = "beta-off-ultra", "beta", []string{"worker"}
	if err := x.d.store.PutFailover(&q); err != nil {
		t.Fatal(err)
	}
	worker := func(name, home string) {
		s := &api.Session{Workspace: "demo", Team: "beta", Role: "worker", Name: name, State: api.SessionRunning, CreatedAt: x.now}
		if err := s.SetHome(api.HomeFromAccount, home); err != nil {
			t.Fatal(err)
		}
		if err := x.d.store.CreateSession(s); err != nil {
			t.Fatal(err)
		}
	}
	worker("worker-g1-0", "/logins/a")
	g.shift = func(key, _ string) (bool, error) {
		if key != "demo/beta" {
			return false, nil
		}
		if err := x.d.store.DeleteSession("demo/worker-g1-0"); err != nil {
			t.Fatal(err)
		}
		_, env := x.d.store.AccountForSeat("demo", "beta", "worker")
		worker("worker-g2-0", env["CLAUDE_CONFIG_DIR"])
		return true, nil
	}
	for range 30 {
		x.now = x.now.Add(5 * time.Second)
		x.f.now = x.now
		p, o := x.offer(), x.offer()
		o.Policy = q
		x.r.tick([]failoverProposal{p, o}, x.now)
	}
	done := map[string]string{}
	for _, m := range x.d.store.ListFailoverMoves() {
		done[m.Team] += m.State
	}
	if len(done) != 2 || done["alpha"] != api.FailoverMoveDone || done["beta"] != api.FailoverMoveDone {
		t.Errorf("moves = %v, want alpha and beta done once each", done)
	}
}

// Before any role has moved, clear's reply does not say that every role did.
func TestClearDoesNotSayAPendingRoleMoved(t *testing.T) {
	d := failoverDaemon(t)
	if err := d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", Pending: []string{"builder"}, From: "ultra-a", To: "ultra-b"}); err != nil {
		t.Fatal(err)
	}
	got := string(d.handleFailoverClear(mustParams(t, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"})).Result)
	if !strings.Contains(got, "override cleared") || strings.Contains(got, "every role") {
		t.Errorf("clear says %q, want the override cleared and no role said to have moved", got)
	}
}
