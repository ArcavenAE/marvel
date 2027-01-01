package team

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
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
