package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// Added cases for what a person reads after a move: what a wrong fix could do
// and still pass failover_move_second_test.go.

const shiftCost = "asks only the role's oldest live seat"

// A fault's way back costs the same as a stop's, and one that names no role to
// shift has no cost to tell.
func TestAFaultsWayBackSaysWhatItCostsWhenThereIsOne(t *testing.T) {
	x := movedOne(t)
	x.f.missing = true
	x.run(3)
	if got := x.state(); got != api.FailoverMoveFault {
		t.Fatalf("setup: move = %s, want a fault", got)
	}
	says(t, "way back", theMove(t, x).Detail, shiftCost, "ends the others unasked", "save their work first")

	x = newRunFixture(t)
	x.f.missing = true
	x.run(3)
	if got := x.state(); got != api.FailoverMoveFault {
		t.Fatalf("setup: move = %s, want a fault", got)
	}
	if got := theMove(t, x).Detail; strings.Contains(got, shiftCost) {
		t.Errorf("detail = %q, want no cost: no role is to be shifted", got)
	}
}

// The wait comes before the command it is for.
func TestTheRefusalNamesTheWaitBeforeClear(t *testing.T) {
	x := stoppedAfterBuilder(t)
	if _, err := x.d.store.ReleaseFailover(api.FailoverHoldPolicy, "demo", x.p.Name); err != nil {
		t.Fatal(err)
	}
	err := x.d.store.FailoverMoveRefusal(x.p, "ultra-a", "ultra-b")
	if err == nil {
		t.Fatal("setup: the move is not refused")
	}
	wait, clear := strings.Index(err.Error(), "wait until the team's shift or seat replacement"), strings.Index(err.Error(), "marvel failover clear")
	if wait < 0 || wait > clear {
		t.Errorf("refusal = %q, want the wait before clear", err)
	}
}

func replacing(t *testing.T, x *runFixture) {
	t.Helper()
	editTeam(t, x, func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{"demo/supervisor-g1-0": {Predecessor: "demo/supervisor-g1-0", Successor: "demo/supervisor-g1-1", Role: "supervisor", StartedAt: x.now}}
	})
}

func TestAFaultDuringAReplacementSaysToWait(t *testing.T) {
	x := movedOne(t)
	replacing(t, x)
	x.run(2)
	x.now = x.now.Add(failoverShiftBound + time.Minute)
	x.run(1)
	if got := x.state(); got != api.FailoverMoveFault {
		t.Fatalf("setup: move = %s, want a fault", got)
	}
	waitsFirst(t, x)
}

// The replacement of a held role waits with its hold and blocks no shift, so
// waiting for it would have no end.
func TestAHeldRolesReplacementIsNotWaitedFor(t *testing.T) {
	x := movedOne(t)
	replacing(t, x)
	editTeam(t, x, func(tm *api.Team) {
		for i := range tm.Roles {
			if tm.Roles[i].Name == "supervisor" {
				tm.Roles[i].UnknownKeys = []string{"later"}
			}
		}
	})
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(1)
	m := theMove(t, x)
	if m.State != api.FailoverMoveStopped {
		t.Fatalf("setup: move = %s, want stopped", m.State)
	}
	if strings.Contains(m.Detail, waitForShift) {
		t.Errorf("detail = %q, want no wait", m.Detail)
	}
}

func moveView(t *testing.T, x *runFixture) api.FailoverView {
	t.Helper()
	v := x.d.store.ListFailoverViews()[0]
	if v.Move == nil {
		t.Fatal("setup: the view has no move")
	}
	return v
}

// Only a move that is over and whose fault is ended can be cleared. This fixture
// starts without an override; a move that began off the primary has one before
// its first role is shifted. Clear moves no seat.
func TestAnOpenMoveIsNotShownAsCleared(t *testing.T) {
	x := newRunFixture(t)
	x.run(1)
	if v := moveView(t, x); v.Move.State != api.FailoverMoveRunning || v.MoveCleared {
		t.Errorf("running: state %s, cleared %v, want running and not cleared", v.Move.State, v.MoveCleared)
	}
	x.f.missing = true
	x.run(3)
	if v := moveView(t, x); v.Move.State != api.FailoverMoveFault || v.MoveCleared {
		t.Errorf("fault: state %s, cleared %v, want a fault and not cleared", v.Move.State, v.MoveCleared)
	}
}

