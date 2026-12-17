package team

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A repaired-credential request has to live through the trigger pass, which
// runs on the same tick as the reader that opens it (marvel#1732). These run
// both passes, from the record to the started shift.
func TestARepairedRequestLivesThroughTheTriggerPass(t *testing.T) {
	for _, tc := range []struct {
		name, ws string
		role     func(dir string) api.Role
	}{
		{"with triggers", "test-busreq-triggers", func(dir string) api.Role { return maxAgeRole(dir) }},
		{"without triggers", "test-busreq-notriggers", manualHandoffRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f := newListFixture(t, tc.ws, tc.role(dir))
			s := f.seed(time.Hour, 10*time.Minute, 0, 0)
			f.goStale(s)
			if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
				t.Fatalf("final beat: %v", err)
			}
			tick := func() api.Team {
				f.evalBus()
				f.clock.Advance(time.Second)
				return f.evaluate()
			}

			var got api.Team
			for range 3 {
				got = tick()
			}
			req, ok := got.ShiftRequests[testShiftRole]
			if !ok || req.Session != s.Key() || req.Cause != api.HandoffCauseBusRepaired {
				t.Fatalf("ShiftRequests = %+v after three ticks, want the %q request for %s still pending", got.ShiftRequests, api.HandoffCauseBusRepaired, s.Key())
			}
			if got.Shift.Phase != api.ShiftNone {
				t.Fatalf("phase = %q before the marker, want none", got.Shift.Phase)
			}

			f.ctrl.handoffProbes.wait() // no read from before the write is left
			writeHandoff(t, dir, s.Name, "notes\nEND HANDOFF\n")
			tick() // starts the read of the handoff
			f.ctrl.handoffProbes.wait()
			got = tick()
			if got.Shift.Phase == api.ShiftNone {
				t.Fatalf("no shift started after the marker; ShiftRequests = %+v", got.ShiftRequests)
			}
			if carried := got.Shift.HandoffRequests[testShiftRole]; carried.Session != s.Key() {
				t.Errorf("Shift.HandoffRequests = %+v, want the request for %s moved into the shift", got.Shift.HandoffRequests, s.Key())
			}
		})
	}
}
