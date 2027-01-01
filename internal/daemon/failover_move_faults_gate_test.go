package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// Added cases for failed writes and for a fault during a shift: what a wrong
// fix could do and still pass failover_move_faults_test.go.

const waitForShift = "wait until the team's shift or seat replacement has ended"

// endShift ends the running shift as the controller would: the role's seats
// are replaced by one on the login the store gives it, or on home when set.
func endShift(t *testing.T, x *runFixture, home string) {
	t.Helper()
	tm, err := x.d.store.GetTeam("demo/alpha")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range tm.Shift.Roles {
		_, env := x.d.store.AccountForSeat("demo", "alpha", role)
		to := home
		if to == "" {
			to = env["CLAUDE_CONFIG_DIR"]
		}
		if to == "" {
			to = "/logins/a"
		}
		endSeats(t, x, role)
		x.f.seat(role, role+"-g2-0", to)
	}
	editTeam(t, x, func(tm *api.Team) { tm.Shift = api.ShiftState{} })
}

func storeWritesFail(x *runFixture, fail bool) {
	if !fail {
		x.d.store.FailWritesForTest(nil)
		return
	}
	x.d.store.FailWritesForTest(func() error { return errors.New("disk full") })
}

func asked(l *liveStep) bool {
	return slices.ContainsFunc(l.calls, func(c string) bool { return strings.HasPrefix(c, "ask ") })
}

// The move whose shift was not saved at first goes on like any other.
func TestAMoveGoesOnAfterAShiftThatWasNotSaved(t *testing.T) {
	x, l, _ := newLiveFixture(t)
	l.failShift = 1
	for range 12 {
		x.run(1)
		if tm, err := x.d.store.GetTeam("demo/alpha"); err == nil && tm.Shift.Phase != api.ShiftNone {
			endShift(t, x, "")
		}
	}
	m := theMove(t, x)
	if m.State != api.FailoverMoveDone || x.on("builder") != "ultra-b" || x.on("supervisor") != "ultra-b" {
		t.Errorf("move = %s %q, builder on %q, supervisor on %q, want done and both on ultra-b", m.State, m.Detail, x.on("builder"), x.on("supervisor"))
	}
	for _, role := range []string{"builder", "supervisor"} {
		if n := len(slices.DeleteFunc(slices.Clone(l.calls), func(c string) bool { return c != "shift "+role })); n != 1 {
			t.Errorf("role %s was shifted %d times, want once: %v", role, n, l.calls)
		}
	}
}

// otherShift starts another role's shift just before the move asks for its own.
type otherShift struct {
	*liveStep
	t *testing.T
	x *runFixture
}

func (o *otherShift) ShiftAskedRole(key, role string) error {
	editTeam(o.t, o.x, func(tm *api.Team) {
		tm.Shift = api.ShiftState{Phase: api.ShiftLaunching, Roles: []string{"supervisor"}, StartedAt: o.now}
	})
	return o.liveStep.ShiftAskedRole(key, role)
}

// A running shift of another role does not mean the move's own began: the
// refusal puts the role's account back.
func TestARefusalBesideAnotherRolesShiftPutsTheAccountBack(t *testing.T) {
	x, l, _ := newLiveFixture(t)
	x.r.teams = &otherShift{liveStep: l, t: t, x: x}
	x.run(3)
	if !slices.Contains(l.calls, "shift builder") {
		t.Fatalf("setup: calls = %v, want builder's shift tried", l.calls)
	}
	if got := x.on("builder"); got != "" {
		t.Errorf("builder is on %s after a refused shift, want its own account", got)
	}
	if m := theMove(t, x); m.State != api.FailoverMoveFault || !m.ShiftedAt.IsZero() {
		t.Errorf("move = %s %q shifted %v, want a fault with no shift begun", m.State, m.Detail, m.ShiftedAt)
	}
}

// Each failed drop keeps the move open, not only the first one.
func TestAMoveStaysOpenWhileTheDropIsNotSaved(t *testing.T) {
	x, l, path := newLiveFixture(t)
	editTeam(t, x, func(tm *api.Team) {
		tm.ShiftRequests = map[string]api.ShiftRequest{
			"demo/supervisor-g1-0": {Session: "demo/supervisor-g1-0", Role: "supervisor", Cause: api.ShiftTriggerMaxAge, RequestedAt: x.now},
		}
	})
	x.f.missing, l.failDrop = true, 3
	for range 12 {
		x.run(1)
		if l.failDrop == 0 {
			break
		}
		if got := x.state(); got != api.FailoverMoveRunning {
			t.Fatalf("move = %s with %d drops still to fail, want running", got, l.failDrop)
		}
	}
	x.run(3)
	if got := x.state(); got != api.FailoverMoveFault {
		t.Fatalf("move = %s, want a fault once the drop is saved", got)
	}
	if err := x.d.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	again := api.NewStore()
	if err := again.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.CloseBolt() }()
	tm, err := again.GetTeam("demo/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, kept := tm.ShiftRequests["demo/supervisor-g1-0"]; !kept || len(tm.ShiftRequests) != 1 {
		t.Errorf("requests after a restart = %+v, want only the supervisor's max-age one", tm.ShiftRequests)
	}
}

