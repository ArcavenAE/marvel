package team

import (
	"slices"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// RB9 of docs/design/resume-on-boot.md (section 2.5, "How a role override
// acts"): a role whose effective resume_on_boot is off, in a team that resumes,
// is withheld from cold spawn and from firing until an operator posture write
// clears the list, while the team's other roles converge.

// bootWithheldRig is a team a reboot took, set up to resume: a standing worker
// with a lost seat, a standing "extra" role and a nightly scheduled role, the
// last two with resume_on_boot = false. It runs on a fake clock at 06:00 shared
// with the session manager, with no jitter, and a fresh alive stamp.
type bootWithheldRig struct {
	store *api.Store
	ctrl  *Controller
	clock *testClock
	ring  *events.Ring
}

func newBootWithheldRig(t *testing.T) *bootWithheldRig {
	t.Helper()
	off := false
	nightly := clockRole("Etc/UTC", shRuntime("exit 0"), nil)
	nightly.Name = "nightly"
	nightly.ResumeOnBoot = &off
	extra := sleepRole("extra", 1)
	extra.ResumeOnBoot = &off
	return newBootWithheldRigOf(t, []api.Role{sleepRole("worker", 1), extra, nightly}, nil)
}

// newBootWithheldRigOf builds the rig for the given roles. A non-nil teamOff
// sets the team's own resume_on_boot.
func newBootWithheldRigOf(t *testing.T, roles []api.Role, teamSetting *bool) *bootWithheldRig {
	t.Helper()
	skipIfNoTmux(t)
	store, mgr, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	r := &bootWithheldRig{store: store, ctrl: ctrl, clock: newTestClock(time.Date(2026, 10, 1, 6, 0, 0, 0, time.UTC)), ring: events.NewRing(400)}
	ctrl.Events, mgr.Events = r.ring, r.ring
	ctrl.now, mgr.Clock = r.clock.Now, r.clock.Now
	ctrl.jitter = func(time.Duration) time.Duration { return 0 }
	openStampedStore(t, store, r.clock.Now().Add(-time.Hour))

	createPostureTeam(t, store, "crew", api.PostureConverge, roles)
	if teamSetting != nil {
		if err := store.UpdateTeam(planTestWS+"/crew", func(live *api.Team) error {
			live.ResumeOnBoot = teamSetting
			return nil
		}); err != nil {
			t.Fatalf("set the team setting: %v", err)
		}
	}
	seedLostSeat(t, store, planTestWS, "crew", r.clock.Now().Add(-24*time.Hour))
	return r
}

func (r *bootWithheldRig) alive(role string) int {
	return api.CountAlive(r.store.ListSessionsByTeamRole(planTestWS, "crew", role))
}

func (r *bootWithheldRig) withheld(t *testing.T) []string {
	t.Helper()
	tm, err := r.store.GetTeam(planTestWS + "/crew")
	if err != nil {
		t.Fatalf("get crew: %v", err)
	}
	return tm.BootWithheld
}

// fireTime moves the clock to just after the nightly role's due time, with a
// reconcile before it so the schedule has seen the role once.
func (r *bootWithheldRig) fireTime() {
	r.ctrl.ReconcileOnce()
	r.clock.Advance(17*time.Minute + 30*time.Second)
	r.ctrl.ReconcileOnce()
}

// TestBootWithheldRolesStayOutWhileTheTeamConverges: the resumed team records
// the withheld roles, its standing worker spawns, and neither the withheld
// standing role nor the withheld nightly role spawns or fires.
func TestBootWithheldRolesStayOutWhileTheTeamConverges(t *testing.T) {
	r := newBootWithheldRig(t)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if tm, _ := r.store.GetTeam(planTestWS + "/crew"); tm.PostureSource != api.PostureSourceBoot {
		t.Fatalf("posture source = %q, want boot: the team must resume for this case to mean anything", tm.PostureSource)
	}
	if got := r.withheld(t); !slices.Equal(got, []string{"extra", "nightly"}) {
		t.Errorf("BootWithheld = %v, want [extra nightly]", got)
	}

	r.fireTime()
	if n := r.alive("worker"); n != 1 {
		t.Errorf("the standing worker has %d seat(s), want 1: the rest of the team converges", n)
	}
	if n := r.alive("extra"); n != 0 {
		t.Errorf("the withheld standing role spawned %d seat(s), want 0", n)
	}
	if n := len(r.store.ListSessionsByTeamRole(planTestWS, "crew", "nightly")); n != 0 {
		t.Errorf("the withheld nightly role fired %d run(s) at its due time, want 0", n)
	}
}

// TestBootWithheldRolesStartAfterAnOperatorConverge: marvel converge clears the
// list, the withheld standing role spawns on the next reconcile, and the nightly
// role fires at its next due time.
func TestBootWithheldRolesStartAfterAnOperatorConverge(t *testing.T) {
	r := newBootWithheldRig(t)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	r.ctrl.ReconcileOnce() // the schedule sees the nightly role once
	if got := r.withheld(t); len(got) != 2 {
		t.Errorf("BootWithheld = %v before the converge, want the two withheld roles", got)
	}

	if _, err := r.ctrl.SetConvergencePosture(planTestWS+"/crew", api.PostureConverge); err != nil {
		t.Fatalf("converge: %v", err)
	}
	if got := r.withheld(t); len(got) != 0 {
		t.Errorf("BootWithheld = %v after an operator converge, want empty", got)
	}
	r.ctrl.ReconcileOnce()
	if n := r.alive("extra"); n != 1 {
		t.Errorf("after the converge the withheld standing role has %d seat(s), want 1", n)
	}
	r.clock.Advance(17*time.Minute + 30*time.Second)
	r.ctrl.ReconcileOnce()
	if n := len(r.store.ListSessionsByTeamRole(planTestWS, "crew", "nightly")); n != 1 {
		t.Errorf("after the converge the nightly role fired %d run(s) at its due time, want 1", n)
	}
}

// TestBootWithheldRolesStartAfterAWake: a marvel wake is an operator posture
// write too, so it clears the list. The team is resumed, then hibernated and
// woken; the list empties and the withheld standing role starts. The nightly
// role is not asserted here: a waking team has its own start order for scheduled
// roles, which is not RB9.
func TestBootWithheldRolesStartAfterAWake(t *testing.T) {
	r := newBootWithheldRig(t)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	r.ctrl.ReconcileOnce() // the schedule sees the nightly role once
	if got := r.withheld(t); len(got) != 2 {
		t.Errorf("BootWithheld = %v before the wake, want the two withheld roles", got)
	}
	// An operator hibernated the team with no seat left to end, then woke it.
	if err := r.store.UpdateTeam(planTestWS+"/crew", func(live *api.Team) error {
		live.Hibernate = &api.HibernateMark{State: api.HibernateHibernated, Since: r.clock.Now(), Actor: "op", Source: "cli", Mode: api.HibernateModeHandoff}
		return nil
	}); err != nil {
		t.Fatalf("hibernate: %v", err)
	}
	for _, s := range r.store.ListSessionsByTeam(planTestWS, "crew") {
		if s.State.CountsAsAlive() {
			if err := r.ctrl.sessMgr.Delete(s.Key()); err != nil {
				t.Fatalf("end seat %s: %v", s.Key(), err)
			}
		}
	}

	if err := r.ctrl.Wake(planTestWS+"/crew", WakeOptions{Actor: "op", Source: "cli"}); err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if got := r.withheld(t); len(got) != 0 {
		t.Errorf("BootWithheld = %v after a wake, want empty", got)
	}
	for i := 0; i < 3; i++ {
		r.ctrl.ReconcileOnce()
		r.clock.Advance(31 * time.Second)
	}
	if n := r.alive("extra"); n != 1 {
		t.Errorf("after the wake the withheld standing role has %d seat(s), want 1", n)
	}
}

// TestBootWithheldSurvivesAnOperatorHold: a hold starts nothing, so it does not
// clear the list (director ruling, relayed by the supervisor, 2026-12-11). A
// converge after the hold clears it, and the withheld roles then start.
func TestBootWithheldSurvivesAnOperatorHold(t *testing.T) {
	r := newBootWithheldRig(t)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	r.ctrl.ReconcileOnce() // the schedule sees the nightly role once
	want := []string{"extra", "nightly"}
	if got := r.withheld(t); !slices.Equal(got, want) {
		t.Errorf("BootWithheld = %v before the hold, want %v", got, want)
	}

	if _, err := r.ctrl.SetConvergencePosture(planTestWS+"/crew", api.PostureHold); err != nil {
		t.Fatalf("hold: %v", err)
	}
	if got := r.withheld(t); !slices.Equal(got, want) {
		t.Errorf("BootWithheld = %v after an operator hold, want it left as it was: %v", got, want)
	}

	if _, err := r.ctrl.SetConvergencePosture(planTestWS+"/crew", api.PostureConverge); err != nil {
		t.Fatalf("converge: %v", err)
	}
	if got := r.withheld(t); len(got) != 0 {
		t.Errorf("BootWithheld = %v after a converge that followed the hold, want empty", got)
	}
	r.ctrl.ReconcileOnce()
	if n := r.alive("extra"); n != 1 {
		t.Errorf("after the converge the withheld standing role has %d seat(s), want 1", n)
	}
	r.clock.Advance(17*time.Minute + 30*time.Second)
	r.ctrl.ReconcileOnce()
	if n := len(r.store.ListSessionsByTeamRole(planTestWS, "crew", "nightly")); n != 1 {
		t.Errorf("after the converge the nightly role fired %d run(s) at its due time, want 1", n)
	}
}

// TestBootWithheldReverseCase is design section 2.5's reverse case: the team's
// setting is off and one role sets true. The team resumes, the list names the
// other roles, and only the true role spawns or fires.
func TestBootWithheldReverseCase(t *testing.T) {
	off, on := false, true
	worker := sleepRole("worker", 1)
	worker.ResumeOnBoot = &on
	nightly := clockRole("Etc/UTC", shRuntime("exit 0"), nil)
	nightly.Name = "nightly"
	r := newBootWithheldRigOf(t, []api.Role{worker, sleepRole("extra", 1), nightly}, &off)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if tm, _ := r.store.GetTeam(planTestWS + "/crew"); tm.PostureSource != api.PostureSourceBoot {
		t.Fatalf("posture source = %q, want boot: a team with one true role must resume", tm.PostureSource)
	}
	if got := r.withheld(t); !slices.Equal(got, []string{"extra", "nightly"}) {
		t.Errorf("BootWithheld = %v, want [extra nightly]", got)
	}
	r.fireTime()
	if n := r.alive("worker"); n != 1 {
		t.Errorf("the true role has %d seat(s), want 1", n)
	}
	if n := r.alive("extra"); n != 0 {
		t.Errorf("a role inheriting the team's off spawned %d seat(s), want 0", n)
	}
	if n := len(r.store.ListSessionsByTeamRole(planTestWS, "crew", "nightly")); n != 0 {
		t.Errorf("a scheduled role inheriting the team's off fired %d run(s), want 0", n)
	}
}

// TestBootWithheldCadenceOpensNoSlotUntilAConverge: the cadence clock is the
// third caller of the posture gate (cadence_clock.go). A withheld role with a
// cadence opens no slot at its due time, and opens one after an operator
// converge.
func TestBootWithheldCadenceOpensNoSlotUntilAConverge(t *testing.T) {
	off := false
	watch := sleepRole("watch", 1)
	watch.Cadence = cadenceRole().Cadence
	watch.ResumeOnBoot = &off
	r := newBootWithheldRigOf(t, []api.Role{sleepRole("worker", 1), watch}, nil)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if got := r.withheld(t); !slices.Equal(got, []string{"watch"}) {
		t.Errorf("BootWithheld = %v, want [watch]", got)
	}
	slots := func() []api.CadenceSlot {
		st, _ := r.store.GetCadenceStatus(planTestWS + "/crew/watch/sweep")
		return st.Slots
	}
	openSlots := func() int {
		n := 0
		for _, sl := range slots() {
			if sl.State == api.CadenceSlotOpen {
				n++
			}
		}
		return n
	}

	r.ctrl.ReconcileOnce()
	r.clock.Advance(17*time.Minute + 30*time.Second)
	r.ctrl.ReconcileOnce()
	if n := openSlots(); n != 0 {
		t.Errorf("the withheld role opened %d slot(s) at its due time, want 0", n)
	}

	if _, err := r.ctrl.SetConvergencePosture(planTestWS+"/crew", api.PostureConverge); err != nil {
		t.Fatalf("converge: %v", err)
	}
	r.ctrl.ReconcileOnce()
	r.clock.Advance(24 * time.Hour)
	r.ctrl.ReconcileOnce()
	if n := openSlots(); n != 1 {
		t.Errorf("after the converge the role has %d open slot(s) at its next due time, want 1", n)
	}
}

// TestBootWithheldSurvivesANonOperatorPostureWrite: only an operator posture
// write clears the list. The start-time derivation (InitConvergencePosture) is
// the other posture writer: a second pass over a resumed team that has no live
// seat yet rewrites its posture, and must leave the list as it was. (A crash or
// an admission refusal writes no posture, so the list is also checked after a
// reap of the lost seat.)
func TestBootWithheldSurvivesANonOperatorPostureWrite(t *testing.T) {
	r := newBootWithheldRig(t)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	want := []string{"extra", "nightly"}
	if got := r.withheld(t); !slices.Equal(got, want) {
		t.Errorf("BootWithheld = %v after the resume, want %v", got, want)
	}
	if err := r.ctrl.InitConvergencePosture(); err != nil {
		t.Fatalf("InitConvergencePosture: %v", err)
	}
	if got := r.withheld(t); !slices.Equal(got, want) {
		t.Errorf("BootWithheld = %v after a start-time posture write, want it left as it was: %v", got, want)
	}
	r.ctrl.ReconcileOnce()
	r.ctrl.sessMgr.ReapDead()
	if got := r.withheld(t); !slices.Equal(got, want) {
		t.Errorf("BootWithheld = %v after a reap, want it left as it was: %v", got, want)
	}
}

// TestBootWithheldFiringIsSkippedByTheScheduleClock: the schedule clock reads the
// boot-withheld list itself, through roleWithheld, and records the withheld
// firing as skipped. The spawn gate would also keep the role out, and the
// posture alone would not (the team is converged), so a clock that reads only
// the posture records no skip and fails here.
func TestBootWithheldFiringIsSkippedByTheScheduleClock(t *testing.T) {
	r := newBootWithheldRig(t)
	if err := r.ctrl.StartCold(bootResumeConfig); err != nil {
		t.Fatalf("StartCold: %v", err)
	}
	if got := r.withheld(t); !slices.Contains(got, "nightly") {
		t.Fatalf("BootWithheld = %v, want it to hold nightly", got)
	}
	r.fireTime()
	skipped := 0
	for _, ev := range r.ring.Snapshot(events.Filter{}, 400) {
		if ev.Kind == events.KindScheduleSkipped {
			skipped++
		}
	}
	if skipped < 1 {
		t.Errorf("schedule.skipped events = %d, want at least 1 for the withheld nightly firing", skipped)
	}
}
