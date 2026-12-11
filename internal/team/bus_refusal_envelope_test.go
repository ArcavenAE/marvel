package team

// Marvel#1730, red 4: the supervisor envelope pinned in full, and the contract
// rulings of director 01M9HV11BT: a credential-refused record opens no episode,
// and a failed supervisor publish takes the handoff-missing path (record it,
// emit KindShiftHandoffUndelivered, retry at the next window, one message id
// keyed by seat and episode).

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/contracts/go/envelope"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// busText is the one text a bus-credential envelope carries: the seat key, the
// team, the role, the cause code and the episode start, and nothing else.
func busText(f *busDeliverFixture, s api.Session, cause string, episode time.Time) string {
	return fmt.Sprintf("bus-credential: seat %s in %s role %s reported %s, episode started %s.",
		s.Key(), f.teamKey, testShiftRole, cause, episode.UTC().Format(time.RFC3339))
}

// The text of a credential-refused report, exactly.
func TestTheRefusedEnvelopeTextIsExactlyTheFiveFields(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-text")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	if got, want := envText(t, f.onlySend(1).env), busText(f, s, api.BusBeatCauseRefused, listEpoch); got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
}

// A blocked repair names the original episode's start, not the time it is
// reported at.
func TestABlockedRepairNamesTheOriginalEpisodeStart(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-blocked")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	f.dropRequest()
	f.clock.Advance(30 * time.Minute)
	succ := f.seedSuccessor()
	f.goStale(succ)
	if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	text := envText(t, f.onlySend(1).env)
	if want := busText(f, succ, api.BusBeatCauseRepaired, listEpoch); text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if now := f.clock.Now().UTC().Format(time.RFC3339); strings.Contains(text, now) {
		t.Fatalf("text %q names the report time %s", text, now)
	}
}

// Credentials and server text never reach an envelope. A refused beat that
// carries server text is refused, and nothing of it, nor of the seat's token or
// its hash, appears in what is published, in any letter case.
func TestNoCredentialOrServerTextReachesAnyEnvelope(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-clean")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	const token, hash = "tok-hunter2-secret", "c0ffee00deadbeef"
	// A sibling seat holds a token and its hash; neither may travel in a report
	// about this seat.
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	sib := api.Session{Name: "squad-" + testShiftRole + "-g1-1", Workspace: ws, Team: "squad", Role: testShiftRole, Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour)}
	seedSession(t, f.store, sib)
	if err := f.store.UpdateSession(sib.Key(), func(live *api.Session) error {
		live.HeartbeatToken, live.HeartbeatTokenHash = token, hash
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	server := "NATS: Authorization Violation for user director " + token
	if err := f.finalBeat(s, server); !errors.Is(err, api.ErrBusBeatCause) {
		t.Fatalf("a server-text cause: error = %v, want ErrBusBeatCause", err)
	}
	f.evalBus()
	f.onlySend(0)
	if n := f.count(events.KindBusRefusalReported); n != 0 {
		t.Fatalf("a refused beat raised %d reports", n)
	}
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	raw, err := json.Marshal(f.onlySend(1).env)
	if err != nil {
		t.Fatal(err)
	}
	low := strings.ToLower(string(raw))
	for _, bad := range []string{token, hash, "authorization", "violation", "nats:", "hunter2", "director "} {
		if strings.Contains(low, strings.ToLower(bad)) {
			t.Fatalf("envelope %s holds %q", raw, bad)
		}
	}
}

// The envelope's shape is what handoff-missing sets: a REQUEST signal from
// marvel with authority none, reply_by one window out and expiry one window
// after that, and it validates against the canonical schema.
func TestTheEnvelopeShapeMatchesHandoffMissing(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-shape")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	e := f.onlySend(1).env
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if err := envelope.Validate(raw); err != nil {
		t.Fatalf("envelope does not validate: %v\n%s", err, raw)
	}
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	if e.Performative != envelope.PerformativeREQUEST || e.Content.Type != envelope.TypeSignal {
		t.Fatalf("performative %q content.type %q, want REQUEST and signal", e.Performative, e.Content.Type)
	}
	if e.Sender.AgentID != "marvel" || e.Sender.Workspace != ws {
		t.Fatalf("sender = %+v, want agent marvel in workspace %s", e.Sender, ws)
	}
	if e.Authority == nil || e.Authority.Strength != envelope.StrengthNone {
		t.Fatalf("authority = %+v, want strength none", e.Authority)
	}
	window := api.DefaultShiftHandoffWindow
	wantReply := listEpoch.Add(window)
	if e.ReplyBy == nil || !e.ReplyBy.Equal(wantReply) || e.ExpiresAt == nil || !e.ExpiresAt.Equal(wantReply.Add(window)) {
		t.Fatalf("reply_by %v expires_at %v, want %v and %v", e.ReplyBy, e.ExpiresAt, wantReply, wantReply.Add(window))
	}
}

// The dedupe id is keyed by seat and episode, so two seats in one pass get two
// ids, each naming its seat and its episode time.
func TestTheDedupeIdIsKeyedBySeatAndEpisode(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-id")
	other := manualHandoffRole(t.TempDir())
	other.Name = "other"
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { live.Roles = append(live.Roles, other); return nil }); err != nil {
		t.Fatal(err)
	}
	a := f.seed(time.Hour, 10*time.Minute, 0, 0)
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	b := api.Session{Name: "squad-other-g1-0", Workspace: ws, Team: "squad", Role: "other", Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour)}
	seedSession(t, f.store, b)
	for _, s := range []api.Session{a, b} {
		if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
			t.Fatal(err)
		}
	}
	f.evalBus()
	f.pub.mu.Lock()
	sent := append([]sentEnvelope(nil), f.pub.sent...)
	f.pub.mu.Unlock()
	if len(sent) != 2 || sent[0].msgID == sent[1].msgID {
		t.Fatalf("sent %+v, want two envelopes with two dedupe ids", sent)
	}
	unix := fmt.Sprint(listEpoch.Unix())
	for _, s := range []api.Session{a, b} {
		found := 0
		for _, m := range sent {
			if strings.Contains(m.msgID, s.Name) && strings.Contains(m.msgID, unix) {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("dedupe ids %q, %q: want exactly one naming %s and %s", sent[0].msgID, sent[1].msgID, s.Name, unix)
		}
	}
}

