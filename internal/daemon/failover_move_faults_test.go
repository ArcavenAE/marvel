package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// liveStep is the real controller over a real store for the calls that write
// the team. A test arms a failed write around one of them.
type liveStep struct {
	*fakeStep
	c                   *team.Controller
	failShift, failDrop int
}

func (l *liveStep) AskRoleHandoffs(key, role string) error {
	l.calls = append(l.calls, "ask "+role)
	seats := l.store.ListSessionsByTeamRole("demo", "alpha", role)
	return l.store.UpdateTeam(key, func(tm *api.Team) error {
		if tm.ShiftRequests == nil {
			tm.ShiftRequests = map[string]api.ShiftRequest{}
		}
		for _, r := range tm.Roles {
			if r.Name != role {
				continue
			}
			for _, s := range seats {
				tm.ShiftRequests[s.Key()] = api.ShiftRequest{
					Session: s.Key(), Role: role, Cause: api.HandoffCauseFailover, RequestedAt: l.now,
					AskedHandoff: r.Shift.Handoff, AskedMarker: r.Shift.HandoffMarker, HandoffWritten: true,
				}
			}
		}
		return nil
	})
}

func (l *liveStep) armed(n *int, call func() error) error {
	if *n > 0 {
		*n--
		l.store.FailWritesForTest(func() error { return errors.New("disk full") })
		defer l.store.FailWritesForTest(nil)
	}
	return call()
}

func (l *liveStep) ShiftAskedRole(key, role string) error {
	l.calls = append(l.calls, "shift "+role)
	return l.armed(&l.failShift, func() error { return l.c.ShiftAskedRole(key, role) })
}

func (l *liveStep) DropRoleHandoffs(key, role string) error {
	l.calls = append(l.calls, "drop "+role)
	return l.armed(&l.failDrop, func() error { return l.c.DropRoleHandoffs(key, role) })
}

// newLiveFixture is the run fixture on a store with a file behind it.
func newLiveFixture(t *testing.T) (*runFixture, *liveStep, string) {
	t.Helper()
	x := newRunFixture(t)
	path := filepath.Join(t.TempDir(), "state.db")
	if err := x.d.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.d.store.CloseBolt() })
	l := &liveStep{fakeStep: x.f, c: team.NewController(x.d.store, nil)}
	x.r.teams = l
	return x, l, path
}

// The shift runs in the store although its write failed, so the role's account
// stays where that shift launches.
func TestAShiftThatStartedButWasNotSavedKeepsItsAccount(t *testing.T) {
	x, l, _ := newLiveFixture(t)
	l.failShift = 1
	x.run(2)

	tm, err := x.d.store.GetTeam("demo/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if tm.Shift.Phase == api.ShiftNone || len(tm.Shift.Roles) != 1 {
		t.Fatalf("setup: shift = %+v, want one role's shift running", tm.Shift)
	}
	role := tm.Shift.Roles[0]
	if got := x.on(role); got != "ultra-b" {
		t.Errorf("role %s is on %s while its shift launches, want ultra-b", role, got)
	}
	m := theMove(t, x)
	if m.State != api.FailoverMoveRunning || m.ShiftedAt.IsZero() {
		t.Errorf("move = %s %q shifted %v, want running with the role in hand", m.State, m.Detail, m.ShiftedAt)
	}
}

// A dropped request whose write failed is not back after a restart once the
// move has ended.
func TestAMoveEndsOnlyWhenTheDroppedRequestsAreSaved(t *testing.T) {
	x, l, path := newLiveFixture(t)
	x.f.missing, l.failDrop = true, 1
	x.run(4)
	if got := x.state(); got != api.FailoverMoveFault {
		t.Fatalf("setup: move = %s, want a fault", got)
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
	if len(tm.ShiftRequests) != 0 {
		t.Errorf("requests after a restart = %+v, want none", tm.ShiftRequests)
	}
}

// No seat is asked without the before record, also when the fault that says so
// could not be saved at first.
func TestNoSeatIsAskedAfterTheBeforeRecordAndTheFaultBothFail(t *testing.T) {
	x, l, _ := newLiveFixture(t)
	blocked := filepath.Join(t.TempDir(), "records")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	x.r.dir = blocked
	x.r.teams = &dropFails{liveStep: l}
	x.run(1)
	x.d.store.FailWritesForTest(nil)
	x.r.teams = l
	x.run(3)

	for _, c := range l.calls {
		if strings.HasPrefix(c, "ask ") {
			t.Fatalf("calls = %v, want no seat asked", l.calls)
		}
	}
	m := theMove(t, x)
	if m.State != api.FailoverMoveFault || !strings.Contains(m.Detail, "before record") {
		t.Errorf("move = %s %q, want a fault naming the before record", m.State, m.Detail)
	}
}

// dropFails fails every write from the first drop on, so the fault that follows
// is not saved.
type dropFails struct{ *liveStep }

func (d *dropFails) DropRoleHandoffs(_, _ string) error {
	d.store.FailWritesForTest(func() error { return errors.New("disk full") })
	return nil
}

// A restart during a role's shift leaves the shift running. Clearing before it
// ends would start its later seats on the first login.
func TestAFaultDuringAShiftSaysToWaitForItFirst(t *testing.T) {
	x, l, _ := newLiveFixture(t)
	x.f.seat("builder", "builder-g1-1", "/logins/a")
	x.run(2)
	tm, err := x.d.store.GetTeam("demo/alpha")
	if err != nil {
		t.Fatal(err)
	}
	if tm.Shift.Phase == api.ShiftNone {
		t.Fatalf("setup: no shift running, calls %v", l.calls)
	}
	x.r = &failoverRunner{store: x.d.store, teams: l, events: x.d.events, on: true, dir: t.TempDir()}
	x.run(1)

	m := theMove(t, x)
	if m.State != api.FailoverMoveFault {
		t.Fatalf("setup: move = %s, want a fault", m.State)
	}
	wait := strings.Index(m.Detail, "wait until the team's shift or seat replacement has ended")
	if wait < 0 || wait > strings.Index(m.Detail, "marvel failover clear") {
		t.Errorf("detail = %q, want the wait named before clear", m.Detail)
	}
	for _, ev := range failoverEvents(x.d, events.KindFailoverFault) {
		said := ev.Message
		wait := strings.Index(said, "wait until the team's shift or seat replacement has ended")
		if wait < 0 || wait > strings.Index(said, "marvel failover clear") {
			t.Errorf("event = %q, want the wait named before clear", said)
		}
	}
}
