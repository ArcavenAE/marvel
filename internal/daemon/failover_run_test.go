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

// The executor of a relogin move (aae-orc-4kpzt, part 3b), over a scratch
// store and a stand-in for the team controller. Accounts are made up.

// fakeStep stands in for the role step. A shift ends the role's seats and
// starts one on the account the override gives the role.
type fakeStep struct {
	t                         *testing.T
	store                     *api.Store
	now                       time.Time
	calls                     []string
	missing                   bool
	shiftErr, dropErr         error
	stall, wrongHome, unknown bool
	gen                       int
}

func (f *fakeStep) AskRoleHandoffs(_, role string) error {
	f.calls = append(f.calls, "ask "+role)
	return nil
}

func (f *fakeStep) RoleHandoffsOf(_, role string) team.RoleHandoffs {
	if f.missing {
		return team.RoleHandoffs{Missing: []string{"demo/" + role}}
	}
	return team.RoleHandoffs{Written: []string{"demo/" + role}}
}

func (f *fakeStep) ShiftAskedRole(_, role string) error {
	f.calls = append(f.calls, "shift "+role)
	if f.shiftErr != nil {
		return f.shiftErr
	}
	if f.stall {
		if err := f.store.UpdateTeam("demo/alpha", func(tm *api.Team) error { tm.Shift.Phase = api.ShiftLaunching; return nil }); err != nil {
			f.t.Fatal(err)
		}
		return nil
	}
	for _, s := range f.store.ListSessionsByTeamRole("demo", "alpha", role) {
		if err := f.store.DeleteSession(s.Key()); err != nil {
			f.t.Fatal(err)
		}
	}
	_, env := f.store.AccountForSeat("demo", "alpha", role)
	home := env["CLAUDE_CONFIG_DIR"]
	if f.wrongHome {
		home = "/logins/a"
	}
	f.gen++
	f.seat(role, role+"-g2-0", home)
	return nil
}

func (f *fakeStep) DropRoleHandoffs(_, role string) error {
	f.calls = append(f.calls, "drop "+role)
	return f.dropErr
}

func (f *fakeStep) seat(role, name, home string) {
	s := &api.Session{Workspace: "demo", Team: "alpha", Role: role, Name: name, State: api.SessionRunning, CreatedAt: f.now.Add(time.Second)}
	if !f.unknown {
		if err := s.SetHome(api.HomeFromAccount, home); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.store.CreateSession(s); err != nil {
		f.t.Fatal(err)
	}
}

type runFixture struct {
	r   *failoverRunner
	f   *fakeStep
	p   api.Failover
	now time.Time
	d   *Daemon
}

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	d := failoverDaemon(t)
	roles := []api.Role{}
	for _, name := range []string{"supervisor", "builder"} {
		roles = append(roles, api.Role{Name: name, Runtime: api.Runtime{Name: "claude", Command: "sleep"}, Shift: &api.ShiftPolicy{Handoff: "/h/{session}.md"}})
	}
	if err := d.store.CreateTeam(&api.Team{Workspace: "demo", Name: "alpha", Roles: roles}); err != nil {
		t.Fatal(err)
	}
	p := d.store.ListFailovers()[0]
	p.Mode, p.Roles = api.FailoverModeEnabled, []string{"supervisor", "builder"}
	if err := d.store.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f := &fakeStep{t: t, store: d.store, now: now.Add(-time.Hour)}
	for _, role := range p.Roles {
		f.seat(role, role+"-g1-0", "/logins/a")
	}
	f.now = now
	return &runFixture{r: &failoverRunner{store: d.store, teams: f, events: d.events, on: true, dir: t.TempDir()}, f: f, p: p, now: now, d: d}
}

// run ticks the runner, a few seconds apart, with the policy proposing.
func (x *runFixture) run(ticks int) {
	for range ticks {
		x.now = x.now.Add(5 * time.Second)
		x.f.now = x.now
		var prop []failoverProposal
		if len(x.d.store.ListFailoverMoves()) == 0 {
			prop = []failoverProposal{{Policy: x.p, From: "ultra-a", To: "ultra-b", Why: "seven_day at 95 percent", ResetsAt: x.now.Add(48 * time.Hour)}}
		}
		x.r.tick(prop, x.now)
	}
}

func (x *runFixture) state() string {
	moves := x.d.store.ListFailoverMoves()
	if len(moves) != 1 {
		return "no one record"
	}
	return moves[0].State
}

func (x *runFixture) on(role string) string {
	name, _ := x.d.store.AccountForSeat("demo", "alpha", role)
	return name
}

func TestNothingMovesUnlessEverySwitchSaysSo(t *testing.T) {
	for name, change := range map[string]func(*runFixture){
		"host switch off": func(x *runFixture) { x.r.on = false },
		"dry-run":         func(x *runFixture) { x.p.Mode = api.FailoverModeDryRun },
		"disabled":        func(x *runFixture) { x.p.Enabled = false },
		"swap-team":       func(x *runFixture) { x.p.Action = api.FailoverActionSwapTeam },
		"no roles named":  func(x *runFixture) { x.p.Roles = nil },
	} {
		t.Run(name, func(t *testing.T) {
			x := newRunFixture(t)
			change(x)
			if err := x.d.store.PutFailover(&x.p); err != nil {
				t.Fatal(err)
			}
			x.run(5)
			if len(x.f.calls) != 0 || len(x.d.store.ListFailoverMoves()) != 0 {
				t.Errorf("calls %v, records %+v, want neither", x.f.calls, x.d.store.ListFailoverMoves())
			}
		})
	}
}

