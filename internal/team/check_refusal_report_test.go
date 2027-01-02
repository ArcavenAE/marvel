package team

// A check that refuses a role's start is told to the team's supervisor, once for
// each cause and team, and a shift learns of it before it touches a running
// session. These run the real session manager on a definitions library.

import (
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

const checkMarker = "marker-7f3a9c"

// newCheckFixture is a controller over the real session manager, with no team.
func newCheckFixture(t *testing.T, pub *fakePublisher) *restartFixture {
	t.Helper()
	f := &restartFixture{
		t: t, store: api.NewStore(), host: newRestartHost(t),
		driver: &refusingDriver{Driver: fake.New()}, ring: events.NewRing(0),
	}
	mgr := session.NewManager(f.store, f.driver)
	mgr.ProjectionDir = t.TempDir()
	if err := os.Chmod(mgr.ProjectionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.Libraries = f.host
	mgr.Events = f.ring
	f.ctrl = NewController(f.store, mgr)
	f.ctrl.Events = f.ring
	if pub != nil {
		f.ctrl.Publisher = pub
	}
	return f
}

// addTeam stores a team in its own workspace, with a supervisor role beside
// the given ones.
func (f *restartFixture) addTeam(ws string, roles ...api.Role) string {
	f.t.Helper()
	createTeamFixture(f.t, f.store, ws, "squad", append(roles, supervisorRole()))
	key := ws + "/squad"
	if err := f.store.UpdateTeam(key, func(tm *api.Team) error { tm.Company = "acme-roles"; return nil }); err != nil {
		f.t.Fatal(err)
	}
	return key
}

func definitionRole(name string, replicas int) api.Role {
	return api.Role{
		Name: name, Replicas: replicas, Definition: "role/builder",
		RestartPolicy: api.RestartAlways,
		Runtime:       api.Runtime{Name: "claude", Command: "claude", Args: []string{checkMarker}},
	}
}

// refuseAll takes the library off the host's accepted list, so every
// definition role is refused for that one cause.
func (f *restartFixture) refuseAll() { f.host.set(func() { f.host.accepted = nil }) }

// reports is the text of each message sent to ws's supervisor role, one for
// each dedupe id.
func reports(pub *fakePublisher, ws string) []string {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, s := range pub.sent {
		if s.ws != ws || s.team != "squad" || s.role != testSupervisorRole || seen[s.msgID] {
			continue
		}
		seen[s.msgID] = true
		text, _ := s.env.Content.Data.(string)
		out = append(out, text)
	}
	return out
}

// sends is the raw number of publishes, repeats of one id included.
func sends(pub *fakePublisher) int {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	return len(pub.sent)
}

func (f *restartFixture) refusalEvents() int {
	return len(f.ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 100))
}

func TestThreeSeatsBlockedByOneCauseSendOneMessage(t *testing.T) {
	pub := &fakePublisher{}
	f := newCheckFixture(t, pub)
	f.refuseAll()
	f.addTeam("check-one", definitionRole("builder", 3))
	f.passes(30)
	if f.refusalEvents() == 0 {
		t.Fatal("control: no refusal event")
	}
	if got := reports(pub, "check-one"); len(got) != 1 {
		t.Errorf("messages to the supervisor = %d, want 1: %q", len(got), got)
	}
	if n := sends(pub); n != 1 {
		t.Errorf("sends over 30 passes = %d, want 1", n)
	}
}

func TestTwoCausesSendTwoMessages(t *testing.T) {
	pub := &fakePublisher{}
	f := newCheckFixture(t, pub)
	unknown := definitionRole("builder", 1)
	unknown.Definition = "role/nobody"
	wrongRuntime := definitionRole("tester", 1)
	wrongRuntime.Runtime = api.Runtime{Name: "codex", Command: "codex"}
	f.addTeam("check-two", unknown, wrongRuntime)
	f.passes(30)
	causes := map[string]bool{}
	for _, ev := range f.ring.Snapshot(events.Filter{Kind: events.KindSessionPlacementRefused}, 100) {
		causes[ev.Message] = true
	}
	if len(causes) != 2 {
		t.Fatalf("control: distinct refusals = %d, want 2: %v", len(causes), causes)
	}
	if got := reports(pub, "check-two"); len(got) != 2 {
		t.Errorf("messages to the supervisor = %d, want 2: %q", len(got), got)
	}
}

func TestTwoTeamsBlockedByOneCauseGetOneMessageEach(t *testing.T) {
	pub := &fakePublisher{}
	f := newCheckFixture(t, pub)
	f.refuseAll()
	for _, ws := range []string{"check-a", "check-b"} {
		f.addTeam(ws, definitionRole("builder", 2))
	}
	f.passes(30)
	for _, ws := range []string{"check-a", "check-b"} {
		if got := reports(pub, ws); len(got) != 1 {
			t.Errorf("messages to the supervisor of %s = %d, want 1: %q", ws, len(got), got)
		}
	}
}

func TestTheRefusalMessageNamesTheCommandAndHoldsNoMarker(t *testing.T) {
	pub := &fakePublisher{}
	f := newCheckFixture(t, pub)
	f.refuseAll()
	f.addTeam("check-text", definitionRole("builder", 1))
	f.passes(30)
	got := reports(pub, "check-text")
	if len(got) != 1 {
		t.Fatalf("messages to the supervisor = %d, want 1: %q", len(got), got)
	}
	if want := "marvel reset-health check-text/squad --role builder"; !strings.Contains(got[0], want) {
		t.Errorf("message %q does not name %q", got[0], want)
	}
	if strings.Contains(got[0], checkMarker) {
		t.Errorf("message %q holds the marker", got[0])
	}
}

// shiftWithARefusedSecondRole starts a builder and a tester, then changes the
// tester so that its check refuses it, and shifts the team.
func shiftWithARefusedSecondRole(t *testing.T, ws string, pub *fakePublisher) (f *restartFixture, key string, builder, tester api.Session) {
	t.Helper()
	f = newCheckFixture(t, pub)
	key = f.addTeam(ws, definitionRole("builder", 1), definitionRole("tester", 1))
	seat := func(role string) []api.Session { return f.store.ListSessionsByTeamRole(ws, "squad", role) }
	if !f.passUntil(func() bool {
		for _, role := range []string{"builder", "tester"} {
			if rows := seat(role); len(rows) != 1 || rows[0].State != api.SessionRunning {
				return false
			}
		}
		return true
	}) {
		t.Fatal("control: the two roles did not start")
	}
	builder, tester = seat("builder")[0], seat("tester")[0]
	if err := f.store.UpdateTeam(key, func(tm *api.Team) error {
		for i := range tm.Roles {
			if tm.Roles[i].Name == "tester" {
				tm.Roles[i].Definition = "role/nobody"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.InitiateShift(key, ""); err != nil {
		t.Fatal(err)
	}
	return f, key, builder, tester
}

// ended runs passes until the shift is over.
func (f *restartFixture) ended(key string) bool {
	return f.passUntil(func() bool {
		f.beat()
		tm, err := f.store.GetTeam(key)
		return err == nil && tm.Shift.Phase == api.ShiftNone
	})
}

// keptTester asserts the refused role still has its old seat, running, and the
// other role was shifted.
func (f *restartFixture) keptTester(ws string, builder, tester api.Session) {
	f.t.Helper()
	rows := f.store.ListSessionsByTeamRole(ws, "squad", "tester")
	if len(rows) != 1 || rows[0].Key() != tester.Key() || rows[0].State != api.SessionRunning {
		f.t.Errorf("tester seats = %v, want the old seat %s running", keysOf(rows), tester.Key())
	}
	if _, err := f.store.GetSession(builder.Key()); err == nil {
		f.t.Errorf("the old builder %s still stands", builder.Key())
	}
}

func TestAShiftGoesOnWithoutARefusedRole(t *testing.T) {
	pub := &fakePublisher{}
	f, key, builder, tester := shiftWithARefusedSecondRole(t, "check-shift", pub)
	if !f.ended(key) {
		t.Fatal("the shift did not end without the refused role")
	}
	f.keptTester("check-shift", builder, tester)
	if got := reports(pub, "check-shift"); len(got) != 1 || !strings.Contains(got[0], "tester") {
		t.Errorf("messages to the supervisor = %q, want one naming tester", got)
	}
}

func TestAShiftReportsARefusedRoleBeforeItEndsASession(t *testing.T) {
	pub := &fakePublisher{}
	f, _, builder, _ := shiftWithARefusedSecondRole(t, "check-first", pub)
	if !f.passUntil(func() bool {
		f.beat()
		_, err := f.store.GetSession(builder.Key())
		return err != nil
	}) {
		t.Fatal("control: the shift never drained the builder")
	}
	if got := reports(pub, "check-first"); len(got) != 1 {
		t.Errorf("when the builder was drained the supervisor had %d messages, want 1 for tester: %q", len(got), got)
	}
}

func TestAShiftWithNoBusGoesOnAndRaisesTheEvent(t *testing.T) {
	f, key, builder, tester := shiftWithARefusedSecondRole(t, "check-nobus", nil)
	if !f.ended(key) {
		t.Fatal("the shift did not end without the refused role")
	}
	f.keptTester("check-nobus", builder, tester)
	if f.refusalEvents() == 0 {
		t.Error("no event says the role was refused")
	}
}

// gatedHost holds every library check until its gate is closed.
type gatedHost struct {
	*restartHost
	gate chan struct{}
}

func (h gatedHost) Accepted() ([]config.AcceptedLibrary, error) {
	<-h.gate
	return h.restartHost.Accepted()
}

func TestACauseThatEndsAndComesBackIsToldAgain(t *testing.T) {
	pub := &fakePublisher{}
	f := newCheckFixture(t, pub)
	accepted := f.host.accepted
	f.refuseAll()
	f.addTeam("check-again", definitionRole("builder", 1))
	f.passes(15)
	f.host.set(func() { f.host.accepted = accepted })
	if _, err := f.ctrl.sessMgr.ReleaseLibraryHold("check-again", "squad", "builder"); err != nil {
		t.Fatal(err)
	}
	seats := func() []api.Session { return f.store.ListSessionsByTeamRole("check-again", "squad", "builder") }
	if !f.passUntil(func() bool { return len(seats()) == 1 }) {
		t.Fatal("control: the role did not start once released")
	}
	f.refuseAll()
	if err := f.ctrl.sessMgr.Delete(seats()[0].Key()); err != nil {
		t.Fatal(err)
	}
	f.passes(15)
	if got := reports(pub, "check-again"); len(got) != 2 || sends(pub) != 2 {
		t.Errorf("messages = %d, sends = %d, want 2 and 2: %q", len(got), sends(pub), got)
	}
}

// startedRoles is a team of definition roles, each with its seats running.
func startedRoles(t *testing.T, ws string, pub *fakePublisher, roles ...api.Role) (*restartFixture, string) {
	t.Helper()
	f := newCheckFixture(t, pub)
	key := f.addTeam(ws, roles...)
	if !f.passUntil(func() bool {
		for _, r := range roles {
			rows := f.store.ListSessionsByTeamRole(ws, "squad", r.Name)
			if len(rows) != r.Replicas {
				return false
			}
			for _, row := range rows {
				if row.State != api.SessionRunning {
					return false
				}
			}
		}
		return true
	}) {
		t.Fatal("control: the roles did not start")
	}
	return f, key
}

func (f *restartFixture) keys(ws string) []string {
	var out []string
	for _, role := range []string{"builder", "tester"} {
		out = append(out, keysOf(f.store.ListSessionsByTeamRole(ws, "squad", role))...)
	}
	slices.Sort(out)
	return out
}

func TestAShiftWithEveryRoleRefusedTouchesNothing(t *testing.T) {
	f := newCheckFixture(t, &fakePublisher{})
	// No supervisor role here: it names no definition and would be shifted.
	createTeamFixture(t, f.store, "check-all", "squad", []api.Role{definitionRole("builder", 1), definitionRole("tester", 1)})
	key := "check-all/squad"
	if err := f.store.UpdateTeam(key, func(tm *api.Team) error { tm.Company = "acme-roles"; return nil }); err != nil {
		t.Fatal(err)
	}
	if !f.passUntil(func() bool {
		keys := f.keys("check-all")
		return len(keys) == 2
	}) {
		t.Fatal("control: the two roles did not start")
	}
	f.passes(3)
	before := f.keys("check-all")
	old, err := f.store.GetTeam(key)
	if err != nil {
		t.Fatal(err)
	}
	f.refuseAll()
	if err := f.ctrl.InitiateShift(key, ""); err != nil {
		t.Fatal(err)
	}
	if !f.ended(key) {
		t.Fatal("the shift did not end")
	}
	tm, err := f.store.GetTeam(key)
	if err != nil {
		t.Fatal(err)
	}
	if tm.Generation != old.Generation {
		t.Errorf("generation = %d, want %d", tm.Generation, old.Generation)
	}
	if got := f.keys("check-all"); !slices.Equal(got, before) {
		t.Errorf("seats = %v, want %v", got, before)
	}
}

func TestARefusedRolesSeatStandsAfterTheShift(t *testing.T) {
	f, key, _, tester := shiftWithARefusedSecondRole(t, "check-after", &fakePublisher{})
	if !f.ended(key) {
		t.Fatal("the shift did not end without the refused role")
	}
	f.passes(30)
	rows := f.store.ListSessionsByTeamRole("check-after", "squad", "tester")
	if len(rows) != 1 || rows[0].Key() != tester.Key() || rows[0].State != api.SessionRunning {
		t.Errorf("tester seats = %v, want %s alone", keysOf(rows), tester.Key())
	}
}

func TestASlowCheckIsWaitedForOutsideTheShiftTimeout(t *testing.T) {
	pub := &fakePublisher{}
	f, key := startedRoles(t, "check-slow", pub, definitionRole("builder", 1))
	old := f.keys("check-slow")
	gate := make(chan struct{})
	f.ctrl.sessMgr.Libraries = gatedHost{f.host, gate}
	if err := f.ctrl.InitiateShift(key, ""); err != nil {
		t.Fatal(err)
	}
	f.passes(2)
	f.ctrl.now = func() time.Time { return time.Now().UTC().Add(24 * time.Hour) }
	f.passes(3)
	if tm, err := f.store.GetTeam(key); err != nil || tm.Shift.Phase == api.ShiftNone {
		t.Errorf("the shift ended while its check ran (%v)", err)
	}
	if n := sends(pub); n != 0 {
		t.Errorf("sends while the check ran = %d, want 0", n)
	}
	f.ctrl.now = nil
	close(gate)
	if !f.ended(key) || slices.Equal(f.keys("check-slow"), old) {
		t.Errorf("seats = %v, want the role shifted", f.keys("check-slow"))
	}
}

func TestARoleRefusedAtItsLaunchKeepsItsOldSeats(t *testing.T) {
	f, key := startedRoles(t, "check-launch", &fakePublisher{}, definitionRole("builder", 2))
	old := f.keys("check-launch")
	var made atomic.Int32
	f.driver.onPane = func() {
		made.Add(1)
		f.refuseAll()
	}
	if err := f.ctrl.InitiateShift(key, "builder"); err != nil {
		t.Fatal(err)
	}
	if !f.ended(key) {
		t.Fatalf("the shift did not end; seats %v", f.keys("check-launch"))
	}
	if made.Load() != 1 {
		t.Fatalf("control: successors made = %d, want 1", made.Load())
	}
	if n := f.said(events.KindShiftCompleted, "no role is left"); n != 1 {
		t.Errorf("ending events = %d, want 1", n)
	}
	if n := f.said(events.KindSessionPlacementRefused, "shift leaves out role builder"); n != 1 {
		t.Errorf("left-out events = %d, want 1", n)
	}
	if got := f.keys("check-launch"); !slices.Equal(got, old) {
		t.Errorf("seats = %v, want the old seats %v", got, old)
	}
}

func TestAnAutomaticTriggerDoesNotAskARefusedRoleAgain(t *testing.T) {
	f, key, builder, tester := shiftWithARefusedSecondRole(t, "check-trigger", &fakePublisher{})
	if !f.ended(key) {
		t.Fatal("the shift did not end without the refused role")
	}
	policy := maxAgeRole(t.TempDir()).Shift
	if err := f.store.UpdateTeam(key, func(tm *api.Team) error {
		for i := range tm.Roles {
			if tm.Roles[i].Name != testSupervisorRole {
				tm.Roles[i].Shift = policy
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.ctrl.now = func() time.Time { return time.Now().UTC().Add(240 * time.Hour) }
	f.passes(30)
	tm, err := f.store.GetTeam(key)
	if err != nil {
		t.Fatal(err)
	}
	var others int
	for seat := range tm.ShiftRequests {
		if seat == tester.Key() {
			t.Errorf("the refused role's seat %s was asked again", seat)
		} else if seat != builder.Key() {
			others++
		}
	}
	if others == 0 {
		t.Errorf("control: no other seat was asked: %v", tm.ShiftRequests)
	}
}

func TestARestartWhileCheckingStillLeavesTheRefusedRole(t *testing.T) {
	f, key := startedRoles(t, "check-restart", &fakePublisher{}, definitionRole("builder", 1), definitionRole("tester", 1))
	builder := f.store.ListSessionsByTeamRole("check-restart", "squad", "builder")[0]
	tester := f.store.ListSessionsByTeamRole("check-restart", "squad", "tester")[0]
	if err := f.store.UpdateTeam(key, func(tm *api.Team) error {
		for i := range tm.Roles {
			if tm.Roles[i].Name == "tester" {
				tm.Roles[i].Definition = "role/nobody"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	f.ctrl.sessMgr.Libraries = gatedHost{f.host, gate}
	if err := f.ctrl.InitiateShift(key, ""); err != nil {
		t.Fatal(err)
	}
	f.passes(2)
	mgr := session.NewManager(f.store, f.driver)
	mgr.ProjectionDir = f.ctrl.sessMgr.ProjectionDir
	mgr.Libraries = f.host
	mgr.Events = f.ring
	f.ctrl = NewController(f.store, mgr)
	f.ctrl.Events = f.ring
	defer close(gate)
	if !f.ended(key) {
		t.Fatal("the shift did not end after the restart")
	}
	f.keptTester("check-restart", builder, tester)
}

// said counts the warning events of kind whose message holds text.
func (f *restartFixture) said(kind events.Kind, text string) int {
	n := 0
	for _, ev := range f.ring.Snapshot(events.Filter{Kind: kind}, 200) {
		if ev.Severity == events.SeverityWarning && strings.Contains(ev.Message, text) {
			n++
		}
	}
	return n
}

// A role already held raises no new refusal, so each shift that leaves it out
// has to say so itself.
func TestEveryShiftSaysWhichRoleItLeftOut(t *testing.T) {
	pub := &fakePublisher{}
	f, key, _, _ := shiftWithARefusedSecondRole(t, "check-says", pub)
	for shift := 1; shift <= 2; shift++ {
		if shift > 1 {
			if err := f.ctrl.InitiateShift(key, ""); err != nil {
				t.Fatal(err)
			}
		}
		if !f.ended(key) {
			t.Fatalf("shift %d did not end", shift)
		}
		if n := f.said(events.KindSessionPlacementRefused, "shift leaves out role tester: "); n != shift {
			t.Errorf("after shift %d, left-out events = %d, want %d", shift, n, shift)
		}
	}
	if n := sends(pub); n != 1 {
		t.Errorf("sends = %d, want 1", n)
	}
}

// A handoff already asked for moves on while the refusal stands; only a new
// automatic ask is withheld.
func TestAStandingRequestMovesOnWhileTheRefusalStands(t *testing.T) {
	f, key, _, tester := shiftWithARefusedSecondRole(t, "check-standing", &fakePublisher{})
	if !f.ended(key) {
		t.Fatal("the shift did not end without the refused role")
	}
	policy := maxAgeRole(t.TempDir()).Shift
	if err := f.store.UpdateTeam(key, func(tm *api.Team) error {
		for i := range tm.Roles {
			if tm.Roles[i].Name == "tester" {
				tm.Roles[i].Shift = policy
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.ctrl.InitiateShiftOpts(key, "tester", ShiftOpts{}); err != nil {
		t.Fatal(err)
	}
	if tm, err := f.store.GetTeam(key); err != nil || tm.ShiftRequests[tester.Key()].Role != "tester" {
		t.Fatalf("control: no standing request for %s (%v): %v", tester.Key(), err, tm.ShiftRequests)
	}
	started := len(f.ring.Snapshot(events.Filter{Kind: events.KindShiftStarted}, 200))
	f.ctrl.now = func() time.Time { return time.Now().UTC().Add(240 * time.Hour) }
	for range 5 {
		f.passes(2)
		f.ctrl.handoffProbes.wait()
	}
	if n := len(f.ring.Snapshot(events.Filter{Kind: events.KindShiftHandoffMissing}, 200)); n == 0 {
		t.Error("the standing request never moved: no handoff-missing event")
	}
	f.passes(20)
	if n := len(f.ring.Snapshot(events.Filter{Kind: events.KindShiftStarted}, 200)); n != started {
		t.Errorf("shifts started since = %d, want 0", n-started)
	}
}
