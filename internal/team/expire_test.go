package team

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/tmux/tmuxtest/fake"
)

const (
	expireWS  = "test-expire"
	expireKey = expireWS + "/squad"
	day       = 24 * time.Hour
)

type expireFixture struct {
	t      *testing.T
	store  *api.Store
	ctrl   *Controller
	ring   *events.Ring
	clock  *testClock
	driver *fake.Driver
}

func expireRole(name string, replicas int, mode api.RuntimeMode) api.Role {
	return api.Role{
		Name: name, Replicas: replicas,
		Runtime: api.Runtime{Name: "sleep", Command: "sleep", Args: []string{"300"}, Mode: mode},
	}
}

func newExpireFixture(t *testing.T, roles ...api.Role) *expireFixture {
	t.Helper()
	f := &expireFixture{
		t: t, store: api.NewStore(), ring: events.NewRing(0),
		clock: newTestClock(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)),
	}
	f.driver = fake.New()
	mgr := session.NewManager(f.store, f.driver)
	f.ctrl = NewController(f.store, mgr)
	f.ctrl.Events = f.ring
	f.ctrl.now = f.clock.Now
	createTeamFixture(t, f.store, expireWS, "squad", roles)
	return f
}

// row records a session of role in the given state and returns its key.
func (f *expireFixture) row(name string, role api.Role, state api.SessionState) string {
	f.t.Helper()
	s := &api.Session{
		Name: name, Workspace: expireWS, Team: "squad", Role: role.Name, Generation: 1,
		Runtime: role.Runtime, State: state, CreatedAt: f.clock.Now(),
	}
	if err := f.store.CreateSession(s); err != nil {
		f.t.Fatal(err)
	}
	return s.Key()
}

func (f *expireFixture) has(key string) bool {
	_, err := f.store.GetSession(key)
	return err == nil
}

