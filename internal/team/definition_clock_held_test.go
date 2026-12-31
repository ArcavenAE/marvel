package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// A stored scheduled role that apply would refuse now is loaded held. Nothing
// is started for it, so its clock ends no run either.
func TestADueFiringOfAHeldRoleLeavesItsRunAlone(t *testing.T) {
	r := newClockRig(t, "test-clock-held", time.Date(2026, 10, 1, 6, 0, 0, 0, time.UTC),
		clockRole("Etc/UTC", shRuntime("sleep 60"), func(p *api.SchedulePolicy) {
			p.Concurrency = api.ScheduleConcurrencyReplace
			p.ActiveDeadline = 48 * time.Hour
		}))
	r.ctrl.ReconcileOnce()
	r.clock.Advance(17*time.Minute + 30*time.Second)
	r.ctrl.ReconcileOnce()
	first := r.sessions()
	if len(first) != 1 || !first[0].State.CountsAsAlive() {
		t.Fatalf("control: first firing: %v, want one live run", summarize(first))
	}
	if err := r.store.UpdateTeam(r.ws+"/timers", func(tm *api.Team) error {
		tm.Roles[0].Definition = "role/builder"
		tm.Roles[0].Held = "a definition role may not replace a run"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	r.clock.Advance(24 * time.Hour)
	r.ctrl.ReconcileOnce()
	ss := r.sessions()
	if len(ss) != 1 || ss[0].Key() != first[0].Key() || !ss[0].State.CountsAsAlive() {
		t.Fatalf("sessions = %v, want the live run %s alone", summarize(ss), first[0].Key())
	}
}

func TestAScheduledDefinitionRoleIsNotReportedHeld(t *testing.T) {
	role := clockRole("Etc/UTC", shRuntime("exit 0"), nil)
	role.Definition = "role/builder"
	r := newClockRig(t, "test-clock-definition", time.Date(2026, 10, 1, 6, 0, 0, 0, time.UTC), role)
	for i := 0; i < 3; i++ {
		r.ctrl.ReconcileOnce()
	}
	if evs := r.kind(events.KindRoleHeld); len(evs) != 0 {
		t.Errorf("role.held events = %d, want none: %q", len(evs), evs[0].Message)
	}
}
