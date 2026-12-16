package team

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// Per-seat replacement beside what the trunk added under it: the refused
// credential reader (marvel#1730), and crash repair naming its predecessor.

// pass is one reconcile pass over the trigger, refused-credential and
// replacement steps, in reconcileTeam's order.
func (f *replFixture) pass() api.Team {
	f.t.Helper()
	f.ctrl.autoShiftsThisTick = 0
	team := f.team()
	f.ctrl.evaluateShiftTriggers(&team)
	f.ctrl.evaluateBusRefusals(&team)
	f.ctrl.advanceReplacements(&team)
	return f.team()
}

// repaired marks seat as having left on a credential that was then repaired.
func (f *replFixture) repaired(seat api.Session) {
	f.t.Helper()
	f.goStale(seat)
	if err := f.finalBeat(seat, api.BusBeatCauseRepaired); err != nil {
		f.t.Fatalf("final beat: %v", err)
	}
}

func (f *replFixture) record(key string) api.Session {
	f.t.Helper()
	s, err := f.store.GetSession(key)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// A pending request is keyed by session. The refused-credential path has to
// find it: it holds on any request of the role, and the request it opens itself
// counts as started, so the record is consumed.
func TestTheRefusalPathFindsARequestKeyedBySession(t *testing.T) {
	dir := t.TempDir()
	f := newListFixture(t, "test-repl-busfind", manualHandoffRole(dir))
	s := f.seed(time.Hour, 10*time.Minute, 0, 0)
	f.goStale(s)
	if err := f.finalBeat(s, api.BusBeatCauseRepaired); err != nil {
		t.Fatal(err)
	}

	got := f.evalBus()
	if _, ok := got.ShiftRequests[s.Key()]; !ok {
		t.Fatalf("ShiftRequests = %+v, want one keyed by %s", got.ShiftRequests, s.Key())
	}
	if !f.ctrl.busShiftHolds(&got, &got.Roles[0]) {
		t.Errorf("busShiftHolds = false with a request pending for the role")
	}
	rec, err := f.store.GetSession(s.Key())
	if err != nil {
		t.Fatal(err)
	}
	if !rec.BusRefusedAt.IsZero() {
		t.Errorf("record still set after its request opened: the start was not seen")
	}
	if _, ok := got.BusRefusals[testShiftRole]; !ok {
		t.Errorf("no episode opened for the role: %+v", got.BusRefusals)
	}
}

// While a replacement of the role stands the record waits: no second request
// opens beside it, and a role with no handoff is not shifted. The record is not
// marked held, so a replacement that ends does not count as the role's shift.
func TestARepairedRecordWaitsOutAStandingReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, ws string
		handoff  bool
	}{
		{"role with a handoff", "test-repl-buswait", true},
		{"role with no handoff", "test-repl-buswaitnone", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReplFixture(t, tc.ws, ageCond())
			if !tc.handoff {
				if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
					live.Roles[0].Shift = nil
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			a, b := f.pair(1, time.Hour, time.Hour, 0)
			f.entry(a, 2, api.ShiftTriggerMaxAge, true, f.clock.Now())
			f.repaired(b)

			got := f.pass()
			if len(got.ShiftRequests) != 0 || got.Shift.Phase != api.ShiftNone {
				t.Fatalf("beside a standing replacement: requests %+v, phase %q", got.ShiftRequests, got.Shift.Phase)
			}
			rec := f.record(b.Key())
			if rec.BusRefusedAt.IsZero() || rec.BusRefusedHeld {
				t.Fatalf("record: refused at %v, held %v; want it waiting and not held", rec.BusRefusedAt, rec.BusRefusedHeld)
			}
		})
	}
}

