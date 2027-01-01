package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// Added cases for the review fixes: what a wrong fix could do and still pass
// failover_review_run_test.go.

// Every role of the scope is looked at, a handoff with no path is none, and a
// seat that failed is not a live one. The reason is said once.
func TestEveryRoleIsReadyBeforeAMoveStarts(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *runFixture)
		want []string
	}{
		{"the last role declares no handoff", func(t *testing.T, x *runFixture) {
			editTeam(t, x, func(tm *api.Team) { tm.Roles[0].Shift = nil })
		}, []string{"role supervisor", "declares no handoff"}},
		{"a shift policy with no handoff path", func(t *testing.T, x *runFixture) {
			editTeam(t, x, func(tm *api.Team) { tm.Roles[1].Shift = &api.ShiftPolicy{} })
		}, []string{"role builder", "declares no handoff"}},
		{"the last role has no seat", func(t *testing.T, x *runFixture) { endSeats(t, x, "supervisor") }, []string{"role supervisor", "no live seat"}},
		{"the only seat failed", func(t *testing.T, x *runFixture) {
			if err := x.d.store.UpdateSession("demo/builder-g1-0", func(s *api.Session) error { s.State = api.SessionFailed; return nil }); err != nil {
				t.Fatal(err)
			}
		}, []string{"role builder", "no live seat"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newRunFixture(t)
			editPolicy(t, x, func(p *api.Failover) { p.AllowNoHandoff = true })
			tc.edit(t, x)
			notStarted(t, x, tc.want...)
			if len(x.f.calls) != 0 {
				t.Errorf("calls = %v, want nobody asked", x.f.calls)
			}
			n := 0
			for _, ev := range x.d.events.Snapshot(events.Filter{}, 0) {
				if strings.Contains(ev.Message, "not started") {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d events say not started after three ticks, want 1", n)
			}
		})
	}
}

// A move onto an account with no login of its own could never be confirmed, so
// no seat is asked for it.
func TestAMoveOntoAnAccountWithNoLoginAsksNobody(t *testing.T) {
	x := newRunFixture(t)
	onSecondAccount(t, x, nil)
	x.offerFrom("ultra-b", "ultra-c", 5)
	if len(x.f.calls) != 0 {
		t.Errorf("calls = %v, want nobody asked", x.f.calls)
	}
}

// onSecondAccount puts the whole scope on ultra-b and adds ultra-c after it.
func onSecondAccount(t *testing.T, x *runFixture, env map[string]string) {
	t.Helper()
	if err := x.d.store.PutAccount(&api.Account{Name: "ultra-c", Harness: "claude", Metered: true, Env: env}); err != nil {
		t.Fatal(err)
	}
	editPolicy(t, x, func(p *api.Failover) { p.Accounts = []string{"ultra-a", "ultra-b", "ultra-c"} })
	if err := x.d.store.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: x.p.Name, Team: "alpha", Roles: x.p.Roles, From: "ultra-a", To: "ultra-b"}); err != nil {
		t.Fatal(err)
	}
	for _, role := range x.p.Roles {
		endSeats(t, x, role)
		x.f.seat(role, role+"-g1-0", "/logins/b")
	}
}

func (x *runFixture) offerFrom(from, to string, ticks int) {
	for range ticks {
		x.now = x.now.Add(5 * time.Second)
		x.f.now = x.now
		p := x.offer()
		p.From, p.To = from, to
		x.r.tick([]failoverProposal{p}, x.now)
	}
}

// A role whose shift never began is where it was: it is not being replaced and
// there is nothing to shift back.
func TestARoleNotYetShiftedIsNotSaidToBeReplaced(t *testing.T) {
	for name, set := range map[string]func(*fakeStep){
		"handoff missing": func(f *fakeStep) { f.missing = true },
		"shift refused":   func(f *fakeStep) { f.shiftErr = errors.New("restart budget") },
	} {
		t.Run(name, func(t *testing.T) {
			x := newRunFixture(t)
			set(x.f)
			x.run(8)
			m := theMove(t, x)
			if m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "on ultra-a: builder, supervisor") ||
				strings.Contains(m.Detail, "being replaced") || strings.Contains(m.Detail, "marvel shift") {
				t.Errorf("state = %s, detail = %q, want a fault with both roles on ultra-a and no role to shift back", m.State, m.Detail)
			}
		})
	}
}

