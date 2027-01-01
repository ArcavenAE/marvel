package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// stoppedAfterBuilder is a move held once builder, a role of two seats, moved.
func stoppedAfterBuilder(t *testing.T) *runFixture {
	t.Helper()
	x := newRunFixture(t)
	x.f.seat("builder", "builder-g1-1", "/logins/a")
	for i := 0; i < 8 && (len(x.d.store.ListFailoverMoves()) == 0 || len(theMove(t, x).Moved) == 0); i++ {
		x.run(1)
	}
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(1)
	if got := x.state(); got != api.FailoverMoveStopped {
		t.Fatalf("setup: move = %s, want stopped", got)
	}
	return x
}

func says(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s lacks %q: %q", what, w, got)
		}
	}
}

func TestTheWayBackSaysAManualShiftAsksOnlyTheOldestSeat(t *testing.T) {
	x := stoppedAfterBuilder(t)
	says(t, "way back", theMove(t, x).Detail, "asks only the role's oldest live seat", "ends the others unasked", "save their work first")
}

func TestTheRefusalAfterAStopSaysWhatTheWayBackCosts(t *testing.T) {
	x := stoppedAfterBuilder(t)
	if _, err := x.d.store.ReleaseFailover(api.FailoverHoldPolicy, "demo", x.p.Name); err != nil {
		t.Fatal(err)
	}
	err := x.d.store.FailoverMoveRefusal(x.p, "ultra-a", "ultra-b")
	if err == nil {
		t.Fatal("setup: the move is not refused")
	}
	says(t, "refusal", err.Error(), "wait until the team's shift or seat replacement has ended",
		"asks only the role's oldest live seat", "ends the others unasked", "save their work first",
		"after the cooldown and, with the default limit of one move in a window, not before the recorded reset")
}

func TestAStandingReplacementSaysToWaitToo(t *testing.T) {
	x := newRunFixture(t)
	for i := 0; i < 8 && (len(x.d.store.ListFailoverMoves()) == 0 || len(theMove(t, x).Moved) == 0); i++ {
		x.run(1)
	}
	editTeam(t, x, func(tm *api.Team) {
		tm.Replacements = map[string]api.Replacement{"demo/supervisor-g1-0": {Predecessor: "demo/supervisor-g1-0", Successor: "demo/supervisor-g1-1", Role: "supervisor", StartedAt: x.now}}
	})
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.run(1)
	if got := x.state(); got != api.FailoverMoveStopped {
		t.Fatalf("setup: move = %s, want stopped", got)
	}
	says(t, "way back", theMove(t, x).Detail, "wait until the team's shift or seat replacement has ended")
}

// An apply that omits a policy disables it and keeps it, so clear still finds
// it in the middle of a move.
func TestClearWorksForAPolicyAnApplyOmitted(t *testing.T) {
	x := stoppedAfterBuilder(t)
	if err := x.d.store.DisableOmittedFailovers("demo", x.p.Source, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if got := failoverCall(t, x.d.handleFailoverClear, daemonrpc.FailoverParams{Policy: "demo/" + x.p.Name}); got != "" {
		t.Errorf("clear: %s", got)
	}
}

func TestAClearedMoveIsMarkedSoAndDated(t *testing.T) {
	x := stoppedAfterBuilder(t)
	if v := x.d.store.ListFailoverViews()[0]; v.MoveCleared {
		t.Errorf("cleared before clear: %+v", v.Move)
	}
	if theMove(t, x).EndedAt.IsZero() {
		t.Errorf("a stopped move has no end time")
	}
	if _, _, err := x.d.store.ClearFailover("demo", x.p.Name); err != nil {
		t.Fatal(err)
	}
	if v := x.d.store.ListFailoverViews()[0]; !v.MoveCleared {
		t.Errorf("not marked cleared after clear: %+v", v.Move)
	}
}

// A pending role outside a narrowed scope that is not on from would be taken to
// from's Prior, the account the move leaves.
func TestAMoveIsRefusedWhileAPendingRoleOutsideTheScopeIsElsewhere(t *testing.T) {
	x := newRunFixture(t)
	c := api.Account{Name: "ultra-c", Harness: "claude", Metered: true, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/logins/c"}}
	if err := x.d.store.PutAccount(&c); err != nil {
		t.Fatal(err)
	}
	p := x.p
	p.Accounts, p.Roles = []string{"ultra-a", "ultra-b", "ultra-c"}, []string{"builder"}
	if err := x.d.store.PutFailover(&p); err != nil {
		t.Fatal(err)
	}
	o := api.FailoverOverride{Workspace: "demo", Policy: p.Name, Team: "alpha", From: "ultra-a", To: "ultra-b", Roles: []string{"builder"}, Pending: []string{"supervisor"}, SetAt: time.Now()}
	if err := x.d.store.PutFailoverOverride(&o); err != nil {
		t.Fatal(err)
	}
	if err := x.d.store.FailoverMoveRefusal(p, "ultra-b", "ultra-c"); err == nil || !strings.Contains(err.Error(), "marvel failover clear") || !strings.Contains(err.Error(), "supervisor") {
		t.Errorf("refusal = %v, want one naming supervisor and clear", err)
	}
	o.Roles, o.Pending = []string{"builder", "supervisor"}, nil
	if err := x.d.store.PutFailoverOverride(&o); err != nil {
		t.Fatal(err)
	}
	if err := x.d.store.FailoverMoveRefusal(p, "ultra-b", "ultra-c"); err != nil {
		t.Errorf("the plain case is refused: %v", err)
	}
}

// A daemon with no record directory cannot write the before record.
func TestNoSeatIsAskedWithNoRecordDirectory(t *testing.T) {
	x := newRunFixture(t)
	x.r.dir = ""
	x.run(3)
	if len(x.f.calls) > 0 && strings.HasPrefix(x.f.calls[0], "ask ") {
		t.Errorf("calls = %v, want no seat asked", x.f.calls)
	}
	if m := theMove(t, x); m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "before record") {
		t.Errorf("move = %s %q, want a fault naming the before record", m.State, m.Detail)
	}
}
