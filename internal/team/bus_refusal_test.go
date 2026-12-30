package team

// Marvel#1730: a seat's director shim leaves on a refused credential and sends
// one final bus.beat marked refused with a fixed cause (director#837). marvel
// reads that record together with a stale bus beat and, for the cause
// credential-repaired, restarts the seat through the normal handoff request,
// once per role per episode (one hour). The cause credential-refused is only
// reported. A stale beat alone never shifts a seat. Every wait runs on the
// fixed clock.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// seedSuccessor adds the role's next-generation session, the seat that follows
// the first one through a shift.
func (f *listFixture) seedSuccessor() api.Session {
	f.t.Helper()
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	s := api.Session{
		Name: "squad-" + testShiftRole + "-g2-0", Workspace: ws, Team: "squad",
		Role: testShiftRole, Generation: 2, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour),
	}
	seedSession(f.t, f.store, s)
	return s
}

// goStale gives the seat a last bus beat ten minutes ago, well past any bound.
func (f *listFixture) goStale(s api.Session) {
	f.t.Helper()
	at := f.clock.Now().Add(-10 * time.Minute)
	if err := f.store.UpdateSession(s.Key(), func(live *api.Session) error { live.LastBusBeat = at; return nil }); err != nil {
		f.t.Fatal(err)
	}
}

// finalBeat is the shim's last beat, as the store receives it.
func (f *listFixture) finalBeat(s api.Session, cause string) error {
	_, err := f.store.UpdateSessionBusBeat(api.BusBeatRequest{SessionKey: s.Key(), Source: api.BusBeatSourceDirectorShim, Refused: true, Cause: cause})
	return err
}

// roleRequest is the pending request of role. Requests are keyed by session.
func roleRequest(t api.Team, role string) (api.ShiftRequest, bool) {
	for _, req := range t.ShiftRequests {
		if req.Role == role {
			return req, true
		}
	}
	return api.ShiftRequest{}, false
}

func roleReq(t api.Team, role string) api.ShiftRequest {
	req, _ := roleRequest(t, role)
	return req
}

func dropRoleRequests(t *api.Team, role string) {
	for key, req := range t.ShiftRequests {
		if req.Role == role {
			delete(t.ShiftRequests, key)
		}
	}
}

// evalBus runs the refused-credential reader once and returns the team.
func (f *listFixture) evalBus() api.Team {
	f.t.Helper()
	team, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ctrl.evaluateBusRefusals(&team)
	got, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

// dropRequest stands for the shift finishing: the pending request is gone.
func (f *listFixture) dropRequest() {
	f.t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(t *api.Team) error { dropRoleRequests(t, testShiftRole); return nil }); err != nil {
		f.t.Fatal(err)
	}
}

func TestAStaleBeatAloneNeverShiftsButARepairedRecordWithOneShiftsOnce(t *testing.T) {
	dir := t.TempDir()
	f := newListFixture(t, "test-busref-once", manualHandoffRole(dir))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)

	if got := f.evalBus(); len(got.ShiftRequests) != 0 || len(f.notices) != 0 {
		t.Fatalf("a stale beat alone opened %+v with notices %q", got.ShiftRequests, f.notices)
	}
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatalf("final beat: %v", err)
	}
	got := f.evalBus()
	req, ok := roleRequest(got, testShiftRole)
	if !ok || req.Session != s.Key() || req.Cause != api.HandoffCauseBusRepaired {
		t.Fatalf("ShiftRequests = %+v, want a %q request for %s", got.ShiftRequests, api.HandoffCauseBusRepaired, s.Key())
	}
	if len(f.notices) != 1 || !strings.Contains(f.notices[0], "write your handoff now") {
		t.Fatalf("notices = %q, want one ordinary handoff request", f.notices)
	}
	f.clock.Advance(time.Minute)
	f.evalBus()
	if len(f.notices) != 1 || f.count(events.KindShiftHandoffRequested) != 1 {
		t.Fatalf("a second pass asked again: %d notices, %d requested events", len(f.notices), f.count(events.KindShiftHandoffRequested))
	}
}

func TestARepairedRecordOnTheSuccessorInsideTheHourRaisesAnEventAndDoesNotShift(t *testing.T) {
	dir := t.TempDir()
	f := newListFixture(t, "test-busref-ttl", manualHandoffRole(dir))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	f.dropRequest() // the shift completed

	f.clock.Advance(30 * time.Minute)
	succ := f.seedSuccessor()
	f.goStale(succ)
	if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if len(got.ShiftRequests) != 0 || len(f.notices) != 1 {
		t.Fatalf("a second repair inside the hour shifted again: %+v, notices %q", got.ShiftRequests, f.notices)
	}
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, api.BusBeatCauseRepaired) || evs[0].Role != testShiftRole {
		t.Fatalf("events = %+v, want one report naming the cause and the role", evs)
	}
	f.evalBus()
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("the report repeated: %d events", n)
	}
}

func TestARepairedRecordAfterTheHourStartsANewEpisode(t *testing.T) {
	dir := t.TempDir()
	f := newListFixture(t, "test-busref-new", manualHandoffRole(dir))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	f.dropRequest()

	f.clock.Advance(61 * time.Minute)
	succ := f.seedSuccessor()
	f.goStale(succ)
	if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if req, ok := roleRequest(got, testShiftRole); !ok || req.Session != succ.Key() {
		t.Fatalf("ShiftRequests = %+v, want a new request for %s after the hour", got.ShiftRequests, succ.Key())
	}
	if len(f.notices) != 2 {
		t.Fatalf("notices = %q, want two requests in all", f.notices)
	}
}

// A refusal that outlasted the shim's bound is only reported, and at once: no
// wait for a stale beat, and no shift.
func TestARefusedRecordIsReportedAtOnceAndNeverShifts(t *testing.T) {
	dir := t.TempDir()
	f := newListFixture(t, "test-busref-refused", manualHandoffRole(dir))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if len(got.ShiftRequests) != 0 || len(f.notices) != 0 {
		t.Fatalf("a refused cause shifted: %+v, notices %q", got.ShiftRequests, f.notices)
	}
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, api.BusBeatCauseRefused) {
		t.Fatalf("events = %+v, want one report naming %s", evs, api.BusBeatCauseRefused)
	}
	f.clock.Advance(time.Hour)
	f.evalBus()
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("the report repeated: %d events", n)
	}
}

// Anything but the two codes is refused and stored nowhere, so server text or a
// credential cannot ride on the field.
func TestACauseOutsideTheTwoCodesIsRefusedAndNeverStored(t *testing.T) {
	f := newListFixture(t, "test-busref-enum", manualHandoffRole(t.TempDir()))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	err := f.finalBeat(s, "nats: Authorization Violation hunter2")
	if !errors.Is(err, api.ErrBusBeatCause) {
		t.Fatalf("error = %v, want ErrBusBeatCause", err)
	}
	live, gerr := f.store.GetSession(s.Key())
	if gerr != nil {
		t.Fatal(gerr)
	}
	if !live.BusRefusedAt.IsZero() || live.BusRefusedCause != "" || !live.LastBusBeat.IsZero() {
		t.Fatalf("a refused cause left a mark: at %v, cause %q, last beat %v", live.BusRefusedAt, live.BusRefusedCause, live.LastBusBeat)
	}
}
