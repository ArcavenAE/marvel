package team

import (
	"slices"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The role step of a relogin move (design section 5.1): ask every seat of a
// role for its handoff without shifting, report written or missing, then
// shift.

type stepFixture struct {
	*legFixture
	asked []string
	role  string
	seats []string
}

func newStepFixture(t *testing.T, ws string) *stepFixture {
	t.Helper()
	dir := t.TempDir()
	role := maxAgeRole(dir)
	role.Name = testSupervisorRole
	role.Replicas = 2
	f := &stepFixture{role: role.Name}
	f.legFixture = &legFixture{deliverFixture: &deliverFixture{listFixture: newListFixture(t, ws, role), pub: &fakePublisher{}, dir: dir}}
	f.ctrl.Publisher = f.pub
	f.ctrl.Notify = func(s api.Session, _, _ string) error {
		f.asked = append(f.asked, s.Key())
		return nil
	}
	for i := range 2 {
		f.seedReplica(i, time.Minute)
		f.seats = append(f.seats, ws+"/squad-"+role.Name+"-g1-"+string(rune('0'+i)))
	}
	return f
}

func (f *stepFixture) write(seat int) {
	f.t.Helper()
	writeHandoff(f.t, f.dir, "squad-"+f.role+"-g1-"+string(rune('0'+seat)), "notes\nEND HANDOFF\n")
}

func (f *stepFixture) ask() {
	f.t.Helper()
	if err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role); err != nil {
		f.t.Fatalf("ask: %v", err)
	}
}

// tick runs the triggers twice, so a handoff read that started is taken.
func (f *stepFixture) tick() api.Team {
	f.evaluate()
	f.ctrl.handoffProbes.wait()
	f.clock.Advance(time.Second)
	got := f.evaluate()
	f.ctrl.handoffProbes.wait()
	return got
}

func TestEverySeatOfTheRoleIsAskedOnceAndNothingShifts(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-ask")
	f.ask()
	f.ask()
	slices.Sort(f.asked)
	if !slices.Equal(f.asked, f.seats) {
		t.Errorf("asked = %v, want each seat once: %v", f.asked, f.seats)
	}
	f.write(0)
	f.write(1)
	got := f.tick()
	if got.Shift.Phase != api.ShiftNone {
		t.Errorf("shift phase = %q with both markers written, want no shift until it is called for", got.Shift.Phase)
	}
	if len(got.ShiftRequests) != 2 {
		t.Errorf("requests = %+v, want one per seat, kept", got.ShiftRequests)
	}
	for _, r := range got.ShiftRequests {
		if r.Cause != "failover" {
			t.Errorf("request cause = %q, want failover", r.Cause)
		}
	}
}

func TestTheRoleShiftsOnlyWhenEveryHandoffIsWritten(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-shift")
	f.ask()
	f.write(0)
	got := f.tick()
	st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role)
	if !slices.Equal(st.Written, f.seats[:1]) || !slices.Equal(st.Waiting, f.seats[1:]) || len(st.Missing) != 0 {
		t.Errorf("handoffs = %+v, want the first written and the second waiting", st)
	}
	if err := f.ctrl.ShiftAskedRole(f.teamKey, f.role); err == nil {
		t.Error("shifted with a handoff still waited for, want a refusal")
	}
	f.write(1)
	f.tick()
	if err := f.ctrl.ShiftAskedRole(f.teamKey, f.role); err != nil {
		t.Fatalf("shift with every handoff written: %v", err)
	}
	got, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		t.Fatal(err)
	}
	if got.Shift.Phase == api.ShiftNone || !slices.Equal(got.Shift.Roles, []string{f.role}) || len(got.Shift.HandoffRequests) != 2 {
		t.Errorf("shift = %+v, want the role shifting with both requests", got.Shift)
	}
}

func TestAMissingHandoffIsReportedAndStopsTheShift(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-missing")
	f.ask()
	f.write(0)
	f.tick()
	f.clock.Advance(api.DefaultShiftHandoffWindow)
	f.tick()
	f.tick()
	st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role)
	if !slices.Equal(st.Missing, f.seats[1:]) || len(st.Waiting) != 0 {
		t.Errorf("handoffs = %+v, want the second missing", st)
	}
	if err := f.ctrl.ShiftAskedRole(f.teamKey, f.role); err == nil {
		t.Error("shifted with a handoff missing, want a refusal")
	}
	// A marker that arrives late starts nothing by itself.
	f.write(1)
	if got := f.tick(); got.Shift.Phase != api.ShiftNone {
		t.Errorf("shift phase = %q after a late marker, want none", got.Shift.Phase)
	}
}

func TestARoleThatCannotBeAskedIsRefused(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*api.Team){
		"no handoff": func(tm *api.Team) { tm.Roles[0].Shift.Handoff = "" },
		"shifting":   func(tm *api.Team) { tm.Shift.Phase = api.ShiftLaunching },
		"hibernated": func(tm *api.Team) { tm.Hibernate = &api.HibernateMark{} },
	} {
		f := newStepFixture(t, "test-step-refused")
		if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { edit(live); return nil }); err != nil {
			t.Fatal(err)
		}
		if err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role); err == nil || len(f.asked) != 0 {
			t.Errorf("%s: err = %v, asked %v; want a refusal and no seat asked", name, err, f.asked)
		}
	}
}
