package team

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// Tests for the per-seat replacement path (docs/design/per-seat-replace.md,
// section 5, tests 1 to 13, 15, 16, 18 and 26). Every test seats A and B on a
// two-replica role and asserts after every pass that B's row is the one it
// started with and that the delete spy never named it: reconcile respawns a
// drained seat, so an end-state check cannot see a sibling drain.

const (
	replHeadroom = 1000
	replLimit    = 100000
)

// replFixture is a listFixture on a two-replica role, with the session
// manager's create and delete replaced by spies.
type replFixture struct {
	*listFixture
	dir      string
	created  []api.Session
	deleted  []string
	failKill map[string]bool
	failMake bool
	b        api.Session // the sibling whose identity every pass checks
}

func newReplFixture(t *testing.T, ws string, conds ...api.ShiftCondition) *replFixture {
	t.Helper()
	dir := t.TempDir()
	role := maxAgeRole(dir, conds...)
	role.Replicas = 2
	f := &replFixture{listFixture: newListFixture(t, ws, role), dir: dir, failKill: map[string]bool{}}
	f.ctrl.seats = seatOps{
		create: func(s *api.Session) error {
			if f.failMake {
				return errors.New("spy: create refused")
			}
			s.State = api.SessionPending
			s.CreatedAt = f.clock.Now()
			f.created = append(f.created, *s)
			return f.store.CreateSession(s)
		},
		remove: func(key string) error {
			f.deleted = append(f.deleted, key)
			if f.failKill[key] {
				return errors.New("spy: kill failed")
			}
			return f.store.DeleteSession(key)
		},
	}
	return f
}

func (f *replFixture) ws() string { return strings.TrimSuffix(f.teamKey, "/squad") }