// A team with no supervisor role publishes nothing, as handoff-missing does,
// and the ring event is still raised.
func TestNoSupervisorRolePublishesNothingForABusRefusal(t *testing.T) {
	f := &busDeliverFixture{listFixture: newListFixture(t, "test-busenv-nosup", manualHandoffRole(t.TempDir())), pub: &fakePublisher{}}
	f.ctrl.Publisher = f.pub
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	if n := f.pub.attempts(); n != 0 {
		t.Fatalf("publisher called %d times, want 0", n)
	}
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("%d reports, want the ring event raised", n)
	}
	if len(f.notices) != 0 {
		t.Fatalf("notices = %q, want none", f.notices)
	}
}

// A credential-refused record opens no episode: a seat that was refused, then a
// seat whose repaired exit comes inside the hour, shifts.
func TestARefusedRecordDoesNotOpenTheEpisodeSoARepairInsideTheHourShifts(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-noepisode")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if rec, ok := got.BusRefusals[testShiftRole]; ok {
		t.Fatalf("a refused record opened an episode: %+v", rec)
	}
	f.clock.Advance(10 * time.Minute)
	succ := f.seedSuccessor()
	f.goStale(succ)
	if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got = f.evalBus()
	if req, ok := got.ShiftRequests[testShiftRole]; !ok || req.Session != succ.Key() || req.Cause != api.HandoffCauseBusRepaired {
		t.Fatalf("ShiftRequests = %+v, want a repaired request for %s", got.ShiftRequests, succ.Key())
	}
}

// A failed supervisor publish takes the handoff-missing path: the failure is
// recorded and warned once, nothing is tried again inside the window, the next
// window retries, and after a success the same id is sent once and no more.
func TestAFailedPublishIsRetriedAtTheNextWindowAndSentOnce(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-retry")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.pub.set(errors.New("bus down"), false)
	f.evalBus()
	if n := f.pub.attempts(); n != 1 {
		t.Fatalf("attempts = %d, want 1", n)
	}
	if n := f.count(events.KindShiftHandoffUndelivered); n != 1 {
		t.Fatalf("undelivered events = %d, want 1", n)
	}
	window := api.DefaultShiftHandoffWindow
	f.clock.Advance(window - time.Second)
	f.evalBus()
	if n := f.pub.attempts(); n != 1 {
		t.Fatalf("attempts = %d inside the window, want still 1", n)
	}
	f.clock.Advance(time.Second)
	f.evalBus()
	if n := f.pub.attempts(); n != 2 {
		t.Fatalf("attempts = %d at the next window, want 2", n)
	}
	if n := f.count(events.KindShiftHandoffUndelivered); n != 1 {
		t.Fatalf("undelivered events = %d after a second failure, want still 1", n)
	}
	f.pub.set(nil, false)
	f.clock.Advance(window)
	f.evalBus()
	m := f.onlySend(1)
	if !strings.Contains(m.msgID, s.Name) || !strings.Contains(m.msgID, fmt.Sprint(listEpoch.Unix())) {
		t.Fatalf("dedupe id %q does not name the seat and the episode", m.msgID)
	}
	f.clock.Advance(2 * window)
	f.evalBus()
	f.onlySend(1)
}

