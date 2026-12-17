package team

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

func stuckSupRole(replicas int) api.Role {
	return api.Role{Name: testSupervisorRole, Replicas: replicas, Runtime: api.Runtime{Name: "claude", Command: "claude"}}
}

func (f *replFixture) addRole(r api.Role) {
	f.t.Helper()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, r)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// makeStuck leaves a ready pair whose predecessor will not die, past the shift
// timeout.
func (f *replFixture) makeStuck() api.Session {
	f.t.Helper()
	a, _ := f.pair(1, time.Hour, time.Hour, 0)
	f.b = api.Session{}
	if err := f.ctrl.ReplaceSession(f.teamKey, a.Key(), ShiftOpts{NoHandoff: true}); err != nil {
		f.t.Fatal(err)
	}
	f.ready(f.onlyEntry(f.team()).Successor)
	f.failKill[a.Key()] = true
	return a
}

// also is a second team on f's store and controller.
func (f *replFixture) also(ws string) *replFixture {
	f.t.Helper()
	role := maxAgeRole(f.dir)
	role.Replicas = 2
	createTeamFixture(f.t, f.store, ws, "squad", []api.Role{role, stuckSupRole(1)})
	g := *f.listFixture
	g.teamKey = ws + "/squad"
	return &replFixture{listFixture: &g, dir: f.dir, failKill: f.failKill}
}

// passOf is one reconcile pass over the replacements of the given teams.
func passOf(fs ...*replFixture) {
	for _, f := range fs {
		team := f.team()
		f.ctrl.advanceReplacements(&team)
	}
	fs[0].ctrl.publishStuckNotices()
}

func tries(p *fakePublisher) (int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls, len(p.sent) + len(p.extra)
}

func wantTries(t *testing.T, p *fakePublisher, calls, sent int) {
	t.Helper()
	if c, s := tries(p); c != calls || s != sent {
		t.Fatalf("publish attempts = %d, envelopes sent = %d, want %d and %d", c, s, calls, sent)
	}
}

// The publish runs under the controller lock, so a pass makes at most one
// attempt, however many pairs are stuck, and every pair gets its turn.
func TestReplaceStuckPublishIsBoundedPerPassAndTakesTurns(t *testing.T) {
	f := newReplFixture(t, "test-stuck-turns-a", ageCond())
	f.addRole(stuckSupRole(1))
	pub := &fakePublisher{fail: errors.New("bus is down")}
	f.ctrl.Publisher = pub
	all := []*replFixture{f, f.also("test-stuck-turns-b"), f.also("test-stuck-turns-c")}
	var preds []string
	for _, g := range all {
		g.ctrl.seats = f.ctrl.seats
		a := g.makeStuck()
		preds = append(preds, a.Key())
	}
	f.clock.Advance(defaultShiftTimeout + time.Minute)

	for i, want := range []int{1, 2, 3, 3, 3} {
		passOf(all...)
		if c, _ := tries(pub); c != want {
			t.Fatalf("attempts after pass %d = %d, want %d", i+1, c, want)
		}
	}
	pub.mu.Lock()
	pub.fail = nil
	pub.mu.Unlock()
	f.clock.Advance(api.DefaultShiftHandoffWindow)
	for i := range 3 {
		passOf(all...)
		if _, s := tries(pub); s != i+1 {
			t.Fatalf("envelopes after retry pass %d = %d, want %d", i+1, s, i+1)
		}
	}
	pub.mu.Lock()
	defer pub.mu.Unlock()
	var told []string
	for _, e := range pub.sent {
		told = append(told, e.team+" "+e.ws)
	}
	slices.Sort(told)
	if len(slices.Compact(told)) != len(preds) {
		t.Fatalf("teams told = %v, want each of %d once", told, len(preds))
	}
}

// A failed send waits for the interval, or for the bus to report ready.
func TestReplaceStuckFailedPublishWaitsForTheIntervalOrTheGate(t *testing.T) {
	f := newReplFixture(t, "test-stuck-gate", ageCond())
	f.addRole(stuckSupRole(1))
	pub := &fakePublisher{fail: errors.New("bus is down")}
	f.ctrl.Publisher = pub
	ready := false
	f.makeStuck()
	// Set after the replacement starts: a bus that is not ready holds that too.
	f.ctrl.BusGate = func() (bool, string) { return ready, "" }
	f.clock.Advance(defaultShiftTimeout + time.Minute)

	passOf(f)
	wantTries(t, pub, 1, 0)
	f.clock.Advance(time.Second)
	passOf(f)
	wantTries(t, pub, 1, 0)
	f.clock.Advance(api.DefaultShiftHandoffWindow)
	passOf(f)
	wantTries(t, pub, 2, 0)
	ready = true
	f.clock.Advance(time.Second)
	passOf(f)
	wantTries(t, pub, 3, 0)
	passOf(f)
	wantTries(t, pub, 3, 0)
}