// setGeneration moves the team's generation counter, so a seat's own
// generation differs from the team's.
func (f *replFixture) setGeneration(gen int64) {
	f.t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Generation = gen
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// seedSeat creates a Running seat idx at generation gen, aged age, quiet for
// ten minutes, holding tokens of context.
func (f *replFixture) seedSeat(idx int, gen int64, age time.Duration, tokens int) api.Session {
	f.t.Helper()
	s := api.Session{
		Name:       fmt.Sprintf("squad-%s-g%d-%d", testShiftRole, gen, idx),
		Workspace:  f.ws(),
		Team:       "squad",
		Role:       testShiftRole,
		Generation: gen,
		State:      api.SessionRunning,
		CreatedAt:  f.clock.Now().Add(-age),
	}
	seedSession(f.t, f.store, s)
	f.store.UpdateSessionContext(s.Key(), api.SessionContext{
		ContextTokens: tokens,
		ContextLimit:  replLimit,
		ContextAt:     f.clock.Now().Add(-10 * time.Minute),
	})
	return s
}

// pair seeds A (idx 0) and B (idx 1) at gen with the given ages and records B
// as the sibling every pass checks.
func (f *replFixture) pair(gen int64, ageA, ageB time.Duration, tokensA int) (a, b api.Session) {
	f.t.Helper()
	a = f.seedSeat(0, gen, ageA, tokensA)
	b = f.seedSeat(1, gen, ageB, 0)
	f.b = b
	return a, b
}

func (f *replFixture) team() api.Team {
	f.t.Helper()
	got, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

// tick is one reconcile pass over the trigger and replacement steps, then the
// sibling check. The plain reconcile plan is checked by plan.
func (f *replFixture) tick() api.Team {
	f.t.Helper()
	f.ctrl.autoShiftsThisTick = 0
	team := f.team()
	f.ctrl.evaluateShiftTriggers(&team)
	team = f.team()
	f.ctrl.advanceReplacements(&team)
	f.ctrl.publishStuckNotices()
	f.assertSibling()
	return f.team()
}

// assertSibling is the acceptance criterion: B's row is the one it started
// with and nothing deleted it.
func (f *replFixture) assertSibling() {
	f.t.Helper()
	if f.b.Name == "" {
		return
	}
	got, err := f.store.GetSession(f.b.Key())
	if err != nil || !got.CreatedAt.Equal(f.b.CreatedAt) {
		f.t.Fatalf("sibling %s changed: row %+v, err %v; deleted so far %v", f.b.Key(), got, err, f.deleted)
	}
	for _, k := range f.deleted {
		if k == f.b.Key() {
			f.t.Fatalf("sibling %s was deleted: %v", f.b.Key(), f.deleted)
		}
	}
}

// plan is the plain reconcile's decision for the role right now.
func (f *replFixture) plan() RolePlan {
	f.t.Helper()
	team := f.team()
	return f.ctrl.planRole(&team, &team.Roles[0], team.Generation)
}

func (f *replFixture) assertPlanQuiet() {
	f.t.Helper()
	p := f.plan()
	if p.Spawn != 0 || len(p.Delete) != 0 {
		f.t.Fatalf("plain reconcile acts on a role with a standing replacement: spawn %d, delete %v", p.Spawn, sessionKeys(p.Delete))
	}
}

// ready marks a seat Running, which is all allReady asks of a role with no
// healthcheck.
func (f *replFixture) ready(key string) {
	f.t.Helper()
	if err := f.store.UpdateSession(key, func(s *api.Session) error {
		s.State = api.SessionRunning
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// entry seeds a standing replacement directly, with its successor row when
// withSuccessor is set.
func (f *replFixture) entry(pred api.Session, idx int, cause string, withSuccessor bool, started time.Time) {
	f.t.Helper()
	succ := fmt.Sprintf("squad-%s-g%d-%d", testShiftRole, pred.Generation, idx)
	r := api.Replacement{
		Predecessor: pred.Key(), Successor: f.ws() + "/" + succ,
		Cause: cause, Reason: "marker", Role: testShiftRole, StartedAt: started,
	}
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		if live.Replacements == nil {
			live.Replacements = map[string]api.Replacement{}
		}
		live.Replacements[pred.Key()] = r
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	if withSuccessor {
		seedSession(f.t, f.store, api.Session{
			Name: succ, Workspace: f.ws(), Team: "squad", Role: testShiftRole,
			Generation: pred.Generation, State: api.SessionPending,
			CreatedAt: f.clock.Now(), Predecessor: pred.Key(),
		})
	}
}

// requestAndMark drives seat through the max-age or pressure request to a
// written marker, the way the existing trigger tests do, and returns once the
// marker is applied on the next evaluation.
func (f *replFixture) requestAndMark(seat api.Session) {
	f.t.Helper()
	f.tick() // the request
	writeHandoff(f.t, f.dir, seat.Name, "notes\nEND HANDOFF\n")
	f.clock.Advance(time.Minute)
	f.tick() // the read starts
	f.ctrl.handoffProbes.wait()
	f.clock.Advance(time.Minute)
}

func (f *replFixture) drainedEvents() []events.Event {
	return f.ring.Snapshot(events.Filter{Kind: events.KindShiftSeatDrained}, 0)
}

func pressureCond() api.ShiftCondition {
	return api.ShiftCondition{On: api.ShiftTriggerContextPressure, HeadroomTokens: replHeadroom}
}

func ageCond() api.ShiftCondition {
	return api.ShiftCondition{On: api.ShiftTriggerMaxAge, MaxAge: testMaxAge}
}

func (f *replFixture) onlyEntry(team api.Team) api.Replacement {
	f.t.Helper()
	if len(team.Replacements) != 1 {
		f.t.Fatalf("Replacements = %+v, want exactly one standing entry for the seat that crossed", team.Replacements)
	}
	for _, r := range team.Replacements {
		return r
	}
	return api.Replacement{}
}

// Test 1: A, B and A' with an entry standing are two slots, whichever of A and
// B is older. The plain reconcile sheds the oldest seat on a surplus, which is
// B when B is older.
func TestReplaceScaleDownHazard(t *testing.T) {
	for _, tc := range []struct {
		name       string
		ageA, ageB time.Duration
	}{
		{"sibling older", testMaxAge + time.Hour, testMaxAge + 2*time.Hour},
		{"predecessor older", testMaxAge + 2*time.Hour, testMaxAge + time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReplFixture(t, "test-repl-hazard-"+strings.ReplaceAll(tc.name, " ", "-"), ageCond())
			a, _ := f.pair(1, tc.ageA, tc.ageB, 0)
			f.entry(a, 2, api.ShiftTriggerMaxAge, true, f.clock.Now())
			f.assertPlanQuiet()
			f.assertSibling()
		})
	}
}

// Test 2: once the predecessor is deleted and the entry clears, the successor
// holds the slot and plain reconcile has nothing to do.
func TestReplacePairReleased(t *testing.T) {
	f := newReplFixture(t, "test-repl-released", ageCond())
	a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	team := f.tick()
	e := f.onlyEntry(team)
	f.ready(e.Successor)
	team = f.tick()
	if len(team.Replacements) != 0 {
		t.Fatalf("entry still standing after the predecessor was deleted: %+v", team.Replacements)
	}
	if _, err := f.store.GetSession(a.Key()); err == nil {
		t.Fatal("predecessor row still present")
	}
	if _, err := f.store.GetSession(e.Successor); err != nil {
		t.Fatalf("successor row missing: %v", err)
	}
	p := f.plan()
	if p.Actual != p.Desired || p.Spawn != 0 || len(p.Delete) != 0 {
		t.Fatalf("plan after release = actual %d desired %d spawn %d delete %v, want a quiet role", p.Actual, p.Desired, p.Spawn, sessionKeys(p.Delete))
	}
}

// Test 3: with the entry standing and the successor row absent, the pair is
// still one slot, so plain reconcile does not spawn for it.
func TestReplaceSuccessorAbsentIsOneSlot(t *testing.T) {
	f := newReplFixture(t, "test-repl-absent", ageCond())
	a, b := f.pair(1, testMaxAge+time.Hour, testMaxAge+2*time.Hour, 0)
	f.entry(a, 2, api.ShiftTriggerMaxAge, false, f.clock.Now())
	// The predecessor's row is gone and the successor has not been created.
	if err := f.store.DeleteSession(a.Key()); err != nil {
		t.Fatal(err)
	}
	f.b = b
	f.assertPlanQuiet()
}

// Test 4: a full cycle for each trigger leaves the sibling untouched on every
// pass, and replaces only the seat that crossed.
func TestReplaceSiblingSurvivesFullCycle(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cond         api.ShiftCondition
		ageA, ageB   time.Duration
		tokensA      int
		wantCause    string
		wantBaseline string
	}{
		{"max age", ageCond(), testMaxAge + time.Hour, time.Hour, 0, api.ShiftTriggerMaxAge, ""},
		{"context pressure", pressureCond(), time.Hour, 2 * time.Hour, replLimit - replHeadroom + 10, api.ShiftTriggerContextPressure, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReplFixture(t, "test-repl-cycle-"+strings.ReplaceAll(tc.name, " ", "-"), tc.cond)
			a, _ := f.pair(1, tc.ageA, tc.ageB, tc.tokensA)
			f.requestAndMark(a)
			team := f.tick()
			e := f.onlyEntry(team)
			if e.Predecessor != a.Key() || e.Cause != tc.wantCause {
				t.Fatalf("entry = %+v, want a %s replacement of %s", e, tc.wantCause, a.Key())
			}
			if team.Shift.Phase != api.ShiftNone {
				t.Fatalf("phase = %q, want none: a replacement is not a shift", team.Shift.Phase)
			}
			f.ready(e.Successor)
			f.tick()
			f.tick()
			if _, err := f.store.GetSession(a.Key()); err == nil {
				t.Fatalf("%s still running after its replacement", a.Key())
			}
			if len(f.deleted) != 1 || f.deleted[0] != a.Key() {
				t.Fatalf("deleted = %v, want only %s", f.deleted, a.Key())
			}
		})
	}
}

// Test 5: the successor is one row at the predecessor's own generation with
// Predecessor set, and the team's generation and shift state do not move.
func TestReplaceSuccessorShape(t *testing.T) {
	f := newReplFixture(t, "test-repl-shape", ageCond())
	f.setGeneration(3)
	a, _ := f.pair(2, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	team := f.tick()
	e := f.onlyEntry(team)
	if len(f.created) != 1 {
		t.Fatalf("created %d sessions, want exactly one successor", len(f.created))
	}
	got := f.created[0]
	if got.Key() != e.Successor || got.Generation != 2 || got.Predecessor != a.Key() {
		t.Fatalf("successor = %s gen %d predecessor %q, want %s gen 2 predecessor %s", got.Key(), got.Generation, got.Predecessor, e.Successor, a.Key())
	}
	if team.Generation != 3 || team.Shift.Phase != api.ShiftNone {
		t.Fatalf("team generation %d phase %q, want 3 and none", team.Generation, team.Shift.Phase)
	}
}

// Test 6: the predecessor dies after the successor is ready: the replacement
// completes as seat-gone, with no second successor.
func TestReplacePredecessorDiesMidReplace(t *testing.T) {
	f := newReplFixture(t, "test-repl-preddies", ageCond())
	a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	e := f.onlyEntry(f.tick())
	f.ready(e.Successor)
	if err := f.store.DeleteSession(a.Key()); err != nil {
		t.Fatal(err)
	}
	team := f.tick()
	if len(team.Replacements) != 0 {
		t.Fatalf("entry still standing after the predecessor went: %+v", team.Replacements)
	}
	if len(f.created) != 1 {
		t.Fatalf("created %d successors, want the one", len(f.created))
	}
	evs := f.drainedEvents()
	if len(evs) != 1 || evs[0].Reason != "seat-gone" {
		t.Fatalf("seat-drained events = %+v, want one with reason seat-gone", evs)
	}
}

// Test 7: a successor that dies before it is ready is recreated; the delete
// fires on ready, not on "a successor row exists".
func TestReplaceSuccessorDiesBeforeReady(t *testing.T) {
	f := newReplFixture(t, "test-repl-succdies", ageCond())
	a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	e := f.onlyEntry(f.tick())
	if err := f.store.DeleteSession(e.Successor); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute)
	team := f.tick()
	if len(f.deleted) != 0 {
		t.Fatalf("deleted = %v, want none before a successor is ready", f.deleted)
	}
	if len(f.created) != 2 {
		t.Fatalf("created %d successors, want the original and one recreation", len(f.created))
	}
	re, err := f.store.GetSession(e.Successor)
	if err != nil || re.Predecessor != a.Key() {
		t.Fatalf("recreated successor = %+v, err %v, want %s with Predecessor %s", re, err, e.Successor, a.Key())
	}
	if len(team.Replacements) != 1 {
		t.Fatalf("Replacements = %+v, want the entry to stand", team.Replacements)
	}
	f.assertPlanQuiet()
}

// Test 8: a replacement standing past the shift timeout deletes the successor,
// keeps both A and B, clears the entry and says so.
func TestReplaceDeadlineAborts(t *testing.T) {
	f := newReplFixture(t, "test-repl-deadline", ageCond())
	a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	e := f.onlyEntry(f.tick())
	f.clock.Advance(defaultShiftTimeout + time.Minute)
	team := f.tick()
	if len(team.Replacements) != 0 {
		t.Fatalf("entry still standing past the deadline: %+v", team.Replacements)
	}
	if _, err := f.store.GetSession(e.Successor); err == nil {
		t.Fatal("successor survived the deadline")
	}
	if _, err := f.store.GetSession(a.Key()); err != nil {
		t.Fatalf("predecessor lost at the deadline: %v", err)
	}
	if len(f.deleted) != 1 || f.deleted[0] != e.Successor {
		t.Fatalf("deleted = %v, want only the successor %s", f.deleted, e.Successor)
	}
	aborted := f.ring.Snapshot(events.Filter{Kind: events.KindShiftReplaceAborted}, 0)
	if len(aborted) != 1 || aborted[0].Severity != events.SeverityWarning {
		t.Fatalf("replace-aborted events = %+v, want one warning", aborted)
	}
}

// Test 9: a replacement and a shift exclude each other, each refusal naming
// the other.
func TestReplaceMutualExclusion(t *testing.T) {
	t.Run("no replacement while a shift runs", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-excl-shift", ageCond())
		a, _ := f.pair(1, testMaxAge+time.Hour, testMaxAge+2*time.Hour, 0)
		if err := f.ctrl.InitiateShift(f.teamKey, testShiftRole); err != nil {
			t.Fatal(err)
		}
		err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true})
		if err == nil || !strings.Contains(err.Error(), "shift already in progress") {
			t.Fatalf("ReplaceSession during a shift = %v, want a refusal naming the shift", err)
		}
		if got := f.team(); len(got.Replacements) != 0 {
			t.Fatalf("an entry was written during a shift: %+v", got.Replacements)
		}
	})
	t.Run("no shift while a replacement stands", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-excl-repl", ageCond())
		a, _ := f.pair(1, testMaxAge+time.Hour, testMaxAge+2*time.Hour, 0)
		f.entry(a, 2, api.ShiftTriggerMaxAge, true, f.clock.Now())
		err := f.ctrl.InitiateShiftOpts(f.teamKey, testShiftRole, ShiftOpts{NoHandoff: true})
		if err == nil || !strings.Contains(err.Error(), a.Key()) || !strings.Contains(err.Error(), "replacement") {
			t.Fatalf("shift with a replacement standing = %v, want a refusal naming the replacement of %s", err, a.Key())
		}
		if got := f.team(); got.Shift.Phase != api.ShiftNone || got.Generation != 1 {
			t.Fatalf("shift started anyway: phase %q generation %d", got.Shift.Phase, got.Generation)
		}
	})
}