// A shift that starts at once (a role with no shift policy) opens the episode
// too: only a repaired shift opens it. Once that shift is over, a second repair
// inside the hour is reported and published, and does not shift.
func TestANoPolicyRolesAtOnceShiftOpensTheEpisode(t *testing.T) {
	role := manualHandoffRole(t.TempDir())
	role.Shift = nil
	f := &busDeliverFixture{listFixture: newListFixture(t, "test-busenv-nopolicy-ep", role), pub: &fakePublisher{}}
	f.ctrl.Publisher = f.pub
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, supervisorRole())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if got.Shift.Phase != api.ShiftLaunching {
		t.Fatalf("phase = %q, want the at-once shift launched", got.Shift.Phase)
	}
	if rec, ok := got.BusRefusals[testShiftRole]; !ok || !rec.At.Equal(listEpoch) {
		t.Fatalf("BusRefusals = %+v, want an episode opened at %v by the at-once shift", got.BusRefusals, listEpoch)
	}
	f.onlySend(0)

	// The shift completes; a successor's repaired exit comes ten minutes on.
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { live.Shift = api.ShiftState{}; return nil }); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(10 * time.Minute)
	succ := f.seedSuccessor()
	f.goStale(succ)
	if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got = f.evalBus()
	if got.Shift.Phase != api.ShiftNone || len(got.ShiftRequests) != 0 {
		t.Fatalf("a second repair inside the hour shifted: phase %q, requests %+v", got.Shift.Phase, got.ShiftRequests)
	}
	f.onlySend(1)
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("%d reports, want one for the blocked repair", n)
	}
}

// finishShift stands for a shift that has completed: the old seat has ended, and
// no request or shift is left.
func (f *busDeliverFixture) finishShift(old api.Session) {
	f.t.Helper()
	if err := f.store.UpdateSession(old.Key(), func(live *api.Session) error { live.State = api.SessionSucceeded; return nil }); err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Shift = api.ShiftState{}
		delete(live.ShiftRequests, testShiftRole)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// midShift checks what director ruled (01M9HV49PA) for a repaired record that
// arrives while a shift is pending or running: no second shift once it
// completes, one warning report, the completed shift opens the one-hour episode
// (a repair inside it is blocked and published), and nothing is held against the
// successor.
func (f *busDeliverFixture) midShift(old api.Session) {
	f.t.Helper()
	f.clock.Advance(10 * time.Minute)
	f.finishShift(old)
	succ := f.seedSuccessor()
	got := f.evalBus()
	if got.Shift.Phase != api.ShiftNone || len(got.ShiftRequests) != 0 {
		f.t.Fatalf("a second shift after the first completed: phase %q, requests %+v", got.Shift.Phase, got.ShiftRequests)
	}
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
	if len(evs) != 1 || evs[0].Severity != events.SeverityWarning {
		f.t.Fatalf("events = %+v, want one report at severity %q", evs, events.SeverityWarning)
	}
	if rec, ok := got.BusRefusals[testShiftRole]; !ok || !rec.At.Equal(f.clock.Now()) {
		f.t.Fatalf("BusRefusals = %+v, want an episode opened by the completed shift at %v", got.BusRefusals, f.clock.Now())
	}
	// Nothing is carried to the successor: with no record of its own and a stale
	// beat, it is not shifted.
	f.goStale(succ)
	f.clock.Advance(time.Minute)
	if got = f.evalBus(); got.Shift.Phase != api.ShiftNone || len(got.ShiftRequests) != 0 {
		f.t.Fatalf("the successor was shifted on the old seat's record: phase %q, requests %+v", got.Shift.Phase, got.ShiftRequests)
	}
	// Inside the hour of the completed shift, the successor's own repair is blocked.
	if err := f.finalBeat(succ, api.BusBeatCauseRepaired); err != nil {
		f.t.Fatal(err)
	}
	f.clock.Advance(20 * time.Minute)
	if got = f.evalBus(); got.Shift.Phase != api.ShiftNone || len(got.ShiftRequests) != 0 {
		f.t.Fatalf("a repair inside the hour of the completed shift shifted: phase %q, requests %+v", got.Shift.Phase, got.ShiftRequests)
	}
}

func TestARepairedRecordDuringAPendingRequestIsDroppedWhenItCompletesAndOpensTheEpisode(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-midreq")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if _, err := f.manualShift(ShiftOpts{}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	if got := f.evalBus(); len(got.ShiftRequests) != 1 || got.ShiftRequests[testShiftRole].Cause != api.HandoffCauseManual {
		t.Fatalf("ShiftRequests = %+v, want the pending manual request alone", got.ShiftRequests)
	}
	f.midShift(s)
}

func TestARepairedRecordDuringARunningShiftIsDroppedWhenItCompletesAndOpensTheEpisode(t *testing.T) {
	role := manualHandoffRole(t.TempDir())
	role.Shift = nil
	f := &busDeliverFixture{listFixture: newListFixture(t, "test-busenv-midrun", role), pub: &fakePublisher{}}
	f.ctrl.Publisher = f.pub
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, supervisorRole())
		live.Shift = api.ShiftState{Phase: api.ShiftLaunching, Roles: []string{testShiftRole}, OldGeneration: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	if got := f.evalBus(); got.Shift.Phase != api.ShiftLaunching || len(got.ShiftRequests) != 0 {
		t.Fatalf("phase %q, requests %+v, want the running shift left alone", got.Shift.Phase, got.ShiftRequests)
	}
	f.midShift(s)
}