// The way back names every role that moved.
func TestAStoppedMoveNamesEveryMovedRole(t *testing.T) {
	x := newRunFixture(t)
	editTeam(t, x, func(tm *api.Team) {
		tm.Roles = append(tm.Roles, api.Role{Name: "helper", Runtime: api.Runtime{Name: "claude", Command: "sleep"}, Shift: &api.ShiftPolicy{Handoff: "/h/{session}.md"}})
	})
	x.f.now = x.now.Add(-time.Hour)
	x.f.seat("helper", "helper-g1-0", "/logins/a")
	editPolicy(t, x, func(p *api.Failover) { p.Roles = []string{"supervisor", "builder", "helper"} })
	for range 12 {
		if x.run(1); slices.Contains(x.f.calls, "ask helper") {
			break
		}
	}
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(8)
	m := theMove(t, x)
	for _, want := range []string{"marvel shift demo/alpha --role builder", "marvel shift demo/alpha --role helper"} {
		if !strings.Contains(m.Detail, want) {
			t.Errorf("detail lacks %q: %q", want, m.Detail)
		}
	}
	if m.State != api.FailoverMoveStopped || strings.Contains(m.Detail, "--role supervisor") {
		t.Errorf("state = %s, detail = %q, want stopped with no word of shifting the supervisor, which never moved", m.State, m.Detail)
	}
}

