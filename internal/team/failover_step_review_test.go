package team

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// An answer belongs to the handoff it was asked under, and to that ask.

// redeclare changes the role's declared handoff, as an apply would.
func (f *stepFixture) redeclare(change func(*api.ShiftPolicy)) {
	f.t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		for i := range live.Roles {
			if live.Roles[i].Name == f.role {
				p := *live.Roles[i].Shift
				change(&p)
				live.Roles[i].Shift = &p
			}
		}
		return nil
	}); err != nil {
		f.t.Fatalf("redeclare: %v", err)
	}
}

func (f *stepFixture) file(seat int) string {
	return filepath.Join(f.dir, "squad-"+f.role+"-g1-"+string(rune('0'+seat))+".md")
}

// stamp sets the modification time of a seat's handoff.
func (f *stepFixture) stamp(seat int, at time.Time) {
	f.t.Helper()
	if err := os.Chtimes(f.file(seat), at, at); err != nil {
		f.t.Fatal(err)
	}
}

func (f *stepFixture) allMissing(why string) {
	f.t.Helper()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Missing, f.seats) || len(st.Written) != 0 {
		f.t.Errorf("%s: handoffs = %+v, want both missing", why, st)
	}
}

func movedPath(f *stepFixture) func(*api.ShiftPolicy) {
	return func(p *api.ShiftPolicy) { p.Handoff = filepath.Join(f.dir, "moved-{session}.md") }
}

func TestAHandoffEditedBeforeTheAnswerIsNotAnswered(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-edit-before")
	f.ask()
	f.redeclare(movedPath(f))
	for _, s := range []string{"0", "1"} {
		writeHandoff(t, f.dir, "moved-squad-"+f.role+"-g1-"+s, "notes\nEND HANDOFF\n")
	}
	f.tick()
	f.tick()
	f.allMissing("a path changed before the answer")
	f.refusesShift("a path changed before the answer")
}

func TestAHandoffEditedAfterTheAnswerIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*stepFixture){
		"path": func(f *stepFixture) { f.redeclare(movedPath(f)) },
		"marker": func(f *stepFixture) {
			f.redeclare(func(p *api.ShiftPolicy) { p.HandoffMarker = "DONE" })
		},
		"removed": func(f *stepFixture) { f.reapply("") },
	} {
		f := newStepFixture(t, "test-step-edit-"+name)
		f.ask()
		f.write(0)
		f.write(1)
		f.tick()
		change(f)
		f.allMissing(name)
		f.refusesShift(name)
		if name == "removed" {
			continue
		}
		f.tick()
		f.asked = nil
		f.ask()
		if len(f.asked) != len(f.seats) {
			t.Errorf("%s: a new ask reached %v, want both seats", name, f.asked)
		}
	}
}

// Taking the handoff away and declaring it again does not bring an answer
// back.
func TestAHandoffRemovedAndDeclaredAgainStaysUnanswered(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-redeclared")
	was := *f.team().Roles[0].Shift
	f.ask()
	f.write(0)
	f.write(1)
	f.tick()
	f.reapply("")
	f.tick()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles[0].Shift = &was
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	f.allMissing("declared again")
	f.refusesShift("declared again")
}

// editingSnapshots edits the role while the shift is being admitted, which is
// after the step's own check and before the shift is stored.
type editingSnapshots struct{ edit func() }

func (s editingSnapshots) AdmissionSnapshot(api.Team) admission.Snapshot {
	s.edit()
	return admission.Snapshot{LiveSessions: 2, DeclaredSessions: 2}
}

func TestAHandoffEditedAsTheShiftStartsStopsIt(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-edit-commit")
	f.ask()
	f.write(0)
	f.write(1)
	f.tick()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Budget = api.Budget{MaxSessions: 10}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.ctrl.Snapshots = editingSnapshots{edit: func() { f.redeclare(movedPath(f)) }}
	f.refusesShift("a path changed as the shift starts")
	if got := f.team(); got.Generation != 1 || len(got.ShiftRequests) != len(f.seats) {
		t.Errorf("generation %d, requests %+v, want the team as it was", got.Generation, got.ShiftRequests)
	}
}

// A file written earlier in the same second as the ask is not its answer.
func TestAHandoffFromEarlierInTheSecondOfTheAskIsNotItsAnswer(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-same-second")
	f.clock.Advance(900 * time.Millisecond)
	f.write(0)
	f.stamp(0, f.clock.Now().Add(-800*time.Millisecond))
	f.ask()
	f.tick()
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); len(st.Written) != 0 {
		t.Errorf("handoffs = %+v, want none written: the file is older than the ask", st)
	}
}