// With no supervisor role a bus refusal follows handoff-missing's legs (director
// ruling 01M9HV514G): with the director leg on, one envelope goes to
// global://director in the shape handoff-missing uses there, and it is sent
// once; with the leg off, nothing is published.
func TestANoSupervisorTeamReportsABusRefusalOnTheDirectorLegWhenItIsOn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		leafUp bool
		want   int
	}{
		{"leg on", true, 1},
		{"leg off", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &busDeliverFixture{listFixture: newListFixture(t, "test-busenv-dir-"+strings.ReplaceAll(tc.name, " ", "-"), manualHandoffRole(t.TempDir())), pub: &fakePublisher{}}
			f.ctrl.Publisher = f.pub
			f.ctrl.LeafUp = func() bool { return tc.leafUp }
			s := f.seed(time.Hour, 10*time.Minute, 0, 0)
			if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
				t.Fatal(err)
			}
			f.evalBus()
			f.clock.Advance(time.Hour)
			f.evalBus()
			sent := f.pub.director()
			if len(sent) != tc.want || len(f.pub.delivered()) != 0 {
				t.Fatalf("director sends %d, role sends %d, want %d and 0", len(sent), len(f.pub.delivered()), tc.want)
			}
			if tc.want == 0 {
				return
			}
			e := sent[0].env
			if e.Recipient.Address != directorAddress || e.Performative != envelope.PerformativeREQUEST ||
				e.Authority == nil || e.Authority.Strength != envelope.StrengthNone || e.Sender.AgentID != "marvel" {
				t.Fatalf("director envelope = %+v, want a REQUEST from marvel to %s with authority none", e, directorAddress)
			}
			if got, want := envText(t, e), busText(f, s, api.BusBeatCauseRefused, listEpoch); got != want {
				t.Fatalf("text = %q, want %q", got, want)
			}
			if id := sent[0].msgID; !strings.Contains(id, "/director/") || !strings.Contains(id, s.Name) || !strings.Contains(id, fmt.Sprint(listEpoch.Unix())) {
				t.Fatalf("dedupe id %q, want it to name the director leg, the seat and the episode", id)
			}
		})
	}
}

// A retried publish is still one report: one ring event per record however many
// attempts it took; the failure warning has handoff-missing's severity; and
// reply_by and expiry are computed from the send that went through, not from the
// first attempt.
func TestARetriedPublishIsOneReportWithTheTimesOfTheSendThatWentThrough(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-retry2")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	window := api.DefaultShiftHandoffWindow
	f.pub.set(errors.New("bus down"), false)
	f.evalBus()
	f.clock.Advance(window)
	f.evalBus() // a second failed attempt
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("%d reports after two failed attempts, want one per record", n)
	}
	undelivered := f.ring.Snapshot(events.Filter{Kind: events.KindShiftHandoffUndelivered}, 0)
	if len(undelivered) != 1 || undelivered[0].Severity != events.SeverityWarning {
		t.Fatalf("undelivered events = %+v, want one at severity %q, as handoff-missing emits it", undelivered, events.SeverityWarning)
	}
	f.pub.set(nil, false)
	f.clock.Advance(window)
	f.evalBus()
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("%d reports after the retry went through, want one per record", n)
	}
	e := f.onlySend(1).env
	sentAt := listEpoch.Add(2 * window)
	if e.ReplyBy == nil || !e.ReplyBy.Equal(sentAt.Add(window)) || e.ExpiresAt == nil || !e.ExpiresAt.Equal(sentAt.Add(2*window)) {
		t.Fatalf("reply_by %v expires_at %v, want %v and %v from the send's own time", e.ReplyBy, e.ExpiresAt, sentAt.Add(window), sentAt.Add(2*window))
	}
}