func (f *expireFixture) setRoles(roles ...api.Role) {
	f.t.Helper()
	if err := f.store.UpdateTeam(expireKey, func(live *api.Team) error {
		live.Roles = roles
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *expireFixture) expired() []events.Event {
	return f.ring.Snapshot(events.Filter{Kind: events.KindSessionExpired}, 0)
}

// A failed or crashed row of a role at replicas 0 goes seven days after it
// ended. A row already finished when first seen starts its seven days then.
func TestFinishedRowsOfARoleAtZeroExpireAfterSevenDays(t *testing.T) {
	t.Parallel()
	role := expireRole("idle", 0, "")
	f := newExpireFixture(t, role)
	failed := f.row("squad-idle-g1-0", role, api.SessionFailed)
	crashed := f.row("squad-idle-g1-1", role, api.SessionCrashed)

	first := f.clock.Now()
	f.ctrl.ReconcileOnce()
	for _, key := range []string{failed, crashed} {
		got, err := f.store.GetSession(key)
		if err != nil || !got.EndedAt.Equal(first) {
			t.Errorf("%s: ended at %v (err %v), want the first time it was seen, %v", key, got.EndedAt, err, first)
		}
	}
	f.clock.Advance(7*day - time.Minute)
	f.ctrl.ReconcileOnce()
	if !f.has(failed) || !f.has(crashed) {
		t.Errorf("a row was deleted before seven days: failed %v, crashed %v", f.has(failed), f.has(crashed))
	}
	f.clock.Advance(2 * time.Minute)
	f.ctrl.ReconcileOnce()
	if f.has(failed) || f.has(crashed) {
		t.Errorf("rows after seven days: failed %v, crashed %v, want both deleted", f.has(failed), f.has(crashed))
	}
	if n := len(f.expired()); n != 2 {
		t.Errorf("session.expired events = %d, want one per deletion, 2", n)
	}
}

// A finished row of a removed role stays seven days. The role's removal is
// recorded at once, and once.
func TestFinishedRowsOfARemovedRoleExpireAfterSevenDays(t *testing.T) {
	t.Parallel()
	gone := expireRole("gone", 1, "")
	f := newExpireFixture(t, gone)
	key := f.row("squad-gone-g1-0", gone, api.SessionFailed)
	f.setRoles()

	f.ctrl.ReconcileOnce()
	if !f.has(key) {
		t.Fatal("the removed role's failed row was deleted at once, want it kept seven days")
	}
	f.clock.Advance(7*day - time.Minute)
	f.ctrl.ReconcileOnce()
	if !f.has(key) {
		t.Error("the removed role's row was deleted before seven days")
	}
	if n := len(f.ring.Snapshot(events.Filter{Kind: events.KindRoleRemoved}, 0)); n != 1 {
		t.Errorf("role.removed events = %d, want 1: the kept row does not hold the role", n)
	}
	f.clock.Advance(2 * time.Minute)
	f.ctrl.ReconcileOnce()
	if f.has(key) {
		t.Error("the removed role's row is still there after seven days")
	}
	if n := len(f.expired()); n != 1 {
		t.Errorf("session.expired events = %d, want 1", n)
	}
}

// A role in service never has a row deleted by age, though the row's end is
// recorded.
func TestFinishedRowOfARoleInServiceIsKept(t *testing.T) {
	t.Parallel()
	job := expireRole("job", 1, api.RuntimeModeHeadless)
	f := newExpireFixture(t, job)
	key := f.row("squad-job-g1-0", job, api.SessionSucceeded)

	f.ctrl.ReconcileOnce()
	f.clock.Advance(365 * day)
	f.ctrl.ReconcileOnce()
	got, err := f.store.GetSession(key)
	if err != nil {
		t.Fatalf("the succeeded row of a role at replicas 1 was deleted: %v", err)
	}
	if got.EndedAt.IsZero() {
		t.Error("ended-at is not recorded for the finished row")
	}
}

// A role declared again is in service again: the rows kept from its removal go,
// so a finished one does not hold the new role's slot.
func TestReaddedRoleStartsWithoutItsKeptRows(t *testing.T) {
	t.Parallel()
	job := expireRole("job", 1, api.RuntimeModeHeadless)
	f := newExpireFixture(t, job)
	key := f.row("squad-job-g1-0", job, api.SessionSucceeded)
	f.setRoles()
	f.ctrl.ReconcileOnce()
	if !f.has(key) {
		t.Fatal("the removed role's finished row was deleted at once, want it kept")
	}
	f.setRoles(job)
	f.ctrl.ReconcileOnce()
	rows := f.store.ListSessionsByTeamRole(expireWS, "squad", "job")
	if len(rows) != 1 || rows[0].State == api.SessionSucceeded {
		t.Errorf("rows after the re-add = %+v, want one new seat in place of the old finished one", rows)
	}
}

// livePaneRow records a failed row whose pane is still running, as a health
// failure under restart_policy never, a role at max_restarts and a kill that
// did not take each leave one.
func (f *expireFixture) livePaneRow(name string, role api.Role) (key, pane string) {
	f.t.Helper()
	tmuxName := "marvel-" + expireWS
	if err := f.driver.NewSession(tmuxName); err != nil {
		f.t.Fatal(err)
	}
	pane, err := f.driver.NewPaneAt(tmuxName, "sleep 300", name, "", nil, false)
	if err != nil {
		f.t.Fatal(err)
	}
	key = f.row(name, role, api.SessionFailed)
	if err := f.store.UpdateSession(key, func(live *api.Session) error {
		live.PaneID = pane
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return key, pane
}

func (f *expireFixture) paneLives(pane string) bool {
	f.t.Helper()
	panes, err := f.driver.ListPanes("marvel-" + expireWS)
	if err != nil {
		return false
	}
	for _, p := range panes {
		if p.ID == pane {
			return true
		}
	}
	return false
}

// A removed role's agent does not keep running because its row reads failed.
func TestRemovedRoleFailedRowWithALivePaneIsKilledAtOnce(t *testing.T) {
	t.Parallel()
	gone := expireRole("gone", 1, "")
	f := newExpireFixture(t, gone)
	key, pane := f.livePaneRow("squad-gone-g1-0", gone)
	f.setRoles()

	f.ctrl.ReconcileOnce()
	if f.has(key) || f.paneLives(pane) {
		t.Errorf("row present %v, pane alive %v, want both gone on the pass after the removal", f.has(key), f.paneLives(pane))
	}
}

// Expiry deletes records. A row with a live pane is not one.
func TestRoleAtZeroFailedRowWithALivePaneIsNotExpired(t *testing.T) {
	t.Parallel()
	role := expireRole("idle", 0, "")
	f := newExpireFixture(t, role)
	key, pane := f.livePaneRow("squad-idle-g1-0", role)

	f.ctrl.ReconcileOnce()
	f.clock.Advance(30 * day)
	f.ctrl.ReconcileOnce()
	if !f.has(key) || !f.paneLives(pane) {
		t.Errorf("row present %v, pane alive %v, want both left as they are", f.has(key), f.paneLives(pane))
	}
}

// A scheduled role's finished run holds a slot of its own firing only.
func TestScheduledRoleAtZeroExpiresAPastRun(t *testing.T) {
	t.Parallel()
	role := expireRole("cron", 0, api.RuntimeModeHeadless)
	role.Schedule = &api.SchedulePolicy{Cron: "0 3 * * *"}
	f := newExpireFixture(t, role)
	key := f.row("squad-cron-g1-0", role, api.SessionSucceeded)
	if err := f.store.UpdateSession(key, func(live *api.Session) error {
		live.Firing = "2026-04-30T03:00:00Z"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	f.ctrl.ReconcileOnce()
	f.clock.Advance(7*day + time.Minute)
	f.ctrl.ReconcileOnce()
	if f.has(key) {
		t.Error("the succeeded run of an earlier firing is still there after seven days")
	}
}

// The one deletion that does not wait says why.
func TestReaddedRoleSaysWhyItsKeptRowsWent(t *testing.T) {
	t.Parallel()
	job := expireRole("job", 1, api.RuntimeModeHeadless)
	f := newExpireFixture(t, job)
	key := f.row("squad-job-g1-0", job, api.SessionSucceeded)
	f.setRoles()
	f.ctrl.ReconcileOnce()
	f.setRoles(job)
	f.ctrl.ReconcileOnce()

	got := f.expired()
	if len(got) != 1 || got[0].Session != key || !strings.Contains(got[0].Message, "declared again") {
		t.Errorf("session.expired events = %+v, want one for %s saying the role was declared again", got, key)
	}
}
