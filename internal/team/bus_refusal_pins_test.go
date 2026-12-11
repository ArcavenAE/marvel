package team

// Marvel#1730, red 3: pins that a wrong green could otherwise pass. They fix the
// stale bound (api.BusHealthTimeout, stale when strictly older, as the health check reads
// its own timeout), the episode TTL (1 hour), the closed set of cause codes,
// the report severities, a pending request, two replicas of one role, and a
// role with no shift policy, which does what a manual shift does today.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// beatAgo gives the seat a last bus beat d before the fixture's clock.
func (f *listFixture) beatAgo(s api.Session, d time.Duration) {
	f.t.Helper()
	at := f.clock.Now().Add(-d)
	if err := f.store.UpdateSession(s.Key(), func(live *api.Session) error { live.LastBusBeat = at; return nil }); err != nil {
		f.t.Fatal(err)
	}
}

// A repaired record shifts only once the bus beat is stale; a fresh beat holds it.
func TestARepairedRecordWithAFreshBeatDoesNotShiftUntilTheBeatGoesStale(t *testing.T) {
	f := newListFixture(t, "test-busref-fresh", manualHandoffRole(t.TempDir()))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.beatAgo(s, 30*time.Second)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	if got := f.evalBus(); len(got.ShiftRequests) != 0 || len(f.notices) != 0 {
		t.Fatalf("a fresh beat was shifted: %+v, notices %q", got.ShiftRequests, f.notices)
	}
	f.clock.Advance(api.BusHealthTimeout) // the beat is now past the bound
	if got := f.evalBus(); len(got.ShiftRequests) != 1 || len(f.notices) != 1 {
		t.Fatalf("a stale beat was not shifted: %+v, notices %q", got.ShiftRequests, f.notices)
	}
}

// The stale bound is api.BusHealthTimeout and a beat is stale when strictly older.
func TestTheStaleBoundIsTheBusHealthTimeoutAndAnExactBoundIsNotStale(t *testing.T) {
	for _, tc := range []struct {
		name  string
		age   time.Duration
		shift bool
	}{
		{"one second inside", api.BusHealthTimeout - time.Second, false},
		{"exactly at the bound", api.BusHealthTimeout, false},
		{"one second past", api.BusHealthTimeout + time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newListFixture(t, "test-busref-bound-"+strings.ReplaceAll(tc.name, " ", "-"), manualHandoffRole(t.TempDir()))
			s := f.seed(time.Hour, 10*time.Minute, 0, 0)
			f.beatAgo(s, tc.age)
			if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
				t.Fatal(err)
			}
			got := f.evalBus()
			if shifted := len(got.ShiftRequests) == 1; shifted != tc.shift {
				t.Fatalf("beat %v old: shifted = %v, want %v (%+v)", tc.age, shifted, tc.shift, got.ShiftRequests)
			}
		})
	}
}

// The episode lasts one hour from its first repaired record: a second repair one
// second inside is blocked, and one second past starts a new episode.
func TestTheEpisodeTTLIsOneHourWithOneSecondEachSide(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
		shift bool
	}{
		{"one second inside", time.Hour - time.Second, false},
		{"exactly at the hour", time.Hour, false}, // strictly older, as the stale bound reads
		{"one second past", time.Hour + time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newListFixture(t, "test-busref-ttl-"+strings.ReplaceAll(tc.name, " ", "-"), manualHandoffRole(t.TempDir()))
			s := f.seed(time.Hour, 10*time.Minute, 0, 0)
			f.goStale(s)
			if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
				t.Fatal(err)
			}
			f.evalBus()
			f.dropRequest()
			f.clock.Advance(tc.after)
			succ := f.seedSuccessor()
			f.goStale(succ)
			if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
				t.Fatal(err)
			}
			got := f.evalBus()
			if shifted := len(got.ShiftRequests) == 1; shifted != tc.shift {
				t.Fatalf("repair %v into the episode: shifted = %v, want %v (%+v)", tc.after, shifted, tc.shift, got.ShiftRequests)
			}
		})
	}
}

