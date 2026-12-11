package team

// Marvel#1730, director ruling 01M9HTRZBA: a credential-refused record, and a
// repaired-exit that the one-hour episode blocks from shifting, are published
// to role://<team>/supervisor through the handoff-missing PublishRoleInbox
// path, each with its own envelope. The envelope carries the seat key, the
// cause code and the episode time, and never credential or server text. A
// repaired exit that does shift publishes nothing: the shift is the report.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// busDeliverFixture is a list fixture whose team also has a supervisor role and
// a recording publisher.
type busDeliverFixture struct {
	*listFixture
	pub *fakePublisher
}

func newBusDeliverFixture(t *testing.T, ws string) *busDeliverFixture {
	t.Helper()
	f := &busDeliverFixture{listFixture: newListFixture(t, ws, manualHandoffRole(t.TempDir())), pub: &fakePublisher{}}
	f.ctrl.Publisher = f.pub
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, supervisorRole())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

// episodeAt reads the episode start the controller recorded for the role.
func (f *busDeliverFixture) episodeAt(got api.Team) time.Time {
	f.t.Helper()
	rec, ok := got.BusRefusals[testShiftRole]
	if !ok || rec.At.IsZero() {
		f.t.Fatalf("BusRefusals = %+v, want an episode record for role %s", got.BusRefusals, testShiftRole)
	}
	return rec.At
}

func (f *busDeliverFixture) onlySend(n int) sentEnvelope {
	f.t.Helper()
	f.pub.mu.Lock()
	defer f.pub.mu.Unlock()
	if len(f.pub.sent) != n {
		f.t.Fatalf("published %d envelopes to a role inbox, want %d: %+v", len(f.pub.sent), n, f.pub.sent)
	}
	if n == 0 {
		return sentEnvelope{}
	}
	return f.pub.sent[n-1]
}

// (a) credential-refused publishes once to the supervisor role, and not again.
func TestACredentialRefusedRecordPublishesOnceToTheSupervisorRole(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busdel-refused")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	m := f.onlySend(1)
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	if m.ws != ws || m.team != "squad" || m.role != testSupervisorRole {
		t.Fatalf("published to %s/%s role %s, want %s/squad role %s", m.ws, m.team, m.role, ws, testSupervisorRole)
	}
	if m.env.Recipient.Address != "role://squad/"+testSupervisorRole {
		t.Fatalf("recipient = %q, want role://squad/%s", m.env.Recipient.Address, testSupervisorRole)
	}
	f.clock.Advance(time.Hour)
	f.evalBus()
	f.onlySend(1)
}

// (b) a repaired exit blocked inside the episode publishes once and does not shift.
func TestARepairedExitBlockedInsideTheHourPublishesOnceAndDoesNotShift(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busdel-blocked")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	f.dropRequest()
	f.onlySend(0)

	f.clock.Advance(30 * time.Minute)
	succ := f.seedSuccessor(2)
	f.goStale(succ)
	if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if len(got.ShiftRequests) != 0 {
		t.Fatalf("a blocked repair shifted: %+v", got.ShiftRequests)
	}
	f.onlySend(1)
	f.evalBus()
	f.onlySend(1)
}

// (c) the envelope holds the seat key, the cause code and the episode time.
func TestTheEnvelopeHoldsTheSeatKeyTheCauseCodeAndTheEpisodeTime(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busdel-fields")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	text, _ := f.onlySend(1).env.Content.Data.(string)
	for _, want := range []string{s.Key(), api.BusBeatCauseRefused, f.episodeAt(got).UTC().Format(time.RFC3339)} {
		if !strings.Contains(text, want) {
			t.Fatalf("envelope text %q lacks %q", text, want)
		}
	}
}

// (d) the envelope holds no credential or server text.
func TestTheEnvelopeHoldsNoCredentialOrServerText(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busdel-clean")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	const secret = "tok-hunter2-secret"
	if err := f.store.UpdateSession(s.Key(), func(live *api.Session) error { live.HeartbeatToken = secret; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	raw, err := json.Marshal(f.onlySend(1).env)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{secret, "Authorization", "Violation", "nats:"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("envelope %s holds %q", raw, bad)
		}
	}
}

// (e) a repaired exit that does shift publishes nothing.
func TestARepairedExitThatShiftsPublishesNothing(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busdel-shifts")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if req, ok := got.ShiftRequests[testShiftRole]; !ok || req.Cause != api.HandoffCauseBusRepaired {
		t.Fatalf("ShiftRequests = %+v, want a %q request so the case under test is a shift", got.ShiftRequests, api.HandoffCauseBusRepaired)
	}
	f.onlySend(0)
}