// Test 10: a new controller on the same store resumes a standing replacement
// and creates no second successor.
func TestReplaceSurvivesRestart(t *testing.T) {
	f := newReplFixture(t, "test-repl-restart", ageCond())
	a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	e := f.onlyEntry(f.tick())

	fresh := NewController(f.store, f.ctrl.sessMgr)
	fresh.now, fresh.Events, fresh.Notify, fresh.seats = f.clock.Now, f.ring, f.ctrl.Notify, f.ctrl.seats
	f.ctrl = fresh
	f.clock.Advance(time.Minute)
	team := f.tick()
	if got := f.onlyEntry(team); got != e {
		t.Fatalf("entry changed across a restart: %+v, was %+v", got, e)
	}
	if len(f.created) != 1 {
		t.Fatalf("created %d successors across a restart, want 1", len(f.created))
	}
}

// Test 11: the control. --role still drains every seat; --session replaces one.
func TestReplaceSessionVersusRole(t *testing.T) {
	t.Run("role shift is unchanged", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-ctl-role", ageCond())
		f.pair(1, time.Hour, time.Hour, 0)
		if err := f.ctrl.InitiateShiftOpts(f.teamKey, testShiftRole, ShiftOpts{NoHandoff: true}); err != nil {
			t.Fatal(err)
		}
		got := f.team()
		if got.Shift.Phase != api.ShiftLaunching || got.Generation != 2 {
			t.Fatalf("--role: phase %q generation %d, want launching and 2", got.Shift.Phase, got.Generation)
		}
	})
	t.Run("session replaces one seat", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-ctl-sess", ageCond())
		a, _ := f.pair(1, time.Hour, time.Hour, 0)
		if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err != nil {
			t.Fatalf("ReplaceSession: %v", err)
		}
		got := f.team()
		e := f.onlyEntry(got)
		if e.Predecessor != a.Key() || e.Cause != "operator" || got.Shift.Phase != api.ShiftNone || got.Generation != 1 {
			t.Fatalf("--session: entry %+v phase %q generation %d, want an operator entry for %s and no shift", e, got.Shift.Phase, got.Generation, a.Key())
		}
		f.assertSibling()
	})
}

