package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/team"
)

// lateFail lets one more write through once the handoffs are read, which is the
// shift's own save, and fails the rest.
type lateFail struct{ *liveStep }

func (l *lateFail) RoleHandoffsOf(key, role string) team.RoleHandoffs {
	left := 1
	l.store.FailWritesForTest(func() error {
		if left > 0 {
			left--
			return nil
		}
		return errors.New("disk full")
	})
	return l.fakeStep.RoleHandoffsOf(key, role)
}

// A shift that never began, on a store that could not say so, ends with the
// store's reason and no command for that role.
func TestAnOverrideThatWasNotStoredEndsAsNotShifted(t *testing.T) {
	x, l, _ := newLiveFixture(t)
	x.r.teams = &lateFail{liveStep: l}
	x.run(2)
	x.d.store.FailWritesForTest(nil)
	x.r.teams = l
	x.run(3)

	m := theMove(t, x)
	if m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "disk full") {
		t.Errorf("move = %s %q, want a fault with the store's reason", m.State, m.Detail)
	}
	if strings.Contains(m.Detail, "--role builder") || strings.Contains(m.Detail, "not confirmed") {
		t.Errorf("detail = %q, want builder neither shifted nor to be shifted back", m.Detail)
	}
}

// A move stopped before its first role was not cleared by anyone.
func TestAMoveStoppedBeforeItsFirstRoleKeepsItsReason(t *testing.T) {
	x := newRunFixture(t)
	x.run(1)
	x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
	x.f.missing = false
	setPhase(t, x, api.ShiftNone)
	m := theMove(t, x)
	m.Step, m.State = "", api.FailoverMoveStopped
	m.Detail = "the policy is held"
	if err := x.d.store.PutFailoverMove(&m); err != nil {
		t.Fatal(err)
	}
	if v := moveView(t, x); v.MoveCleared {
		t.Errorf("shown as cleared: %+v", v.Move)
	}
}

func TestNoShiftIsNamedForATeamThatIsGone(t *testing.T) {
	x := movedOne(t)
	x.run(1)
	if err := x.d.store.DeleteTeam("demo/alpha"); err != nil {
		t.Fatal(err)
	}
	x.run(3)
	m := theMove(t, x)
	if m.State != api.FailoverMoveFault || strings.Contains(m.Detail, "marvel shift") {
		t.Errorf("move = %s %q, want a fault that names no shift", m.State, m.Detail)
	}
}

func TestTheRefusalSpeaksOfThePolicysRoles(t *testing.T) {
	x := stoppedAfterBuilder(t)
	if _, err := x.d.store.ReleaseFailover(api.FailoverHoldPolicy, "demo", x.p.Name); err != nil {
		t.Fatal(err)
	}
	err := x.d.store.FailoverMoveRefusal(x.p, "ultra-a", "ultra-b")
	if err == nil || !strings.Contains(err.Error(), "the policy's roles") || strings.Contains(err.Error(), "the whole team") {
		t.Errorf("refusal = %v, want the policy's roles", err)
	}
}