// The reported seat's own token and its hash, and server text, appear nowhere in
// the envelope: not in its text, its message id, its correlation id or the
// publisher's dedupe id.
func TestTheReportedSeatsOwnTokenAndHashAppearNowhereInTheSend(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-ownsecret")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	const token = "tok-own-hunter2-secret"
	hash := api.HashHeartbeatToken(token)
	if err := f.store.UpdateSession(s.Key(), func(live *api.Session) error {
		live.HeartbeatToken, live.HeartbeatTokenHash = token, hash
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpdateSessionBusBeat(api.BusBeatRequest{SessionKey: s.Key(), SessionToken: token, Source: api.BusBeatSourceDirectorShim, Refused: true, Cause: api.BusBeatCauseRefused}); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	m := f.onlySend(1)
	if m.env.CorrelationID == nil {
		t.Fatal("the envelope has no correlation id to check")
	}
	raw, err := json.Marshal(m.env)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{
		"envelope": string(raw), "message id": m.env.MessageID, "correlation id": *m.env.CorrelationID, "dedupe id": m.msgID,
	} {
		low := strings.ToLower(got)
		for _, bad := range []string{token, hash, "hunter2", "authorization", "violation", "nats:"} {
			if strings.Contains(low, strings.ToLower(bad)) {
				t.Fatalf("%s %q holds %q", name, got, bad)
			}
		}
	}
}

// newBusDirectorFixture is a team with no supervisor role and the director leg on.
func newBusDirectorFixture(t *testing.T, ws string) *busDeliverFixture {
	t.Helper()
	f := &busDeliverFixture{listFixture: newListFixture(t, ws, manualHandoffRole(t.TempDir())), pub: &fakePublisher{}}
	f.ctrl.Publisher = f.pub
	f.ctrl.LeafUp = func() bool { return true }
	return f
}

// The director-leg envelope carries reply_by and expires_at, as the one
// handoff-missing sends on that leg does (one window, then one more).
func TestTheDirectorLegEnvelopeCarriesReplyByAndExpiry(t *testing.T) {
	f := newBusDirectorFixture(t, "test-busenv-dirtimes")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	sent := f.pub.director()
	if len(sent) != 1 {
		t.Fatalf("director sends = %d, want 1", len(sent))
	}
	e, window := sent[0].env, api.DefaultShiftHandoffWindow
	if e.ReplyBy == nil || !e.ReplyBy.Equal(listEpoch.Add(window)) || e.ExpiresAt == nil || !e.ExpiresAt.Equal(listEpoch.Add(2*window)) {
		t.Fatalf("reply_by %v expires_at %v, want %v and %v", e.ReplyBy, e.ExpiresAt, listEpoch.Add(window), listEpoch.Add(2*window))
	}
}

// A failed director publish takes the handoff-missing path: one undelivered
// warning, no attempt inside the window, a retry at the next window, then one
// send that later evaluations do not repeat.
func TestAFailedDirectorPublishIsRetriedAtTheNextWindowAndSentOnce(t *testing.T) {
	f := newBusDirectorFixture(t, "test-busenv-dirretry")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.finalBeat(s, api.BusBeatCauseRefused); err != nil {
		t.Fatal(err)
	}
	window := api.DefaultShiftHandoffWindow
	f.pub.set(errors.New("hub down"), false)
	f.evalBus()
	if n, u := f.pub.attempts(), f.ring.Snapshot(events.Filter{Kind: events.KindShiftHandoffUndelivered}, 0); n != 1 || len(u) != 1 || u[0].Severity != events.SeverityWarning {
		t.Fatalf("attempts = %d, undelivered = %+v, want 1 and one warning", n, u)
	}
	f.clock.Advance(window - time.Second)
	f.evalBus()
	if n := f.pub.attempts(); n != 1 {
		t.Fatalf("attempts = %d inside the window, want still 1", n)
	}
	f.clock.Advance(time.Second)
	f.evalBus()
	if n, u := f.pub.attempts(), f.count(events.KindShiftHandoffUndelivered); n != 2 || u != 1 {
		t.Fatalf("attempts = %d, undelivered events = %d at the next window, want 2 and still 1", n, u)
	}
	f.pub.set(nil, false)
	f.clock.Advance(window)
	f.evalBus()
	for i := 0; i < 3; i++ {
		f.clock.Advance(time.Hour)
		f.evalBus()
	}
	sent := f.pub.director()
	if len(sent) != 1 {
		t.Fatalf("director sends = %d after the retry and three later passes, want 1", len(sent))
	}
	if n := f.count(events.KindBusRefusalReported); n != 1 {
		t.Fatalf("%d reports, want one per record", n)
	}
}

// The hold's scope. A record waits only while its own seat's shift is pending or
// running, or while the controller would refuse to open its request: it opens no
// request for any role while a team shift is running (evaluateShiftTriggers
// returns at once on a running shift), but another role's pending request does
// not stop it, because requests are per role.
func TestAnotherRolesPendingRequestDoesNotHoldARepairedRecord(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-scope-req")
	other := manualHandoffRole(t.TempDir())
	other.Name = "other"
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { live.Roles = append(live.Roles, other); return nil }); err != nil {
		t.Fatal(err)
	}
	ws := strings.TrimSuffix(f.teamKey, "/squad")
	o := api.Session{Name: "squad-other-g1-0", Workspace: ws, Team: "squad", Role: "other", Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour)}
	seedSession(t, f.store, o)
	if err := f.ctrl.InitiateShiftOpts(f.teamKey, "other", ShiftOpts{}); err != nil {
		t.Fatal(err)
	}
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if req, ok := got.ShiftRequests[testShiftRole]; !ok || req.Session != s.Key() || req.Cause != api.HandoffCauseBusRepaired {
		t.Fatalf("ShiftRequests = %+v, want %s's own repaired request beside the other role's", got.ShiftRequests, s.Key())
	}
}