// The handoff of a dropped ask does not answer the next one, and a rewrite
// does.
func TestADroppedAsksHandoffDoesNotAnswerTheNextAsk(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-reask")
	f.clock.Advance(100 * time.Millisecond)
	f.ask()
	f.write(0)
	f.stamp(0, f.clock.Now().Add(100*time.Millisecond))
	if err := f.ctrl.DropRoleHandoffs(f.teamKey, f.role); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(300 * time.Millisecond)
	f.ask()
	f.tick()
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); len(st.Written) != 0 {
		t.Errorf("handoffs = %+v, want none written: the file answered the dropped ask", st)
	}
	f.write(0)
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Written, f.seats[:1]) {
		t.Errorf("handoffs = %+v, want the rewritten one written", st)
	}
}

// A complete handoff found at the first read after the window counts as
// written: a late handoff is safer kept than thrown away.
func TestAHandoffFoundAtTheFirstReadAfterTheWindowIsWritten(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-first-late-read")
	f.ask()
	f.clock.Advance(api.DefaultShiftHandoffWindow + time.Minute)
	f.write(0)
	f.tick()
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Written, f.seats[:1]) {
		t.Errorf("handoffs = %+v, want the first written and the second not", st)
	}
}

// hide makes the directory's contents impossible to look up, and returns how
// to bring them back. The directory becomes a link to itself meanwhile.
func hide(t *testing.T, dir string) (show func()) {
	t.Helper()
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	move(dir, dir+".real")
	if err := os.Symlink(filepath.Base(dir), dir); err != nil {
		t.Fatal(err)
	}
	return func() {
		move(dir, dir+".loop")
		move(dir+".real", dir)
	}
}

// A seat is asked only when marvel knows what was at its handoff path, or that
// nothing was.
func TestASeatWhosePathCannotBeReadIsNotAsked(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-unread")
	sub := filepath.Join(f.dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	f.redeclare(func(p *api.ShiftPolicy) { p.Handoff = filepath.Join(sub, "{session}.md") })
	f.clock.Advance(900 * time.Millisecond)
	old := filepath.Join(sub, "squad-"+f.role+"-g1-0.md")
	writeHandoff(t, sub, "squad-"+f.role+"-g1-0", "notes\nEND HANDOFF\n")
	at := f.clock.Now().Add(-800 * time.Millisecond)
	if err := os.Chtimes(old, at, at); err != nil {
		t.Fatal(err)
	}
	show := hide(t, sub)
	err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role)
	if err == nil || !strings.Contains(err.Error(), f.seats[0]) {
		t.Errorf("ask: %v, want a refusal naming %s", err, f.seats[0])
	}
	if got := f.team().ShiftRequests; len(f.asked) != 0 || len(got) != 0 {
		t.Errorf("notices %v, requests %+v, want neither", f.asked, got)
	}
	show()
	f.tick()
	f.tick()
	if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); len(st.Written) != 0 {
		t.Errorf("handoffs = %+v, want none written", st)
	}
	f.ask()
	if len(f.team().ShiftRequests) != len(f.seats) {
		t.Errorf("requests = %+v, want both once the path reads", f.team().ShiftRequests)
	}
}

func TestARefusedAskKeepsTheEarlierRequest(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-unread-again")
	f.ask()
	before := f.team().ShiftRequests
	sub := filepath.Join(f.dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	f.redeclare(func(p *api.ShiftPolicy) { p.Handoff = filepath.Join(sub, "{session}.md") })
	hide(t, sub)
	f.asked = nil
	if err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role); err == nil {
		t.Error("the ask was accepted, want a refusal")
	}
	if got := f.team().ShiftRequests; len(f.asked) != 0 || !maps.Equal(got, before) {
		t.Errorf("notices %v, requests %+v, want no notice and the earlier requests", f.asked, got)
	}
}

// A path with nothing at it, directory included, is asked.
func TestASeatWithNothingAtItsPathIsAsked(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-nothing")
	f.redeclare(func(p *api.ShiftPolicy) { p.Handoff = filepath.Join(f.dir, "none", "{session}.md") })
	f.ask()
	if len(f.asked) != len(f.seats) || len(f.team().ShiftRequests) != len(f.seats) {
		t.Errorf("notices %v, requests %+v, want both seats", f.asked, f.team().ShiftRequests)
	}
}

// A path that cannot be worked out is the same case as one that cannot be
// read. Not parallel: it clears HOME.
func TestASeatWhosePathCannotBeWorkedOutIsNotAsked(t *testing.T) {
	f := newStepFixture(t, "test-step-no-home")
	f.redeclare(func(p *api.ShiftPolicy) { p.Handoff = "~/handoffs/{session}.md" })
	t.Setenv("HOME", "")
	if err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role); err == nil {
		t.Error("the ask was accepted, want a refusal")
	}
	if len(f.asked) != 0 || len(f.team().ShiftRequests) != 0 {
		t.Errorf("notices %v, requests %+v, want neither", f.asked, f.team().ShiftRequests)
	}
}