// On a second move the roles that wait are on the first move's account. Clear
// takes that away from them too, so they are shifted back as well.
func TestAStoppedSecondMoveNamesTheWaitingRoleToo(t *testing.T) {
	x := newRunFixture(t)
	onSecondAccount(t, x, map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"})
	x.offerFrom("ultra-b", "ultra-c", 2)
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(8)
	m := theMove(t, x)
	if m.State != api.FailoverMoveStopped || !slices.Equal(m.Moved, []string{"builder"}) {
		t.Fatalf("state = %s, moved = %v, want stopped after builder", m.State, m.Moved)
	}
	for _, want := range []string{"marvel shift demo/alpha --role builder", "marvel shift demo/alpha --role supervisor"} {
		if !strings.Contains(m.Detail, want) {
			t.Errorf("detail lacks %q, and that role is not on the first login: %q", want, m.Detail)
		}
	}
}

// When the step cannot be saved nothing else has changed either: a restarted
// seat of the role still starts on the old account.
func TestAStepThatCannotBeSavedLeavesTheRoleWhereItWas(t *testing.T) {
	x, g := newGateFixture(t)
	g.handoffs = func(_, role string) (team.RoleHandoffs, bool) {
		m := theMove(t, x)
		m.State = api.FailoverMoveFault
		if err := x.d.store.PutFailoverMove(&m); err != nil {
			t.Fatal(err)
		}
		return team.RoleHandoffs{Written: []string{"demo/" + role}}, true
	}
	x.run(3)
	if got := x.on("builder"); got != "" {
		t.Errorf("builder is on %q with no shift begun, want its own", got)
	}
}

// Another shift may begin between two roles, when the next ask would be
// refused. It is waited for there too, and its bound runs from when it was
// seen, not from the start of a long move.
func TestAnotherShiftBetweenTwoRolesIsAWait(t *testing.T) {
	x, g := newGateFixture(t)
	g.ask = func(_, role string) (bool, error) {
		tm, err := x.d.store.GetTeam("demo/alpha")
		if err != nil {
			t.Fatal(err)
		}
		if tm.Shift.Phase != api.ShiftNone {
			return true, errors.New("shift already in progress")
		}
		return false, nil
	}
	for range 8 {
		if x.run(1); len(theMove(t, x).Moved) == 1 {
			break
		}
	}
	setPhase(t, x, api.ShiftLaunching)
	x.run(3)
	if m := theMove(t, x); m.State != api.FailoverMoveRunning {
		t.Fatalf("state = %s, detail = %q, want running while the other shift runs", m.State, m.Detail)
	}
	setPhase(t, x, api.ShiftNone)
	x.run(8)
	if x.state() != api.FailoverMoveDone {
		t.Errorf("state = %s after the other shift ended, want done", x.state())
	}
}

// The role's own window is what marvel waits for a handoff, so no bound of the
// move is shorter. A shift seen after that wait gets its own time.
func TestALongHandoffWindowIsNotCutShort(t *testing.T) {
	x, g := newGateFixture(t)
	editTeam(t, x, func(tm *api.Team) { tm.Roles[1].Shift.HandoffWindow = 2 * time.Hour })
	waiting := true
	g.handoffs = func(_, role string) (team.RoleHandoffs, bool) {
		return team.RoleHandoffs{Waiting: []string{"demo/" + role + "-g1-0"}}, waiting
	}
	x.run(3)
	x.now = x.now.Add(115 * time.Minute)
	x.run(2)
	if m := theMove(t, x); m.State != api.FailoverMoveRunning {
		t.Fatalf("state = %s, detail = %q inside the role's two hour window, want running", m.State, m.Detail)
	}
	waiting = false
	setPhase(t, x, api.ShiftLaunching)
	x.run(3)
	if m := theMove(t, x); m.State != api.FailoverMoveRunning {
		t.Fatalf("state = %s, detail = %q seconds after another shift began, want running", m.State, m.Detail)
	}
	setPhase(t, x, api.ShiftNone)
	// The supervisor's ask comes two hours into the move and has its own time.
	for range 8 {
		if x.run(1); len(theMove(t, x).Moved) == 1 {
			waiting = true
		}
	}
	if m := theMove(t, x); m.State != api.FailoverMoveRunning || !g.did("ask supervisor") {
		t.Fatalf("state = %s, detail = %q, calls = %v, want running on the supervisor", m.State, m.Detail, g.calls)
	}
	waiting = false
	x.run(8)
	if x.state() != api.FailoverMoveDone {
		t.Errorf("state = %s, want done", x.state())
	}
}

// The policy that waited gets its move when the first one ends, and the two
// never run together.
func TestThePolicyThatWaitedMovesNext(t *testing.T) {
	x := newRunFixture(t)
	editPolicy(t, x, func(p *api.Failover) { p.Roles = []string{"builder"} })
	first := x.p
	other := x.p
	other.Name, other.Roles = "beta-off", []string{"supervisor"}
	if err := x.d.store.PutFailover(&other); err != nil {
		t.Fatal(err)
	}
	for range 24 {
		x.now = x.now.Add(5 * time.Second)
		x.f.now = x.now
		a, b := x.offer(), x.offer()
		a.Policy, b.Policy = first, other
		x.r.tick([]failoverProposal{a, b}, x.now)
		running := 0
		for _, m := range x.d.store.ListFailoverMoves() {
			if m.State == api.FailoverMoveRunning {
				running++
			}
		}
		if running > 1 {
			t.Fatalf("%d moves running in one team, want at most one", running)
		}
	}
	if x.on("builder") != "ultra-b" || x.on("supervisor") != "ultra-b" {
		t.Errorf("builder on %q, supervisor on %q, want both moved, one policy after the other", x.on("builder"), x.on("supervisor"))
	}
}

// The order is the team controller's own: global_role none opts a role named
// supervisor out. A role that supervises another team goes last too.
func TestTheSupervisingRoleGoesLast(t *testing.T) {
	for name, tc := range map[string]struct {
		edit  func(*api.Team)
		first string
	}{
		"global_role none opts the name out": {func(tm *api.Team) {
			tm.Roles[0].GlobalRole, tm.Roles[1].GlobalRole = api.GlobalRoleNone, api.GlobalRoleSupervisor
		}, "ask supervisor"},
		"a role that supervises": {func(tm *api.Team) {
			tm.Roles[0].GlobalRole, tm.Roles[1].Supervises = api.GlobalRoleNone, []string{"beta"}
		}, "ask supervisor"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newRunFixture(t)
			editTeam(t, x, tc.edit)
			// Listed first, so only its kind puts builder last.
			editPolicy(t, x, func(p *api.Failover) { p.Roles = []string{"builder", "supervisor"} })
			x.run(1)
			if want := []string{tc.first}; !slices.Equal(x.f.calls, want) {
				t.Errorf("calls = %v, want %v", x.f.calls, want)
			}
		})
	}
}

// A report still has the policies judged at once; it is only the move it does
// not step.
func TestAnAccountReportStillJudgesThePolicies(t *testing.T) {
	d := newHandlerDaemon(t)
	token := tokenedSession(t, d, "seat")
	d.failoverEval = newFailoverEvaluator(t.TempDir())
	if err := d.store.UpdateSession("ws/seat", func(s *api.Session) error {
		s.BackendCredentialSource, s.AccountHome = "ambient", "/logins/a"
		return s.SetHome(api.HomeFromAccount, "/logins/a")
	}); err != nil {
		t.Fatal(err)
	}
	for name, home := range map[string]string{"ultra-a": "/logins/a", "ultra-b": "/logins/b"} {
		if err := d.store.PutAccount(&api.Account{Name: name, Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": home}}); err != nil {
			t.Fatal(err)
		}
	}
	foPolicy(t, d, nil)
	postReading(t, d, token, "seven_day", 30, acctT0.Add(time.Hour), acctT0)
	if got := foView(t, d).Decision; got == "" {
		t.Error("no decision after an account report, want the policy judged")
	}
}