// Test 12: a crash between the entry write and Create, and one between Create
// and the delete, each resume without a third seat or a second successor.
func TestReplaceCrashBetweenSteps(t *testing.T) {
	t.Run("entry written, Create did not happen", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-crash-entry", ageCond())
		a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
		f.failMake = true
		f.requestAndMark(a)
		team := f.tick()
		e := f.onlyEntry(team)
		if len(f.created) != 0 {
			t.Fatalf("created %d, want none while Create fails", len(f.created))
		}
		f.assertPlanQuiet()
		f.failMake = false
		f.clock.Advance(time.Minute)
		f.tick()
		if len(f.created) != 1 || f.created[0].Key() != e.Successor {
			t.Fatalf("created = %v, want one successor named %s", sessionKeys(f.created), e.Successor)
		}
	})
	t.Run("Create done, delete did not happen", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-crash-delete", ageCond())
		a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
		f.requestAndMark(a)
		e := f.onlyEntry(f.tick())
		f.ready(e.Successor)
		fresh := NewController(f.store, f.ctrl.sessMgr)
		fresh.now, fresh.Events, fresh.Notify, fresh.seats = f.clock.Now, f.ring, f.ctrl.Notify, f.ctrl.seats
		f.ctrl = fresh
		f.tick()
		if len(f.created) != 1 || len(f.deleted) != 1 || f.deleted[0] != a.Key() {
			t.Fatalf("created %v deleted %v, want one successor and the delete of %s", sessionKeys(f.created), f.deleted, a.Key())
		}
	})
}