func TestARepairedRecordWaitsOutAnotherRolesRunningShiftThenShifts(t *testing.T) {
	f := newBusDeliverFixture(t, "test-busenv-scope-run")
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Shift = api.ShiftState{Phase: api.ShiftLaunching, Roles: []string{"other"}, OldGeneration: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	if got := f.evalBus(); len(got.ShiftRequests) != 0 || len(f.notices) != 0 {
		t.Fatalf("a record shifted during another role's shift: %+v, notices %q", got.ShiftRequests, f.notices)
	}
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { live.Shift = api.ShiftState{}; return nil }); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute)
	if got := f.evalBus(); len(got.ShiftRequests) != 1 || len(f.notices) != 1 {
		t.Fatalf("ShiftRequests = %+v, notices %q, want the held record to open its request once the team is idle", got.ShiftRequests, f.notices)
	}
}

// A mid-shift drop is reported by the one delivery path (director ruling
// 01M9HVKFFR): on release it publishes once to the supervisor role, or through
// the director leg when the team has no supervisor and the leg is on, with the
// same text and dedupe-id rule as the other two reports.
func TestAMidShiftDropPublishesOnceOnTheSameLegsAsTheOtherReports(t *testing.T) {
	for _, tc := range []struct {
		name          string
		supervisor    bool
		wantRole, dir int
	}{
		{"supervisor role", true, 1, 0},
		{"director leg", false, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBusDirectorFixture(t, "test-busenv-drop-"+strings.ReplaceAll(tc.name, " ", "-"))
			if tc.supervisor {
				if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error { live.Roles = append(live.Roles, supervisorRole()); return nil }); err != nil {
					t.Fatal(err)
				}
			}
			s := f.seed(time.Hour, 10*time.Minute, 0, 0)
			if _, err := f.manualShift(ShiftOpts{}); err != nil {
				t.Fatal(err)
			}
			f.clock.Advance(time.Minute)
			f.goStale(s)
			if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
				t.Fatal(err)
			}
			f.evalBus()
			f.clock.Advance(10 * time.Minute)
			f.finishShift(s)
			f.seedSuccessor()
			f.evalBus()
			f.clock.Advance(time.Hour)
			f.evalBus() // a repeat must send nothing more

			role, dir := f.pub.delivered(), f.pub.director()
			if len(role) != tc.wantRole || len(dir) != tc.dir {
				t.Fatalf("role sends %d, director sends %d, want %d and %d", len(role), len(dir), tc.wantRole, tc.dir)
			}
			m := append(role, dir...)[0]
			released := listEpoch.Add(11 * time.Minute)
			if got, want := envText(t, m.env), busText(f, s, api.BusBeatCauseRepaired, released); got != want {
				t.Fatalf("text = %q, want %q", got, want)
			}
			if !strings.Contains(m.msgID, s.Name) || !strings.Contains(m.msgID, fmt.Sprint(released.Unix())) {
				t.Fatalf("dedupe id %q, want it to name the seat and the episode", m.msgID)
			}
		})
	}
}

