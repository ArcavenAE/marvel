package team

import (
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A held role starts no shift (aae-orc-uw863), so a seat of one is not asked to
// write a handoff for a repaired bus credential. The record waits for the hold
// to end.
func TestABusRepairDoesNotAskAHeldRolesSeatForAHandoff(t *testing.T) {
	f, seats := heldFixture(t, "test-busref-held", manualHandoffRole(t.TempDir()), 1)
	s := seats[0]
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if len(got.ShiftRequests) != 0 || len(f.notices) != 0 {
		t.Errorf("held role: requests %+v and notices %q, want no handoff asked of its seat", got.ShiftRequests, f.notices)
	}
	live, err := f.store.GetSession(s.Key())
	if err != nil {
		t.Fatal(err)
	}
	if live.BusRefusedAt.IsZero() {
		t.Error("held role: the refusal record is gone, want it kept until the hold ends")
	}

	f.update(func(tm *api.Team) { tm.Roles[0].Held, tm.Roles[0].UnknownKeys = "", nil })
	got = f.evalBus()
	if req, ok := roleRequest(got, testShiftRole); !ok || req.Session != s.Key() || len(f.notices) != 1 {
		t.Errorf("after the hold ended: requests %+v and %d notices, want one handoff request for %s", got.ShiftRequests, len(f.notices), s.Key())
	}
}

// The same holds for a role that declares no handoff, whose shift would start at
// once.
func TestABusRepairWaitsOnAHeldRoleWithNoHandoff(t *testing.T) {
	role := manualHandoffRole(t.TempDir())
	role.Shift = nil
	f, seats := heldFixture(t, "test-busref-held-now", role, 1)
	s := seats[0]
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	live, err := f.store.GetSession(s.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.Shift.Phase != api.ShiftNone || live.BusRefusedAt.IsZero() {
		t.Errorf("held role: shift phase %q, record at %v, want no shift and the record kept", got.Shift.Phase, live.BusRefusedAt)
	}
}

// A seat that dies while its record waits takes the record with it: nothing is
// asked and no episode is opened.
func TestABusRecordOfAHeldSeatThatDiedIsDropped(t *testing.T) {
	f, seats := heldFixture(t, "test-busref-held-dead", manualHandoffRole(t.TempDir()), 1)
	s := seats[0]
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	if err := f.store.UpdateSession(s.Key(), func(live *api.Session) error { live.State = api.SessionFailed; return nil }); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	live, err := f.store.GetSession(s.Key())
	if err != nil {
		t.Fatal(err)
	}
	if !live.BusRefusedAt.IsZero() || len(got.BusRefusals) != 0 || len(f.notices) != 0 {
		t.Errorf("dead held seat: record at %v, episodes %+v, notices %q, want all empty", live.BusRefusedAt, got.BusRefusals, f.notices)
	}
}