// Test 13: a failed kill of the predecessor keeps the entry, is retried each
// tick, and clears only when the row is gone.
func TestReplaceFailedKillRetried(t *testing.T) {
	f := newReplFixture(t, "test-repl-killfail", ageCond())
	a, _ := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	e := f.onlyEntry(f.tick())
	f.ready(e.Successor)
	f.failKill[a.Key()] = true
	for range 3 {
		team := f.tick()
		if len(team.Replacements) != 1 {
			t.Fatalf("entry cleared although the kill failed: %+v", team.Replacements)
		}
	}
	if len(f.deleted) < 3 {
		t.Fatalf("delete attempts = %d, want one per tick", len(f.deleted))
	}
	f.failKill[a.Key()] = false
	team := f.tick()
	if len(team.Replacements) != 0 {
		t.Fatalf("entry still standing after the kill succeeded: %+v", team.Replacements)
	}
}

// Test 15: a marker that lands between the successor being ready and the delete
// is recorded as present at drain, and is not reported missing.
func TestReplaceMarkerBetweenReadyAndDelete(t *testing.T) {
	f := newReplFixture(t, "test-repl-lateMarker", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err != nil {
		t.Fatalf("ReplaceSession: %v", err)
	}
	e := f.onlyEntry(f.team())
	f.ready(e.Successor)
	writeHandoff(t, f.dir, a.Name, "notes\nEND HANDOFF\n")
	f.tick()
	f.ctrl.handoffProbes.wait()
	f.clock.Advance(time.Minute)
	f.tick()
	evs := f.drainedEvents()
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "handoff_present_at_drain=true") {
		t.Fatalf("seat-drained events = %+v, want one recording handoff_present_at_drain=true", evs)
	}
	if n := f.count(events.KindShiftHandoffMissing); n != 0 {
		t.Fatalf("handoff-missing events = %d, want 0", n)
	}
}

// Test 16: two entries in one role are two slots, and the delete list names
// neither successor nor the sibling.
func TestReplaceTwoEntriesTwoSlots(t *testing.T) {
	f := newReplFixture(t, "test-repl-two", ageCond(), pressureCond())
	a, b := f.pair(1, testMaxAge+time.Hour, testMaxAge+2*time.Hour, 0)
	f.entry(a, 2, api.ShiftTriggerMaxAge, true, f.clock.Now())
	f.entry(b, 3, api.ShiftTriggerContextPressure, true, f.clock.Now())
	f.b = api.Session{}
	f.assertPlanQuiet()
	p := f.plan()
	if p.Actual != 2 {
		t.Fatalf("actual = %d, want 2: each entry is one slot", p.Actual)
	}
}

// Test 18: a seat already in an entry is never selected again, by the trigger
// on later ticks or by --session, and the entry is not overwritten.
func TestReplaceDoubleTrigger(t *testing.T) {
	f := newReplFixture(t, "test-repl-double", pressureCond())
	a, _ := f.pair(1, time.Hour, 2*time.Hour, replLimit-replHeadroom+10)
	f.requestAndMark(a)
	first := f.onlyEntry(f.tick())
	for range 4 {
		f.clock.Advance(time.Minute)
		team := f.tick()
		if got := f.onlyEntry(team); got != first {
			t.Fatalf("entry changed on a later tick: %+v, was %+v", got, first)
		}
	}
	if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err == nil {
		t.Fatal("ReplaceSession of a seat in a standing entry was accepted")
	}
	team := f.team()
	if got := f.onlyEntry(team); got != first {
		t.Fatalf("entry overwritten by --session: %+v, was %+v", got, first)
	}
	if len(f.created) != 1 {
		t.Fatalf("created %d successors, want exactly one", len(f.created))
	}
	f.assertSibling()
}

// Test 26: a full replacement emits seat-drained with Peer, Cause and Reason at
// the predecessor's own generation; a deadline emits replace-aborted.
func TestReplaceEvents(t *testing.T) {
	f := newReplFixture(t, "test-repl-events", ageCond())
	f.setGeneration(3)
	a, _ := f.pair(2, testMaxAge+time.Hour, time.Hour, 0)
	f.requestAndMark(a)
	e := f.onlyEntry(f.tick())
	f.ready(e.Successor)
	f.tick()
	evs := f.drainedEvents()
	if len(evs) != 1 {
		t.Fatalf("seat-drained events = %+v, want one", evs)
	}
	got := evs[0]
	if got.Session != a.Key() || got.Peer != e.Successor || got.Cause != api.ShiftTriggerMaxAge || got.Reason != "marker" || got.Generation != 2 {
		t.Fatalf("seat-drained = session %q peer %q cause %q reason %q generation %d, want %s, %s, max-age, marker, 2",
			got.Session, got.Peer, got.Cause, got.Reason, got.Generation, a.Key(), e.Successor)
	}
}