// With no supervisor role the director is told, and a supervisor role added
// while the pair is still stuck is told once.
func TestReplaceStuckTellsASupervisorRoleAddedLater(t *testing.T) {
	f := newReplFixture(t, "test-stuck-later", ageCond())
	pub := &fakePublisher{}
	f.ctrl.Publisher = pub
	f.ctrl.LeafUp = func() bool { return true }
	f.makeStuck()
	f.clock.Advance(defaultShiftTimeout + time.Minute)
	for range 3 {
		passOf(f)
	}
	if n := len(pub.director()); n != 1 {
		t.Fatalf("director envelopes with no supervisor role = %d, want 1", n)
	}
	wantTries(t, pub, 1, 1)
	f.addRole(stuckSupRole(1))
	for range 3 {
		passOf(f)
	}
	wantTries(t, pub, 2, 2)
	if len(pub.delivered()) == 0 || pub.sent[0].role != testSupervisorRole {
		t.Fatalf("role envelopes = %+v, want one to the supervisor role", pub.sent)
	}
	if n := f.count(events.KindShiftReplaceStuck); n != 1 {
		t.Fatalf("replace-stuck events = %d, want 1", n)
	}
}

// stuckSupervisor leaves a supervisor seat's replacement stuck, with a second
// supervisor seat, a supervisor in another team of the workspace and the leaf
// up.
func stuckSupervisor(t *testing.T, ws string) (*replFixture, *fakePublisher) {
	t.Helper()
	f := newReplFixture(t, ws, ageCond())
	f.addRole(stuckSupRole(2))
	pub := &fakePublisher{}
	f.ctrl.Publisher = pub
	f.ctrl.LeafUp = func() bool { return true }
	seat := func(team, name string) api.Session {
		s := api.Session{
			Name: name, Workspace: ws, Team: team, Role: testSupervisorRole,
			Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Hour),
		}
		seedSession(t, f.store, s)
		return s
	}
	pred := seat("squad", "squad-supervisor-g1-0")
	seat("squad", "squad-supervisor-g1-1")
	succ := seat("squad", "squad-supervisor-g1-2")
	if err := f.store.CreateTeam(&api.Team{Name: "peer", Workspace: ws, Roles: []api.Role{stuckSupRole(1)}, CreatedAt: f.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	seat("peer", "peer-supervisor-g1-0")
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Replacements = map[string]api.Replacement{pred.Key(): {
			Predecessor: pred.Key(), Successor: succ.Key(), Cause: api.ShiftTriggerMaxAge,
			Reason: "marker", Role: testSupervisorRole, StartedAt: f.clock.Now(),
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.failKill[pred.Key()] = true
	f.clock.Advance(defaultShiftTimeout + time.Minute)
	return f, pub
}

// A stuck supervisor seat is never told of itself: the other supervisors and
// the director are.
func TestReplaceStuckSupervisorSeatTellsTheOthers(t *testing.T) {
	f, pub := stuckSupervisor(t, "test-stuck-sup")
	for range 8 {
		passOf(f)
	}
	var seats []string
	for _, e := range pub.seats() {
		seats = append(seats, e.role) // the fake records a seat's agent id here
		if want := "agent://squad/" + e.role; e.env.Recipient.Address != want {
			t.Errorf("envelope to %s is addressed %q, want %q", e.role, e.env.Recipient.Address, want)
		}
	}
	slices.Sort(seats)
	if want := []string{"squad-supervisor-g1-1", "squad-supervisor-g1-2"}; !slices.Equal(seats, want) {
		t.Fatalf("seats told = %v, want %v", seats, want)
	}
	if len(pub.sent) != 1 || pub.sent[0].team != "peer" || len(pub.director()) != 1 {
		t.Fatalf("role envelopes = %+v, director = %d, want one to team peer and one to the director", pub.sent, len(pub.director()))
	}
	wantTries(t, pub, 4, 4)
}

// One recipient failing neither resends to those that took it nor drops it.
func TestReplaceStuckRetriesOnlyTheRecipientThatFailed(t *testing.T) {
	f, pub := stuckSupervisor(t, "test-stuck-leg")
	pub.failTo = map[string]error{"director:": errors.New("leaf is slow")}
	for range 8 {
		passOf(f)
	}
	wantTries(t, pub, 4, 3)
	pub.mu.Lock()
	pub.failTo = nil
	pub.mu.Unlock()
	f.clock.Advance(api.DefaultShiftHandoffWindow)
	for range 8 {
		passOf(f)
	}
	wantTries(t, pub, 5, 4)
	if n := len(pub.director()); n != 1 {
		t.Fatalf("director envelopes = %d, want 1", n)
	}
}

// The pass itself sends what it queued.
func TestReplaceStuckIsSentByTheReconcilePass(t *testing.T) {
	f := newReplFixture(t, "test-stuck-pass", ageCond())
	f.addRole(stuckSupRole(1))
	pub := &fakePublisher{}
	f.ctrl.Publisher = pub
	f.makeStuck()
	f.clock.Advance(defaultShiftTimeout + time.Minute)

	f.ctrl.ReconcileOnce()

	if _, sent := tries(pub); sent != 1 {
		t.Fatalf("envelopes after one reconcile pass = %d, want 1", sent)
	}
}