// The cause is a closed set: an empty cause, a near miss and a cause on a plain
// beat are refused with ErrBusBeatCause and leave no mark.
func TestOnlyTheTwoCodesOnARefusedBeatAreAccepted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused bool
		cause   string
	}{
		{"empty cause on a refused beat", true, ""},
		{"credential- prefix that is neither code", true, "credential-expired"},
		{"valid code on a plain beat", false, api.BusBeatCauseRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newListFixture(t, "test-busref-set-"+strings.ReplaceAll(tc.name, " ", "-"), manualHandoffRole(t.TempDir()))
			s := f.seed(time.Hour, 10*time.Minute, 0, 0)
			_, err := f.store.UpdateSessionBusBeat(api.BusBeatRequest{SessionKey: s.Key(), Source: api.BusBeatSourceDirectorShim, Refused: tc.refused, Cause: tc.cause})
			if !errors.Is(err, api.ErrBusBeatCause) {
				t.Fatalf("error = %v, want ErrBusBeatCause", err)
			}
			live, gerr := f.store.GetSession(s.Key())
			if gerr != nil {
				t.Fatal(gerr)
			}
			if !live.BusRefusedAt.IsZero() || live.BusRefusedCause != "" || !live.LastBusBeat.IsZero() {
				t.Fatalf("a refused beat left a mark: at %v, cause %q, last beat %v", live.BusRefusedAt, live.BusRefusedCause, live.LastBusBeat)
			}
		})
	}
}

// credential-refused is an error report, a blocked repair a warning.
func TestTheReportSeverities(t *testing.T) {
	f := newListFixture(t, "test-busref-sev", manualHandoffRole(t.TempDir()))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
	if len(evs) != 1 || evs[0].Severity != events.SeverityError {
		t.Fatalf("credential-refused events = %+v, want one at severity %q", evs, events.SeverityError)
	}

	g := newListFixture(t, "test-busref-sev2", manualHandoffRole(t.TempDir()))
	a := g.seed(time.Hour, 10*time.Minute, 0, 0)
	g.goStale(a)
	if err := g.finalBeat(a, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	g.evalBus()
	g.dropRequest()
	g.clock.Advance(time.Minute)
	b := g.seedSuccessor()
	g.goStale(b)
	if err := g.finalBeat(b, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	g.evalBus()
	evs = g.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
	if len(evs) != 1 || evs[0].Severity != events.SeverityWarning {
		t.Fatalf("blocked-repair events = %+v, want one at severity %q", evs, events.SeverityWarning)
	}
}

// A request already pending holds the role's one slot: a repaired record neither
// replaces it nor asks again.
func TestARepairedRecordWhileARequestIsPendingLeavesTheRequestAlone(t *testing.T) {
	f := newListFixture(t, "test-busref-pending", manualHandoffRole(t.TempDir()))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	before, err := f.manualShift(ShiftOpts{})
	if err != nil {
		t.Fatal(err)
	}
	was, ok := before.ShiftRequests[testShiftRole]
	if !ok || len(f.notices) != 1 {
		t.Fatalf("setup: ShiftRequests = %+v, notices %q, want one pending manual request", before.ShiftRequests, f.notices)
	}
	f.clock.Advance(time.Minute)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	now, ok := got.ShiftRequests[testShiftRole]
	if !ok || now.Cause != api.HandoffCauseManual || !now.RequestedAt.Equal(was.RequestedAt) || len(f.notices) != 1 {
		t.Fatalf("the pending request changed: %+v (was %+v), notices %q", got.ShiftRequests, was, f.notices)
	}
}

// Two replicas of one role in one episode: one shift in all, and the other
// replica's repair is reported, not shifted.
func TestTwoReplicasOfOneRoleInOneEpisodeShiftOnce(t *testing.T) {
	role := manualHandoffRole(t.TempDir())
	role.Replicas = 2
	f := newListFixture(t, "test-busref-replicas", role)
	a := f.seed(time.Hour, 10*time.Minute, 0, 0)
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	b := api.Session{
		Name: "squad-" + testShiftRole + "-g1-1", Workspace: ws, Team: "squad", Role: testShiftRole,
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour),
	}
	seedSession(t, f.store, b)
	for _, s := range []api.Session{a, b} {
		f.goStale(s)
		if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
			t.Fatal(err)
		}
	}
	got := f.evalBus()
	if len(got.ShiftRequests) != 1 || len(f.notices) != 1 {
		t.Fatalf("ShiftRequests = %+v, notices %q, want one request and one notice for the role", got.ShiftRequests, f.notices)
	}
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("%d reports, want one for the replica that did not shift", n)
	}
}

// A role with no shift policy gets the same outcome a manual shift gives it
// today (TestManualShiftOfARoleWithoutHandoffKeysIsUnchanged): the shift starts
// at once, with no request and no notice.
func TestARepairedRecordOnARoleWithNoShiftPolicyShiftsAtOnceLikeAManualShift(t *testing.T) {
	role := manualHandoffRole(t.TempDir())
	role.Shift = nil
	f := newListFixture(t, "test-busref-nopolicy", role)
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if got.Shift.Phase != api.ShiftLaunching || len(got.ShiftRequests) != 0 || len(f.notices) != 0 {
		t.Fatalf("phase = %q, requests %+v, notices %q, want launching, no request and no notice", got.Shift.Phase, got.ShiftRequests, f.notices)
	}
}