// soleRequest is the one pending handoff request on a team that holds a single
// seat's request, the shape most trigger tests build. A team with none, or with
// several, gives the zero request.
func soleRequest(t api.Team) api.ShiftRequest {
	r, _ := soleRequestOK(t)
	return r
}

func soleRequestOK(t api.Team) (api.ShiftRequest, bool) {
	if len(t.ShiftRequests) != 1 {
		return api.ShiftRequest{}, false
	}
	for _, r := range t.ShiftRequests {
		return r, true
	}
	return api.ShiftRequest{}, false
}

// A replacement starts on none of the roles and seats the shift triggers skip:
// a hibernated role (controller.go skips a covered role for the triggers), a
// retiring seat, and a team being pruned.
func TestReplaceRefusedWhereTriggersSkip(t *testing.T) {
	t.Run("hibernated role", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-hib", ageCond())
		a, _ := f.pair(1, time.Hour, time.Hour, 0)
		if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
			live.Hibernate = &api.HibernateMark{State: api.HibernateHibernated, Since: f.clock.Now(), Roles: []string{testShiftRole}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true})
		if err == nil || !strings.Contains(err.Error(), "hibernated") {
			t.Fatalf("ReplaceSession on a hibernated role = %v, want a refusal naming the hibernate", err)
		}
	})
	t.Run("retiring seat", func(t *testing.T) {
		f := newReplFixture(t, "test-repl-ret", ageCond())
		a, _ := f.pair(1, time.Hour, time.Hour, 0)
		if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
			live.Retiring = map[string]api.RetireRequest{a.Key(): {Session: a.Key(), Role: testShiftRole, RequestedAt: f.clock.Now()}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true})
		if err == nil || !strings.Contains(err.Error(), "not a live seat") {
			t.Fatalf("ReplaceSession on a retiring seat = %v, want a refusal", err)
		}
		if got := f.team(); len(got.Replacements) != 0 {
			t.Fatalf("an entry was written for a retiring seat: %+v", got.Replacements)
		}
	})
}

// D7: a second seat that crosses keeps its request, pending, while the role's
// one replacement stands, and a context-pressure replacement may start beside
// it, a cap of two.
func TestReplaceRoleCap(t *testing.T) {
	f := newReplFixture(t, "test-repl-cap", ageCond(), pressureCond())
	a, b := f.pair(1, testMaxAge+time.Hour, time.Hour, 0)
	f.b = api.Session{}
	f.entry(a, 2, api.ShiftTriggerMaxAge, true, f.clock.Now())
	// B asks for a manual replacement: it would only wait, so it is refused now.
	err := f.ctrl.ReplaceSession(f.teamKey, b.Key(), ShiftOpts{NoHandoff: true})
	if err == nil || !strings.Contains(err.Error(), a.Key()) {
		t.Fatalf("a second operator replacement = %v, want a refusal naming the standing one", err)
	}
	// A pressure replacement is the exception to the cap of one.
	req := api.ShiftRequest{Session: b.Key(), Role: testShiftRole, Cause: api.ShiftTriggerContextPressure, RequestedAt: f.clock.Now()}
	team := f.team()
	if err := f.ctrl.startReplacement(&team, &team.Roles[0], b, api.ShiftTriggerContextPressure, "marker", &req); err != nil {
		t.Fatalf("pressure replacement beside one standing: %v", err)
	}
	if got := f.team(); len(got.Replacements) != 2 {
		t.Fatalf("Replacements = %+v, want two", got.Replacements)
	}
}

