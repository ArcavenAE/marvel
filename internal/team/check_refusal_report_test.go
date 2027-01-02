package team

// A check that refuses a role's start is told to the team's supervisor, once for
// each cause and team, and a shift learns of it before it touches a running
// session. These run the real session manager on a definitions library.

import (
	"os"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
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