// Every way a move ends is dated, and clear does not change the date.
func TestEveryEndIsDatedAndClearKeepsIt(t *testing.T) {
	x := newRunFixture(t)
	x.run(1)
	if m := theMove(t, x); !m.EndedAt.IsZero() {
		t.Errorf("a running move ended at %v", m.EndedAt)
	}
	x.run(12)
	if m := theMove(t, x); m.State != api.FailoverMoveDone || m.EndedAt.IsZero() {
		t.Errorf("move = %s ended %v, want done with an end time", m.State, m.EndedAt)
	}
	if v := moveView(t, x); v.MoveCleared {
		t.Error("a done move whose override stands is shown as cleared")
	}

	x = movedOne(t)
	x.f.missing = true
	x.run(3)
	m := theMove(t, x)
	if m.State != api.FailoverMoveFault || m.EndedAt.IsZero() {
		t.Fatalf("move = %s ended %v, want a fault with an end time", m.State, m.EndedAt)
	}
	if _, _, err := x.d.store.ClearFailover("demo", x.p.Name); err != nil {
		t.Fatal(err)
	}
	v := moveView(t, x)
	if !v.MoveCleared || !v.Move.EndedAt.Equal(m.EndedAt) {
		t.Errorf("after clear: cleared %v, ended %v, want cleared and still %v", v.MoveCleared, v.Move.EndedAt, m.EndedAt)
	}
}

// A role the override holds outside the move's scope goes to the account the
// move leaves. That is a change unless it is there already.
func TestARoleOutsideTheScopeKeepsItsAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		scope, moved, pending []string
		to, prior             string
		from, onto            string
		passed                []string
		refused               string
	}{
		"moved, and the move leaves the primary": {
			scope: []string{"supervisor"}, moved: []string{"builder"}, pending: []string{"supervisor"}, to: "ultra-b", from: "ultra-a", onto: "ultra-c", refused: "builder",
		},
		"pending, left out by the proposal alone": {
			scope: []string{"builder", "supervisor"}, passed: []string{"builder"}, moved: []string{"builder"}, pending: []string{"supervisor"}, to: "ultra-b", from: "ultra-b", onto: "ultra-c", refused: "supervisor",
		},
		"pending on the account the move leaves": {
			scope: []string{"builder"}, pending: []string{"builder", "supervisor"}, to: "ultra-c", prior: "ultra-b", from: "ultra-b", onto: "ultra-c",
		},
		"pending on the primary the move leaves": {
			scope: []string{"builder"}, pending: []string{"builder", "supervisor"}, to: "ultra-b", from: "ultra-a", onto: "ultra-c",
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newRunFixture(t)
			if err := x.d.store.PutAccount(&api.Account{Name: "ultra-c", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"}}); err != nil {
				t.Fatal(err)
			}
			editPolicy(t, x, func(p *api.Failover) {
				p.Accounts, p.Roles = []string{"ultra-a", "ultra-b", "ultra-c"}, tc.scope
			})
			if err := x.d.store.PutFailoverOverride(&api.FailoverOverride{
				Workspace: "demo", Policy: x.p.Name, Team: "alpha", From: "ultra-a", To: tc.to, Prior: tc.prior,
				Roles: tc.moved, Pending: tc.pending, SetAt: x.now,
			}); err != nil {
				t.Fatal(err)
			}
			p := x.p
			if tc.passed != nil {
				p.Roles = tc.passed
			}
			// The store judges a start again as it writes the record.
			begin := x.d.store.BeginFailoverMove(p, &api.FailoverMove{
				Workspace: "demo", Policy: p.Name, From: tc.from, To: tc.onto, State: api.FailoverMoveRunning, StartedAt: x.now, ResetAt: x.now.Add(time.Hour),
			})
			if tc.refused == "" {
				if begin != nil {
					t.Errorf("refused, and every role stays where it is: %v", begin)
				}
				return
			}
			if begin == nil || !strings.Contains(begin.Error(), "role "+tc.refused) || !strings.Contains(begin.Error(), "marvel failover clear") {
				t.Errorf("refusal = %v, want one naming role %s and clear", begin, tc.refused)
			}
		})
	}
}

// The fault of a missing record directory is told once, and no later tick asks.
func TestNoRecordDirectoryIsOneFault(t *testing.T) {
	x := newRunFixture(t)
	x.r.dir = ""
	x.run(6)
	for _, c := range x.f.calls {
		if !strings.HasPrefix(c, "drop ") {
			t.Errorf("calls = %v, want drops only", x.f.calls)
			break
		}
	}
	if got := len(failoverEvents(x.d, events.KindFailoverFault)); got != 1 {
		t.Errorf("fault events = %d, want 1", got)
	}
	if got := len(failoverEvents(x.d, events.KindFailoverStarted)); got != 0 {
		t.Errorf("started events = %d, want none", got)
	}
}