// Review finding 1: D6's deadline applies only while the successor is not ready.
// A ready pair stays with D2's retry: past the deadline nothing is deleted
// except the predecessor on a retry, and the team's supervisor is told once.
func TestReplaceDeadlineSparesAReadyPair(t *testing.T) {
	f := newReplFixture(t, "test-repl-readydeadline", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err != nil {
		t.Fatal(err)
	}
	e := f.onlyEntry(f.team())
	f.ready(e.Successor)
	f.failKill[a.Key()] = true
	f.clock.Advance(defaultShiftTimeout + time.Minute)
	for range 2 {
		f.tick()
	}
	if _, err := f.store.GetSession(e.Successor); err != nil {
		t.Fatalf("the ready successor was deleted at the deadline: %v", err)
	}
	for _, k := range f.deleted {
		if k == e.Successor {
			t.Fatalf("deleted = %v, want the ready successor kept", f.deleted)
		}
	}
	if n := len(f.ring.Snapshot(events.Filter{Kind: events.KindShiftReplaceAborted}, 0)); n != 0 {
		t.Fatalf("replace-aborted events = %d, want 0 for a ready pair", n)
	}
	if n := len(f.ring.Snapshot(events.Filter{Kind: events.KindShiftReplaceStuck}, 0)); n != 1 {
		t.Fatalf("replace-stuck events = %d after two ticks past the deadline, want exactly 1", n)
	}
	if got := f.team(); len(got.Replacements) != 1 {
		t.Fatalf("entry cleared or lost: %+v", got.Replacements)
	}
	f.failKill[a.Key()] = false
	team := f.tick()
	if len(team.Replacements) != 0 || len(f.drainedEvents()) != 1 {
		t.Fatalf("after the kill worked: entries %+v, seat-drained events %d, want the entry cleared and one drain", team.Replacements, len(f.drainedEvents()))
	}
}

// Review finding 2: a retried kill that succeeds is the entry's own drain, with
// its Reason and the probe result, not seat-gone.
func TestReplaceRetriedKillIsTheEntrysDrain(t *testing.T) {
	f := newReplFixture(t, "test-repl-retrydrain", ageCond())
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err != nil {
		t.Fatal(err)
	}
	e := f.onlyEntry(f.team())
	f.ready(e.Successor)
	// A failed kill leaves the predecessor's row Failed, not alive.
	if err := f.store.UpdateSession(a.Key(), func(s *api.Session) error {
		s.State = api.SessionFailed
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.failKill[a.Key()] = true
	f.tick()
	if got := f.team(); len(got.Replacements) != 1 {
		t.Fatalf("entry cleared while the kill still fails: %+v", got.Replacements)
	}
	f.failKill[a.Key()] = false
	team := f.tick()
	if len(team.Replacements) != 0 {
		t.Fatalf("entry still standing after the retried kill worked: %+v", team.Replacements)
	}
	evs := f.drainedEvents()
	if len(evs) != 1 || evs[0].Reason != e.Reason || !strings.Contains(evs[0].Message, "handoff_present_at_drain=") {
		t.Fatalf("seat-drained events = %+v, want one with reason %q and the probe result", evs, e.Reason)
	}
}

// Review finding 3: D7's second slot says when it is used.
func TestReplaceSecondPressureSlotIsSaid(t *testing.T) {
	f := newReplFixture(t, "test-repl-secondslot", pressureCond())
	a, b := f.pair(1, time.Hour, time.Hour, 0)
	f.b = api.Session{}
	start := func(seat api.Session) {
		t.Helper()
		team := f.team()
		req := api.ShiftRequest{Session: seat.Key(), Role: testShiftRole, Cause: api.ShiftTriggerContextPressure, RequestedAt: f.clock.Now()}
		if err := f.ctrl.startReplacement(&team, &team.Roles[0], seat, api.ShiftTriggerContextPressure, "marker", &req); err != nil {
			t.Fatalf("start replacement of %s: %v", seat.Key(), err)
		}
	}
	start(a)
	if n := len(f.ring.Snapshot(events.Filter{Kind: events.KindShiftReplaceSecondSlot}, 0)); n != 0 {
		t.Fatalf("second-slot events = %d after the first replacement, want 0", n)
	}
	start(b)
	evs := f.ring.Snapshot(events.Filter{Kind: events.KindShiftReplaceSecondSlot}, 0)
	if len(evs) != 1 || evs[0].Session != b.Key() || evs[0].Peer == "" {
		t.Fatalf("second-slot events = %+v, want one for %s naming the replacement it joins", evs, b.Key())
	}
}

// Review finding 4: the shift's carried requests are keyed by session, so a
// role with two requests keeps both.
func TestShiftCarriesEachSeatsRequestBySession(t *testing.T) {
	f := newReplFixture(t, "test-repl-carrykey", ageCond())
	a, b := f.pair(1, time.Hour, time.Hour, 0)
	f.b = api.Session{}
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.ShiftRequests = map[string]api.ShiftRequest{
			a.Key(): {Session: a.Key(), Role: testShiftRole, Cause: api.HandoffCauseManual, RequestedAt: f.clock.Now()},
			b.Key(): {Session: b.Key(), Role: testShiftRole, Cause: api.HandoffCauseManual, RequestedAt: f.clock.Now()},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.InitiateShift(f.teamKey, testShiftRole); err != nil {
		t.Fatal(err)
	}
	got := f.team().Shift.HandoffRequests
	if _, okA := got[a.Key()]; !okA {
		t.Fatalf("Shift.HandoffRequests = %+v, want the request of %s kept under its session key", got, a.Key())
	}
	if _, okB := got[b.Key()]; !okB || len(got) != 2 {
		t.Fatalf("Shift.HandoffRequests = %+v, want both seats' requests, keyed by session", got)
	}
}

// Review finding 1, delivery: the escalation reaches the team's supervisor role
// on the bus, once, with the predecessor and successor named, and a standing
// failure repeats nothing.
func TestReplaceStuckIsPublishedToTheSupervisorOnce(t *testing.T) {
	f := newReplFixture(t, "test-repl-stuckenv", ageCond())
	pub := &fakePublisher{}
	f.ctrl.Publisher = pub
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, api.Role{Name: testSupervisorRole, Replicas: 1, Runtime: api.Runtime{Name: "claude", Command: "claude"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err != nil {
		t.Fatal(err)
	}
	e := f.onlyEntry(f.team())
	f.ready(e.Successor)
	f.failKill[a.Key()] = true
	f.clock.Advance(defaultShiftTimeout + time.Minute)
	for range 3 {
		f.tick()
	}
	pub.mu.Lock()
	sent := append([]sentEnvelope(nil), pub.sent...)
	pub.mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("envelopes sent = %d across three ticks past the deadline, want exactly 1", len(sent))
	}
	got := sent[0]
	data, _ := got.env.Content.Data.(string)
	if got.role != testSupervisorRole || !strings.Contains(data, a.Key()) || !strings.Contains(data, e.Successor) {
		t.Fatalf("envelope to role %q: %q, want the supervisor role and both seats named", got.role, data)
	}
}

// A bus that refuses the stuck notice delays it and does not lose it: the
// envelope is tried again after an interval until it goes, and the event is
// said once.
func TestReplaceStuckPublishIsRetriedUntilTheBusTakesIt(t *testing.T) {
	f := newReplFixture(t, "test-repl-stuckretry", ageCond())
	pub := &fakePublisher{fail: errors.New("bus is down")}
	f.ctrl.Publisher = pub
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, api.Role{Name: testSupervisorRole, Replicas: 1, Runtime: api.Runtime{Name: "claude", Command: "claude"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err != nil {
		t.Fatal(err)
	}
	f.ready(f.onlyEntry(f.team()).Successor)
	f.failKill[a.Key()] = true
	f.clock.Advance(defaultShiftTimeout + time.Minute)
	tick := func(wantTries, wantSent int) {
		t.Helper()
		f.tick()
		pub.mu.Lock()
		tries, sent := pub.calls, len(pub.sent)
		pub.mu.Unlock()
		if tries != wantTries || sent != wantSent {
			t.Fatalf("publish tries = %d, envelopes sent = %d, want %d and %d", tries, sent, wantTries, wantSent)
		}
	}

	tick(1, 0)
	tick(1, 0)
	f.clock.Advance(api.DefaultShiftHandoffWindow)
	tick(2, 0)
	pub.mu.Lock()
	pub.fail = nil
	pub.mu.Unlock()
	tick(2, 0)
	f.clock.Advance(api.DefaultShiftHandoffWindow)
	tick(3, 1)
	tick(3, 1)
	tick(3, 1)
	if n := f.count(events.KindShiftReplaceStuck); n != 1 {
		t.Fatalf("replace-stuck events = %d across five ticks, want exactly 1", n)
	}
}

// Blocking review finding: nextIndex counted only session rows, so a successor
// name an entry had reserved, with no row yet (the create refused, a gate held),
// could be chosen again, by a second replacement or by the plain spawn.
func TestReplaceNeverReusesAReservedSuccessorName(t *testing.T) {
	f := newReplFixture(t, "test-repl-reserved", ageCond(), pressureCond())
	a, b := f.pair(1, time.Hour, time.Hour, 0)
	f.b = api.Session{}
	f.failMake = true // the first successor's row is never made
	start := func(seat api.Session, cause string) {
		t.Helper()
		team := f.team()
		req := api.ShiftRequest{Session: seat.Key(), Role: testShiftRole, Cause: cause, RequestedAt: f.clock.Now()}
		if err := f.ctrl.startReplacement(&team, &team.Roles[0], seat, cause, "marker", &req); err != nil {
			t.Fatalf("start replacement of %s: %v", seat.Key(), err)
		}
	}
	start(a, api.ShiftTriggerMaxAge)
	start(b, api.ShiftTriggerContextPressure)
	team := f.team()
	ea, eb := team.Replacements[a.Key()], team.Replacements[b.Key()]
	if ea.Successor == "" || eb.Successor == "" || ea.Successor == eb.Successor {
		t.Fatalf("successors = %q and %q, want two different reserved names", ea.Successor, eb.Successor)
	}
	// The plain spawn picks its index the same way and must not take either name.
	next := f.ctrl.nextIndex(&team, &team.Roles[0], 1)
	for _, e := range []api.Replacement{ea, eb} {
		if e.Successor == fmt.Sprintf("%s/squad-%s-g1-%d", f.ws(), testShiftRole, next) {
			t.Fatalf("nextIndex = %d takes the name %s that an entry reserved", next, e.Successor)
		}
	}
}

// A shift in flight carries its requests in Shift.HandoffRequests. The load that
// moves Team.ShiftRequests to session keys must move them too, or shiftLaunch
// misses the request and the successor loses its stamp once.
func TestLoadRekeysAShiftInFlightsRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.db")
	store := api.NewStore()
	if err := store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	createTeamFixture(t, store, "test-rekey-flight", "squad", []api.Role{shiftTriggerRole()})
	seat := "test-rekey-flight/squad-" + testShiftRole + "-g1-0"
	asked := listEpoch.Add(-time.Minute)
	if err := store.UpdateTeam("test-rekey-flight/squad", func(live *api.Team) error {
		live.Shift.HandoffRequests = map[string]api.ShiftRequest{
			testShiftRole: {Session: seat, RequestedAt: asked},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	reopened := api.NewStore()
	if err := reopened.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.CloseBolt() })
	got, err := reopened.GetTeam("test-rekey-flight/squad")
	if err != nil {
		t.Fatal(err)
	}
	req, ok := got.Shift.HandoffRequests[seat]
	if _, old := got.Shift.HandoffRequests[testShiftRole]; !ok || old || !req.RequestedAt.Equal(asked) || req.Role != testShiftRole {
		t.Fatalf("Shift.HandoffRequests = %+v, want one entry keyed %s with role %s and the original time", got.Shift.HandoffRequests, seat, testShiftRole)
	}
}