// failAll refuses the drop too while the store's writes fail.
type failAll struct{ *liveStep }

func (f *failAll) DropRoleHandoffs(_, role string) error {
	f.calls = append(f.calls, "drop "+role)
	storeErr := errors.New("disk full")
	f.store.FailWritesForTest(func() error { return storeErr })
	return storeErr
}

// With no before record nobody is asked, however long the writes fail and
// whether the drop or the fault is what could not be stored.
func TestNoSeatIsAskedWhileOrAfterTheFaultCannotBeStored(t *testing.T) {
	for name, wrap := range map[string]func(*liveStep) roleStepper{
		"the drop fails too":   func(l *liveStep) roleStepper { return &failAll{liveStep: l} },
		"only the fault fails": func(l *liveStep) roleStepper { return &dropFails{liveStep: l} },
	} {
		t.Run(name, func(t *testing.T) {
			x, l, _ := newLiveFixture(t)
			blocked := filepath.Join(t.TempDir(), "records")
			if err := os.WriteFile(blocked, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			x.r.dir, x.r.teams = blocked, wrap(l)
			x.run(4)
			if got := x.state(); got != api.FailoverMoveRunning {
				t.Fatalf("setup: move = %s, want the record still running", got)
			}
			storeWritesFail(x, false)
			x.r.teams = l
			x.run(4)
			if asked(l) {
				t.Errorf("calls = %v, want no seat asked", l.calls)
			}
			if m := theMove(t, x); m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "before record") {
				t.Errorf("move = %s %q, want a fault naming the before record", m.State, m.Detail)
			}
		})
	}
}

// waitsFirst requires the wait before clear in the record, and in the fault's
// event.
func waitsFirst(t *testing.T, x *runFixture) {
	t.Helper()
	said := []string{theMove(t, x).Detail}
	for _, ev := range failoverEvents(x.d, events.KindFailoverFault) {
		said = append(said, ev.Message)
	}
	for _, s := range said {
		wait, clear := strings.Index(s, waitForShift), strings.Index(s, "marvel failover clear")
		if clear < 0 {
			t.Fatalf("setup: %q names no clear", s)
		}
		if wait < 0 || wait > clear {
			t.Errorf("%q does not name the wait before clear", s)
		}
	}
}

// Every fault while a shift runs says to wait, not only the one of a restart.
func TestEveryFaultDuringAShiftSaysToWait(t *testing.T) {
	t.Run("the role's shift is past its bound", func(t *testing.T) {
		x, _, _ := newLiveFixture(t)
		x.run(3)
		x.now = x.now.Add(failoverShiftBound + time.Minute)
		x.run(1)
		if got := x.state(); got != api.FailoverMoveFault {
			t.Fatalf("setup: move = %s, want a fault", got)
		}
		waitsFirst(t, x)
	})
	t.Run("another shift is past its bound", func(t *testing.T) {
		x := movedOne(t)
		setPhase(t, x, api.ShiftLaunching)
		x.run(2)
		x.now = x.now.Add(failoverShiftBound + time.Minute)
		x.run(1)
		if got := x.state(); got != api.FailoverMoveFault {
			t.Fatalf("setup: move = %s, want a fault", got)
		}
		waitsFirst(t, x)
	})
}

// movedOne is a move with builder moved and supervisor still to go.
func movedOne(t *testing.T) *runFixture {
	t.Helper()
	x := newRunFixture(t)
	for range 8 {
		if x.run(1); len(theMove(t, x).Moved) == 1 {
			return x
		}
	}
	t.Fatal("setup: no role moved")
	return nil
}

// A stop while another shift runs gives the same clear command, so it says to
// wait as well.
func TestAStopDuringAShiftSaysToWait(t *testing.T) {
	x := movedOne(t)
	setPhase(t, x, api.ShiftLaunching)
	x.run(1)
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(2)
	if got := x.state(); got != api.FailoverMoveStopped {
		t.Fatalf("setup: move = %s, want stopped", got)
	}
	waitsFirst(t, x)
}

// With the shift over there is nothing to wait for, also when the record still
// has the role in hand.
func TestAFaultAfterTheShiftDoesNotSayToWait(t *testing.T) {
	x, _, _ := newLiveFixture(t)
	x.run(2)
	endShift(t, x, "/logins/a")
	if m := theMove(t, x); m.ShiftedAt.IsZero() {
		t.Fatalf("setup: move = %+v, want the role in hand", m)
	}
	x.run(1)
	m := theMove(t, x)
	if m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "marvel failover clear") {
		t.Fatalf("setup: move = %s %q, want a fault that names clear", m.State, m.Detail)
	}
	if strings.Contains(m.Detail, waitForShift) {
		t.Errorf("detail = %q, want no wait: no shift is running", m.Detail)
	}
}
