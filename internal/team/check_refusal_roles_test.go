package team

// One message names every role a cause refuses, a stop of marvel leaves no
// role out, and a launch refusal never removes the only seat a role has left.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// checkRefused asks for the role's verdict until it is in, which records the
// refusal without a pass of the controller.
func (f *restartFixture) checkRefused(key, role string) {
	f.t.Helper()
	tm, err := f.store.GetTeam(key)
	if err != nil {
		f.t.Fatal(err)
	}
	for range 100 {
		refused, pending := f.ctrl.sessMgr.CheckStart(f.ctrl.successor(&tm, roleOf(&tm, role)))
		if refused {
			return
		}
		if !pending {
			f.t.Fatalf("control: %s was not refused", role)
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatalf("control: the check of %s never answered", role)
}

// namesRoles asserts that text holds the release command of each role.
func namesRoles(t *testing.T, text, key string, roles ...string) {
	t.Helper()
	for _, role := range roles {
		if want := "marvel reset-health " + key + " --role " + role; !strings.Contains(text, want) {
			t.Errorf("message %q does not name %q", text, want)
		}
	}
}

func TestOneMessageNamesEveryRoleOfACause(t *testing.T) {
	pub := &fakePublisher{}
	f := newCheckFixture(t, pub)
	f.refuseAll()
	key := f.addTeam("check-both", definitionRole("builder", 1), definitionRole("tester", 1))
	f.checkRefused(key, "builder")
	f.checkRefused(key, "tester")
	f.passes(1)
	got := reports(pub, "check-both")
	if len(got) != 1 {
		t.Fatalf("messages to the supervisor = %d, want 1: %q", len(got), got)
	}
	namesRoles(t, got[0], key, "builder", "tester")
	f.passes(15)
	if n := sends(pub); n != 1 {
		t.Errorf("sends after unchanged passes = %d, want 1", n)
	}
}

func TestARoleThatJoinsACauseIsTold(t *testing.T) {
	pub := &fakePublisher{}
	f := newCheckFixture(t, pub)
	f.refuseAll()
	key := f.addTeam("check-join", definitionRole("builder", 1), definitionRole("tester", 1))
	f.checkRefused(key, "builder")
	// The first pass tells of builder alone and starts tester's check.
	f.passes(1)
	if got := reports(pub, "check-join"); len(got) != 1 {
		t.Fatalf("messages after the first pass = %d, want 1: %q", len(got), got)
	}
	f.passes(15)
	got := reports(pub, "check-join")
	if len(got) != 2 {
		t.Fatalf("messages once tester is refused too = %d, want 2: %q", len(got), got)
	}
	namesRoles(t, got[1], key, "builder", "tester")

	// One released while the other stands: no message until it is refused
	// again, and then one.
	if _, err := f.ctrl.sessMgr.ReleaseLibraryHold("check-join", "squad", "builder"); err != nil {
		t.Fatal(err)
	}
	f.passes(1)
	if n := sends(pub); n != 2 {
		t.Errorf("sends on the pass after the release = %d, want 2", n)
	}
	f.passes(15)
	got = reports(pub, "check-join")
	if len(got) != 3 || sends(pub) != 3 {
		t.Fatalf("messages = %d, sends = %d, want 3 and 3: %q", len(got), sends(pub), got)
	}
	namesRoles(t, got[2], key, "builder", "tester")
}

// stoppedMidShift asserts that no role was left out and that the shift still
// names builder.
func (f *restartFixture) stoppedMidShift(key string) api.Team {
	f.t.Helper()
	tm, err := f.store.GetTeam(key)
	if err != nil {
		f.t.Fatal(err)
	}
	if !slices.Contains(tm.Shift.Roles, "builder") {
		f.t.Errorf("shift roles = %v in phase %q, want builder kept", tm.Shift.Roles, tm.Shift.Phase)
	}
	if n := f.said(events.KindSessionPlacementRefused, "shift leaves out role"); n != 0 {
		f.t.Errorf("left-out events = %d, want 0", n)
	}
	return tm
}

func TestAStopDuringAShiftsCheckLeavesNoVerdict(t *testing.T) {
	f, key := startedRoles(t, "check-stop", &fakePublisher{}, definitionRole("builder", 1))
	if err := f.ctrl.InitiateShift(key, "builder"); err != nil {
		t.Fatal(err)
	}
	f.ctrl.sessMgr.StopChecks()
	f.passes(15)
	tm := f.stoppedMidShift(key)
	if tm.Shift.Phase != api.ShiftChecking || len(tm.Shift.Checked) != 0 {
		t.Errorf("phase = %q, verdicts = %v, want checking with none", tm.Shift.Phase, tm.Shift.Checked)
	}
}

func TestAStopDuringAShiftsLaunchLeavesTheRoleIn(t *testing.T) {
	f, key := startedRoles(t, "check-stop-launch", &fakePublisher{}, definitionRole("builder", 1))
	if err := f.ctrl.InitiateShift(key, "builder"); err != nil {
		t.Fatal(err)
	}
	if !f.passUntil(func() bool {
		tm, err := f.store.GetTeam(key)
		return err == nil && tm.Shift.Phase == api.ShiftLaunching
	}) {
		t.Fatal("control: the shift never left the checking step")
	}
	f.ctrl.sessMgr.StopChecks()
	f.passes(15)
	f.stoppedMidShift(key)
}

func TestARefusalAtLaunchKeepsTheOnlySeatLeft(t *testing.T) {
	const ws = "check-last"
	f, key := startedRoles(t, ws, &fakePublisher{}, definitionRole("builder", 1))
	seats := func() []api.Session { return f.store.ListSessionsByTeamRole(ws, "squad", "builder") }
	alive := func() []string { return keysOf(aliveSessions(seats())) }
	old := seats()[0]
	if err := f.ctrl.InitiateShift(key, "builder"); err != nil {
		t.Fatal(err)
	}
	if !f.passUntil(func() bool {
		tm, err := f.store.GetTeam(key)
		return err == nil && tm.Shift.Phase == api.ShiftLaunching
	}) {
		t.Fatal("control: the shift never left the checking step")
	}
	tm, err := f.store.GetTeam(key)
	if err != nil {
		t.Fatal(err)
	}
	role := roleOf(&tm, "builder")
	successor := f.ctrl.successor(&tm, role)
	if !f.passUntilCreated(successor) {
		t.Fatal("control: no successor was made")
	}
	if err := f.store.UpdateSession(old.Key(), func(s *api.Session) error {
		s.State = api.SessionFailed
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.ctrl.mu.Lock()
	f.ctrl.leaveOutRole(&tm, role)
	f.ctrl.mu.Unlock()
	if got := alive(); !slices.Equal(got, []string{successor.Key()}) {
		t.Fatalf("seats after the refusal = %v, want the successor %s", got, successor.Key())
	}
	f.passes(20)
	if got := alive(); !slices.Equal(got, []string{successor.Key()}) {
		t.Fatalf("seats after the repair passes = %v, want %s alone", got, successor.Key())
	}
	// The next shift replaces the kept seat, under a name of its own.
	if err := f.ctrl.InitiateShift(key, "builder"); err != nil {
		t.Fatal(err)
	}
	if !f.ended(key) {
		t.Fatal("the next shift did not end")
	}
	if got := alive(); len(got) != 1 || got[0] == successor.Key() {
		t.Errorf("seats after the next shift = %v, want one new seat in place of %s", got, successor.Key())
	}
}

// passUntilCreated makes the session, asking again while its check runs. No
// pass of the controller runs between.
func (f *restartFixture) passUntilCreated(sess *api.Session) bool {
	for range 100 {
		if f.ctrl.sessMgr.Create(sess) == nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}