// A missing handoff of a move is reported as one: why the seat was asked, and
// that the move waits. No shift is offered, since one is refused then.
func TestAMissingMoveHandoffIsReportedAsWaiting(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "test-step-report", true, true)
	f.seed(time.Hour, 10*time.Minute, 0, 0)
	if err := f.ctrl.AskRoleHandoffs(f.teamKey, testShiftRole); err != nil {
		t.Fatalf("ask: %v", err)
	}
	f.clock.Advance(api.DefaultShiftHandoffWindow + time.Second)
	for range 3 {
		f.evaluate()
		f.ctrl.handoffProbes.wait()
		f.clock.Advance(time.Second)
	}
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindShiftHandoffMissing}, 0)
	sent := f.pub.delivered()
	if len(evs) == 0 || len(sent) == 0 {
		t.Fatalf("events %d, envelopes %d, want both", len(evs), len(sent))
	}
	for name, got := range map[string]struct{ text, want string }{
		"event":    {evs[0].Message, "the move waits"},
		"envelope": {envText(t, sent[0].env), "was asked to write its handoff ahead of an account move"},
	} {
		if !strings.Contains(got.text, got.want) {
			t.Errorf("%s %q does not say %q", name, got.text, got.want)
		}
		if strings.Contains(got.text, "marvel shift") || strings.Contains(got.text, "max age") {
			t.Errorf("%s %q offers a refused shift or names max age", name, got.text)
		}
	}
}

// A file the step refuses is not reported as present.
func TestARefusedFileIsNotReportedPresent(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-repeat")
	f.clock.Advance(900 * time.Millisecond)
	f.write(0)
	f.stamp(0, f.clock.Now().Add(-800*time.Millisecond))
	f.ask()
	f.clock.Advance(api.DefaultShiftHandoffWindow + time.Second)
	f.tick()
	f.tick()
	f.clock.Advance(api.DefaultShiftHandoffWindow + time.Second)
	f.tick()
	f.tick()
	for _, ev := range f.ring.Snapshot(events.Filter{Kind: events.KindShiftHandoffMissing}, 0) {
		if strings.Contains(ev.Message, "now present") {
			t.Errorf("event %q calls the refused file present", ev.Message)
		}
	}
}

// Only a trigger's request is taken over. An operator's or a bus repair's
// refuses the step before anyone is asked.
func TestARequestThatIsNotATriggersRefusesTheStep(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{api.HandoffCauseManual, api.HandoffCauseBusRepaired} {
		f := newStepFixture(t, "test-step-holds-"+cause)
		held := api.ShiftRequest{Session: f.seats[1], Role: f.role, Cause: cause, RequestedAt: f.clock.Now()}
		if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
			live.ShiftRequests = map[string]api.ShiftRequest{held.Session: held}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		err := f.ctrl.AskRoleHandoffs(f.teamKey, f.role)
		if err == nil || !strings.Contains(err.Error(), held.Session) || !strings.Contains(err.Error(), cause) {
			t.Errorf("%s: ask: %v, want a refusal naming the seat and the cause", cause, err)
		}
		if got := f.team().ShiftRequests; len(f.asked) != 0 || len(got) != 1 || got[held.Session] != held {
			t.Errorf("%s: notices %v, requests %+v, want no notice and the request kept", cause, f.asked, got)
		}
	}
}

// A seat's repaired credential is not marked as waiting on a role shift while
// the step is asked, so a dropped step opens no bus episode.
func TestABusRecordDuringADroppedStepOpensNoEpisode(t *testing.T) {
	t.Parallel()
	f := newStepFixture(t, "test-step-bus")
	f.ask()
	seat, err := f.store.GetSession(f.seats[1])
	if err != nil {
		t.Fatal(err)
	}
	f.goStale(seat)
	if err := f.finalBeat(seat, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}
	f.evalBus()
	if got, err := f.store.GetSession(seat.Key()); err != nil || got.BusRefusedHeld {
		t.Errorf("held = %v (%v), want the record not waiting on a role shift", got.BusRefusedHeld, err)
	}
	if err := f.store.UpdateSession(seat.Key(), func(live *api.Session) error { live.State = api.SessionFailed; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.DropRoleHandoffs(f.teamKey, f.role); err != nil {
		t.Fatal(err)
	}
	if got := f.evalBus(); len(got.BusRefusals) != 0 {
		t.Errorf("bus episodes = %+v, want none", got.BusRefusals)
	}
}