// Two replicas of one role. A shift is a whole role's: when it completes it
// replaces every seat of the role. A pending request or running shift therefore
// holds a repaired record of either replica, and when the hold clears the record
// is dropped if its own seat is gone, and otherwise its seat's own request opens.
//
// The two reachable ways for B to outlive the hold are the ones built here: a
// running shift that rolls back (nobody ends), and replica A's seat ending on its
// own with its pending request cleared. Neither replaces B.
func TestAHoldThatClearsWithTheSeatStillThereOpensItsOwnRequest(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "A ends on its own and its request clears"
		if running {
			name = "a running shift rolls back"
		}
		t.Run(name, func(t *testing.T) {
			f, a, b := newReplicaFixture(t, "test-busenv-clears-"+strings.ReplaceAll(name, " ", "-"))
			if running {
				f.startRunningShift(t)
			} else {
				got, err := f.manualShift(ShiftOpts{})
				if err != nil {
					t.Fatal(err)
				}
				if req := got.ShiftRequests[testShiftRole]; req.Session != a.Key() {
					t.Fatalf("setup: the manual request asks %s, want the older replica %s", req.Session, a.Key())
				}
			}
			f.clock.Advance(time.Minute)
			f.goStale(b)
			if err := f.finalBeat(b, api.BusBeatCauseRepaired); err != nil {
				t.Fatal(err)
			}
			held := f.evalBus()
			if running && len(held.ShiftRequests) != 0 {
				t.Fatalf("a record shifted during a running shift: %+v", held.ShiftRequests)
			}
			if !running && (len(held.ShiftRequests) != 1 || held.ShiftRequests[testShiftRole].Session != a.Key()) {
				t.Fatalf("ShiftRequests = %+v, want replica A's request left alone", held.ShiftRequests)
			}

			f.clock.Advance(10 * time.Minute)
			if !running {
				if err := f.store.UpdateSession(a.Key(), func(live *api.Session) error { live.State = api.SessionSucceeded; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			f.clearHold()
			f.goStale(b)
			got := f.evalBus()
			if req, ok := got.ShiftRequests[testShiftRole]; !ok || req.Session != b.Key() || req.Cause != api.HandoffCauseBusRepaired {
				t.Fatalf("ShiftRequests = %+v, want B's own repaired request once the hold clears", got.ShiftRequests)
			}
			if n := f.count(events.KindBusRefusalReported); n != 0 {
				t.Fatalf("%d drop reports, want none: B's seat is still there", n)
			}
		})
	}
}

// The real case: a role shift completes and replaces every seat, B's included. B's
// record is then dropped, with one warning report, and opens no request.
func TestARoleShiftThatReplacesTheOtherReplicaDropsItsRecord(t *testing.T) {
	f, a, b := newReplicaFixture(t, "test-busenv-replaced")
	if _, err := f.manualShift(ShiftOpts{}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute)
	f.goStale(b)
	if err := f.finalBeat(b, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	f.clock.Advance(10 * time.Minute)
	for _, s := range []api.Session{a, b} {
		if err := f.store.UpdateSession(s.Key(), func(live *api.Session) error { live.State = api.SessionSucceeded; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	f.clearHold()
	got := f.evalBus()
	if len(got.ShiftRequests) != 0 || got.Shift.Phase != api.ShiftNone {
		t.Fatalf("a dropped record opened a request or shift: %+v, phase %q", got.ShiftRequests, got.Shift.Phase)
	}
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
	if len(evs) != 1 || evs[0].Severity != events.SeverityWarning || evs[0].Session != b.Key() {
		t.Fatalf("events = %+v, want one warning report for %s", evs, b.Key())
	}
}

// newReplicaFixture is a role of two replicas, A the older (the one a shift asks).
func newReplicaFixture(t *testing.T, ws string) (*listFixture, api.Session, api.Session) {
	t.Helper()
	role := manualHandoffRole(t.TempDir())
	role.Replicas = 2
	f := newListFixture(t, ws, role)
	a := f.seed(time.Hour, 10*time.Minute, 0, 0)
	b := api.Session{Name: "squad-" + testShiftRole + "-g1-1", Workspace: strings.TrimSuffix(f.teamKey, "/squad"), Team: "squad", Role: testShiftRole, Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-30 * time.Minute)}
	seedSession(t, f.store, b)
	return f, a, b
}

func (f *listFixture) startRunningShift(t *testing.T) {
	t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Shift = api.ShiftState{Phase: api.ShiftLaunching, Roles: []string{testShiftRole}, OldGeneration: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// clearHold stands for the pending request or the running shift being over.
func (f *listFixture) clearHold() {
	f.t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Shift = api.ShiftState{}
		delete(live.ShiftRequests, testShiftRole)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// A shift that was stopped past its first role leaves the team generation
// advanced and the seats of roles that never got their turn alive at the old
// generation. Such a seat is not gone: when the hold clears its own request
// opens and nothing is dropped.
func TestAHoldThatClearsWithTheGenerationAdvancedAndTheSeatAliveOpensItsOwnRequest(t *testing.T) {
	f, _, b := newReplicaFixture(t, "test-busenv-genadv")
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Generation = 2
		live.Shift = api.ShiftState{Phase: api.ShiftLaunching, Roles: []string{testShiftRole}, OldGeneration: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute)
	f.goStale(b)
	if err := f.finalBeat(b, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	if got := f.evalBus(); len(got.ShiftRequests) != 0 {
		t.Fatalf("a record shifted during a running shift: %+v", got.ShiftRequests)
	}
	f.clock.Advance(10 * time.Minute)
	f.clearHold() // Shift cleared; Generation stays at 2
	f.goStale(b)
	got := f.evalBus()
	if got.Generation != 2 {
		t.Fatalf("setup: generation = %d, want it left at 2", got.Generation)
	}
	if req, ok := got.ShiftRequests[testShiftRole]; !ok || req.Session != b.Key() || req.Cause != api.HandoffCauseBusRepaired {
		t.Fatalf("ShiftRequests = %+v, want B's own repaired request, its seat being alive", got.ShiftRequests)
	}
	if n := f.count(events.KindBusRefusalReported); n != 0 {
		t.Fatalf("%d drop reports, want none", n)
	}
}

// A seat that failed or crashed is gone, as much as one that succeeded: its held
// record is dropped with one warning report, and no request opens for it.
func TestAHeldRecordOfASeatThatFailedOrCrashedIsDropped(t *testing.T) {
	for _, state := range []api.SessionState{api.SessionFailed, api.SessionCrashed} {
		t.Run(string(state), func(t *testing.T) {
			f, a, b := newReplicaFixture(t, "test-busenv-dead-"+string(state))
			if _, err := f.manualShift(ShiftOpts{}); err != nil {
				t.Fatal(err)
			}
			f.clock.Advance(time.Minute)
			f.goStale(b)
			if err := f.finalBeat(b, api.BusBeatCauseRepaired); err != nil {
				t.Fatal(err)
			}
			f.evalBus()
			f.clock.Advance(10 * time.Minute)
			if err := f.store.UpdateSession(a.Key(), func(live *api.Session) error { live.State = api.SessionSucceeded; return nil }); err != nil {
				t.Fatal(err)
			}
			if err := f.store.UpdateSession(b.Key(), func(live *api.Session) error { live.State = state; return nil }); err != nil {
				t.Fatal(err)
			}
			f.clearHold()
			got := f.evalBus()
			if len(got.ShiftRequests) != 0 || got.Shift.Phase != api.ShiftNone {
				t.Fatalf("a request or shift opened for a dead seat: %+v, phase %q", got.ShiftRequests, got.Shift.Phase)
			}
			evs := f.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
			if len(evs) != 1 || evs[0].Severity != events.SeverityWarning || evs[0].Session != b.Key() {
				t.Fatalf("events = %+v, want one warning report for %s", evs, b.Key())
			}
		})
	}
}

// A shim that was refused from its first dial never stamped a bus beat. Its
// repaired record is not read as a fresh beat: the seat's request opens.
func TestARepairedRecordOnASeatThatNeverBeatOpensItsRequest(t *testing.T) {
	f := newListFixture(t, "test-busenv-zerobeat", manualHandoffRole(t.TempDir()))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	if live, err := f.store.GetSession(s.Key()); err != nil || !live.LastBusBeat.IsZero() {
		t.Fatalf("setup: last bus beat %v, error %v, want a seat that never beat", live.LastBusBeat, err)
	}
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	got := f.evalBus()
	if req, ok := got.ShiftRequests[testShiftRole]; !ok || req.Session != s.Key() || req.Cause != api.HandoffCauseBusRepaired {
		t.Fatalf("ShiftRequests = %+v, want a repaired request for %s", got.ShiftRequests, s.Key())
	}
}

// With the per-tick auto-shift budget spent, a repaired record on a role that
// shifts at once is not consumed: it survives the tick and shifts on the next.
func TestARepairedRecordSurvivesASpentShiftBudgetAndShiftsOnTheNextTick(t *testing.T) {
	role := manualHandoffRole(t.TempDir())
	role.Shift = nil
	f := newListFixture(t, "test-busenv-budget", role)
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.ctrl.autoShiftsThisTick = maxAutoShiftsPerTick
	got := f.evalBus()
	if got.Shift.Phase != api.ShiftNone || len(got.BusRefusals) != 0 {
		t.Fatalf("a shift started or an episode opened on a spent budget: phase %q, episodes %+v", got.Shift.Phase, got.BusRefusals)
	}
	live, err := f.store.GetSession(s.Key())
	if err != nil {
		t.Fatal(err)
	}
	if live.BusRefusedCause != api.BusBeatCauseRepaired || live.BusRefusedAt.IsZero() {
		t.Fatalf("the record was consumed on a spent budget: cause %q at %v", live.BusRefusedCause, live.BusRefusedAt)
	}
	f.ctrl.autoShiftsThisTick = 0 // the next tick
	f.clock.Advance(time.Second)
	got = f.evalBus()
	if got.Shift.Phase != api.ShiftLaunching {
		t.Fatalf("phase = %q on the next tick, want launching", got.Shift.Phase)
	}
	if _, ok := got.BusRefusals[testShiftRole]; !ok {
		t.Fatalf("BusRefusals = %+v, want the episode opened by that shift", got.BusRefusals)
	}
}

// Two repaired records in one role on one tick: the seat whose name sorts first
// shifts, and the other is reported as blocked by the episode that shift opened.
// The seats are read in name order, so the pick does not depend on map order; the
// loop gives an unsorted read many chances to pick the other seat.
func TestTwoRepairedRecordsInOneRoleShiftTheFirstSeatByName(t *testing.T) {
	for i := 0; i < 8; i++ {
		role := manualHandoffRole(t.TempDir())
		role.Shift = nil
		role.Replicas = 2
		f := newListFixture(t, fmt.Sprintf("test-busenv-order-%d", i), role)
		a := f.seed(time.Hour, 10*time.Minute, 0, 0)
		b := api.Session{Name: "squad-" + testShiftRole + "-g1-1", Workspace: strings.TrimSuffix(f.teamKey, "/squad"), Team: "squad", Role: testShiftRole, Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour)}
		seedSession(t, f.store, b)
		for _, s := range []api.Session{a, b} {
			f.goStale(s)
			if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
				t.Fatal(err)
			}
		}
		got := f.evalBus()
		if got.Shift.Phase != api.ShiftLaunching {
			t.Fatalf("round %d: phase = %q, want one shift launched", i, got.Shift.Phase)
		}
		if ep := got.BusRefusals[testShiftRole]; ep.Session != a.Key() {
			t.Fatalf("round %d: the episode was opened by %q, want the first seat by name, %s", i, ep.Session, a.Key())
		}
		evs := f.ring.Snapshot(events.Filter{Kind: events.KindBusRefusalReported}, 0)
		if len(evs) != 1 || evs[0].Session != b.Key() {
			t.Fatalf("round %d: events = %+v, want one report for the second seat, %s", i, evs, b.Key())
		}
	}
}