// A repaired credential shifts the whole role, as a manual role shift does
// (docs/design/bus-credential-reports.md), never one seat of it.
func TestARepairedCredentialShiftsTheRoleAndNotOneSeat(t *testing.T) {
	f := newReplFixture(t, "test-repl-busrole", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	f.b = api.Session{} // the role shift takes both seats
	f.repaired(a)

	f.pass() // the request
	writeHandoff(t, f.dir, a.Name, "notes\nEND HANDOFF\n")
	f.clock.Advance(time.Minute)
	f.pass() // the read starts
	f.ctrl.handoffProbes.wait()
	f.clock.Advance(time.Minute)
	got := f.pass()

	if len(got.Replacements) != 0 {
		t.Fatalf("Replacements = %+v, want none: the whole role shifts", got.Replacements)
	}
	if got.Shift.Phase == api.ShiftNone || len(got.Shift.Roles) != 1 || got.Shift.Roles[0] != testShiftRole {
		t.Fatalf("shift = %+v, want one of role %s", got.Shift, testShiftRole)
	}
	if n := f.count(events.KindShiftSeatDrained); n != 0 {
		t.Errorf("%d seats drained by a replacement", n)
	}
}

// Both seats of a replacement gone: the seat the reconciler spawns next still
// names the predecessor, as a crash repair does, so it is not started at the
// head of its mail.
func TestAReplacementThatLosesBothSeatsKeepsThePredecessor(t *testing.T) {
	f := newReplFixture(t, "test-repl-bothgone", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	f.setGeneration(4) // the plain spawn is at the team's generation
	f.entry(a, 2, api.ShiftTriggerMaxAge, false, f.clock.Now())
	if err := f.store.DeleteSession(a.Key()); err != nil {
		t.Fatal(err)
	}

	got := f.pass()
	if len(got.Replacements) != 0 {
		t.Fatalf("Replacements = %+v, want the entry cleared", got.Replacements)
	}
	preds := f.ctrl.pendingCrashPredecessors(&got, testShiftRole, got.Generation)
	if len(preds) != 1 || preds[0] != a.Key() {
		t.Fatalf("predecessors for the next spawn = %v, want %s", preds, a.Key())
	}
}

// A successor names its predecessor, so marvel says nothing about where its
// mail starts.
func TestAReplacementSuccessorHasNoDirectorStart(t *testing.T) {
	f := newReplFixture(t, "test-repl-dstart", ageCond())
	a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	f.tick()
	if len(f.created) != 1 {
		t.Fatalf("successors created = %d, want 1", len(f.created))
	}
	if s := f.created[0]; s.DirectorStart != "" || s.Predecessor != a.Key() {
		t.Errorf("successor: DirectorStart %q, Predecessor %q; want none and %s", s.DirectorStart, s.Predecessor, a.Key())
	}
}

// A standing replacement and an open refused-credential episode both survive a
// restart, and a request stored by role name is rekeyed after it.
func TestReplacementsAndBusRefusalsSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.db")
	store, _, cleanup := setupWithBolt(t, path)
	const ws = "test-repl-persist"
	createTeamFixture(t, store, ws, "squad", []api.Role{manualHandoffRole(t.TempDir())})
	pred := ws + "/squad-" + testShiftRole + "-g1-0"
	if err := store.UpdateTeam(ws+"/squad", func(live *api.Team) error {
		live.Replacements = map[string]api.Replacement{pred: {Predecessor: pred, Successor: ws + "/squad-" + testShiftRole + "-g1-1", Role: testShiftRole}}
		live.BusRefusals = map[string]api.BusRefusal{testShiftRole: {At: listEpoch}}
		live.ShiftRequests = map[string]api.ShiftRequest{testShiftRole: {Session: pred, Cause: api.HandoffCauseManual}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cleanup()

	store2, ctrl2, cleanup2 := setupWithBolt(t, path)
	t.Cleanup(cleanup2)
	got, err := store2.GetTeam(ws + "/squad")
	if err != nil {
		t.Fatal(err)
	}
	ctrl2.normalizeShiftRequests(&got)
	got, err = store2.GetTeam(ws + "/squad")
	if err != nil {
		t.Fatal(err)
	}
	if got.Replacements[pred].Predecessor != pred {
		t.Errorf("Replacements after restart = %+v", got.Replacements)
	}
	if !got.BusRefusals[testShiftRole].At.Equal(listEpoch) {
		t.Errorf("BusRefusals after restart = %+v", got.BusRefusals)
	}
	if req := got.ShiftRequests[pred]; req.Role != testShiftRole || len(got.ShiftRequests) != 1 {
		t.Errorf("ShiftRequests after rekey = %+v", got.ShiftRequests)
	}
}

// Past the deadline with the successor unready and the predecessor already
// gone, the entry clears too: the next spawn still names the predecessor, and
// the event does not say it keeps running.
func TestAnOverdueReplacementWhosePredecessorIsGoneKeepsIt(t *testing.T) {
	for _, tc := range []struct {
		name, ws  string
		successor bool
	}{
		{"successor not ready", "test-repl-overdue", true},
		{"successor never created", "test-repl-overduenone", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReplFixture(t, tc.ws, ageCond())
			a, _ := f.pair(1, time.Hour, time.Hour, 0)
			f.setGeneration(4)
			f.entry(a, 2, api.ShiftTriggerMaxAge, tc.successor, f.clock.Now())
			if err := f.store.DeleteSession(a.Key()); err != nil {
				t.Fatal(err)
			}
			f.clock.Advance(f.ctrl.shiftTimeout() + time.Second)

			got := f.pass()
			if len(got.Replacements) != 0 {
				t.Fatalf("Replacements = %+v, want the entry cleared", got.Replacements)
			}
			preds := f.ctrl.pendingCrashPredecessors(&got, testShiftRole, got.Generation)
			if len(preds) != 1 || preds[0] != a.Key() {
				t.Errorf("predecessors for the next spawn = %v, want %s", preds, a.Key())
			}
			aborted := f.ring.Snapshot(events.Filter{Kind: events.KindShiftReplaceAborted}, 0)
			if len(aborted) != 1 || strings.Contains(aborted[0].Message, "keeps running") || !strings.Contains(aborted[0].Message, a.Key()+" is gone") {
				t.Errorf("aborted events = %+v, want one that says %s is gone", aborted, a.Key())
			}
		})
	}
}