func TestAMoveShiftsEachRoleInTurnWithTheSupervisorLast(t *testing.T) {
	x := newRunFixture(t)
	x.run(12)
	want := []string{"ask builder", "shift builder", "ask supervisor", "shift supervisor"}
	got := slices.DeleteFunc(slices.Clone(x.f.calls), func(c string) bool { return strings.HasPrefix(c, "drop") })
	if !slices.Equal(slices.Compact(got), want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if x.state() != api.FailoverMoveDone || x.on("builder") != "ultra-b" || x.on("supervisor") != "ultra-b" {
		t.Errorf("state %s, builder on %q, supervisor on %q, want done and both on ultra-b", x.state(), x.on("builder"), x.on("supervisor"))
	}
	for kind, n := range map[events.Kind]int{events.KindFailoverStarted: 1, events.KindFailoverRoleMoved: 2, events.KindFailoverCompleted: 1} {
		if got := failoverEvents(x.d, kind); len(got) != n {
			t.Errorf("%s events = %d, want %d", kind, len(got), n)
		}
	}
	for _, ev := range failoverEvents(x.d, events.KindFailoverRoleMoved) {
		for _, want := range []string{"ultra-a", "ultra-b", "seven_day at 95 percent"} {
			if !strings.Contains(ev.Message, want) {
				t.Errorf("role-moved %q does not say %q", ev.Message, want)
			}
		}
		if ev.Role != "builder" && ev.Role != "supervisor" {
			t.Errorf("role-moved names role %q", ev.Role)
		}
	}
}

// Every failure faults the move, drops the role's requests so its triggers are
// on again, and leaves each role on a known account.
func TestAFailureFaultsTheMoveAndEndsTheRoleStep(t *testing.T) {
	for name, tc := range map[string]struct {
		break_  func(*fakeStep)
		builder string
	}{
		"a handoff missing":          {func(f *fakeStep) { f.missing = true }, ""},
		"the shift refused":          {func(f *fakeStep) { f.shiftErr = errors.New("restart budget") }, ""},
		"a new seat on another home": {func(f *fakeStep) { f.wrongHome = true }, "ultra-b"},
		"a new seat with no home":    {func(f *fakeStep) { f.unknown = true }, "ultra-b"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newRunFixture(t)
			tc.break_(x.f)
			x.run(8)
			if x.state() != api.FailoverMoveFault {
				t.Errorf("state = %s, want fault", x.state())
			}
			if !slices.Contains(x.f.calls, "drop builder") || slices.Contains(x.f.calls, "ask supervisor") {
				t.Errorf("calls = %v, want builder's requests dropped and no other role asked", x.f.calls)
			}
			if x.on("builder") != tc.builder || x.on("supervisor") != "" {
				t.Errorf("builder on %q, supervisor on %q, want %q and its own", x.on("builder"), x.on("supervisor"), tc.builder)
			}
			if got := failoverEvents(x.d, events.KindFailoverFault); len(got) != 1 {
				t.Errorf("fault events = %d, want 1", len(got))
			}
		})
	}
}

func TestAShiftThatDoesNotFinishFaultsTheMove(t *testing.T) {
	x := newRunFixture(t)
	x.f.stall = true
	x.run(4)
	if x.state() != api.FailoverMoveRunning {
		t.Fatalf("state = %s, want running inside the bound", x.state())
	}
	x.now = x.now.Add(16 * time.Minute)
	x.run(1)
	if x.state() != api.FailoverMoveFault {
		t.Errorf("state = %s, want fault after the bound", x.state())
	}
}

func TestAHoldStopsTheMoveAfterTheRoleItIsOn(t *testing.T) {
	x := newRunFixture(t)
	x.run(2)
	if _, err := x.d.store.HoldFailover(api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name}); err != nil {
		t.Fatal(err)
	}
	x.run(8)
	if x.state() != api.FailoverMoveStopped || slices.Contains(x.f.calls, "ask supervisor") {
		t.Errorf("state = %s, calls = %v, want stopped with the supervisor not asked", x.state(), x.f.calls)
	}
}

// A daemon stopped in mid-move: the next one faults it, and the moved and the
// unmoved role each keep their own account.
func TestARunningMoveAtStartBecomesAFault(t *testing.T) {
	x := newRunFixture(t)
	for range 12 {
		x.run(1)
		if x.on("builder") == "ultra-b" {
			break
		}
	}
	x.f.calls = nil
	x.r = &failoverRunner{store: x.d.store, teams: x.f, events: x.d.events, on: true, dir: t.TempDir()}
	x.run(3)
	if x.state() != api.FailoverMoveFault {
		t.Errorf("state = %s, want fault", x.state())
	}
	if x.on("builder") != "ultra-b" || x.on("supervisor") != "" {
		t.Errorf("builder on %q, supervisor on %q, want ultra-b and its own", x.on("builder"), x.on("supervisor"))
	}
	if slices.ContainsFunc(x.f.calls, func(c string) bool { return strings.HasPrefix(c, "ask") || strings.HasPrefix(c, "shift") }) {
		t.Errorf("calls after the restart = %v, want drops only", x.f.calls)
	}
}

func TestAMoveStaysOpenWhileItsRequestsCannotBeDropped(t *testing.T) {
	x := newRunFixture(t)
	x.f.missing, x.f.dropErr = true, errors.New("store write")
	x.run(5)
	if x.state() != api.FailoverMoveRunning {
		t.Fatalf("state = %s, want running while the drop fails", x.state())
	}
	x.f.dropErr = nil
	x.run(2)
	if x.state() != api.FailoverMoveFault {
		t.Errorf("state = %s, want fault once dropped", x.state())
	}
}
