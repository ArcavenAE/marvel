package team

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// An apply can take a role's whole shift block away while a handoff request
// still stands on one of its seats. No condition declared a manual or a
// bus-repaired request, so the tick used to keep it and read the absent block.

// policyGone is a one-seat role with a handoff and a standing request on it.
func policyGone(t *testing.T, ws string, req api.ShiftRequest) (*listFixture, string) {
	t.Helper()
	role := maxAgeRole(t.TempDir())
	f := newListFixture(t, ws, role)
	key := seedAsked(t, f, ws, role.Name, req)
	return f, key
}

// seedAsked seeds role's seat and a request on it, made now.
func seedAsked(t *testing.T, f *listFixture, ws, role string, req api.ShiftRequest) string {
	t.Helper()
	sess := api.Session{
		Name: "squad-" + role + "-g1-0", Workspace: ws, Team: "squad", Role: role,
		Generation: 1, State: api.SessionRunning, CreatedAt: f.clock.Now().Add(-time.Minute),
	}
	seedSession(t, f.store, sess)
	req.Session, req.Role, req.RequestedAt = sess.Key(), role, f.clock.Now()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		if live.ShiftRequests == nil {
			live.ShiftRequests = map[string]api.ShiftRequest{}
		}
		live.ShiftRequests[sess.Key()] = req
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return sess.Key()
}

// applyWithoutShift applies a manifest that declares the role with no shift block.
func applyWithoutShift(t *testing.T, f *listFixture, ws string) {
	t.Helper()
	m, err := api.ParseManifestBytes([]byte("workspace:\n  name: " + ws + "\nteams:\n- name: squad\n  roles:\n  - name: " + testShiftRole +
		"\n    replicas: 1\n    runtime: {image: claude, command: claude}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(f.store); err != nil {
		t.Fatal(err)
	}
}

// tick is one evaluation, with a panic reported as the failure it is.
func tick(t *testing.T, f *listFixture) (got api.Team) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("the controller tick panicked with a request standing and no shift block: %v", r)
		}
	}()
	return f.evaluate()
}

func TestARequestIsDroppedWhenItsShiftBlockGoes(t *testing.T) {
	const ws = "test-policy-gone"
	const again = "the role no longer declares a shift block, so ask for the shift again: marvel shift " + ws + "/squad "
	const repair = "the role no longer declares a shift block, so the credential-repair shift will not happen; run marvel shift " + ws + "/squad "
	for name, tc := range map[string]struct {
		req  api.ShiftRequest
		want string
	}{
		"manual, fresh":                {api.ShiftRequest{Cause: api.HandoffCauseManual}, again + "--role " + testShiftRole},
		"manual, escalated":            {api.ShiftRequest{Cause: api.HandoffCauseManual, Escalated: true}, again + "--role " + testShiftRole},
		"manual for one seat":          {api.ShiftRequest{Cause: api.HandoffCauseManual, Replace: true}, again + "--session " + ws + "/squad-" + testShiftRole + "-g1-0"},
		"credential repair, fresh":     {api.ShiftRequest{Cause: api.HandoffCauseBusRepaired}, repair + "--role " + testShiftRole},
		"credential repair, escalated": {api.ShiftRequest{Cause: api.HandoffCauseBusRepaired, Escalated: true}, repair + "--role " + testShiftRole},
	} {
		t.Run(name, func(t *testing.T) {
			f, key := policyGone(t, ws, tc.req)
			applyWithoutShift(t, f, ws)
			got := tick(t, f)
			if _, ok := got.ShiftRequests[key]; ok {
				t.Fatalf("the request still stands: %+v", got.ShiftRequests[key])
			}
			released := f.ring.Snapshot(events.Filter{Kind: events.KindShiftHoldReleased}, 0)
			if len(released) != 1 {
				t.Fatalf("%d hold-released events, want 1", len(released))
			}
			if ev := released[0]; ev.Reason != holdReasonPolicyRemoved || !strings.Contains(ev.Message, tc.want) {
				t.Errorf("reason %q, message %q; want reason %q and %q", ev.Reason, ev.Message, holdReasonPolicyRemoved, tc.want)
			}
			if got.Shift.Phase != api.ShiftNone {
				t.Errorf("a shift started (%s) for a dropped request", got.Shift.Phase)
			}
		})
	}
}

// Control: the block stays and only the handoff lines go. The request is kept,
// as it is today.
func TestARequestStaysWhenOnlyTheHandoffLinesGo(t *testing.T) {
	const ws = "test-handoff-line-gone"
	f, key := policyGone(t, ws, api.ShiftRequest{Cause: api.HandoffCauseManual})
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles[0].Shift.Handoff, live.Roles[0].Shift.HandoffMarker = "", ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := tick(t, f)
	if _, ok := got.ShiftRequests[key]; !ok {
		t.Fatal("the request was dropped, want it kept")
	}
	if n := f.count(events.KindShiftHoldReleased); n != 0 {
		t.Errorf("%d hold-released events, want none", n)
	}
}

// A second role's request moves on in the same tick that drops the first.
func TestAnotherRolesRequestAdvancesInTheTickThatDropsOne(t *testing.T) {
	const ws = "test-policy-gone-two"
	first := maxAgeRole(t.TempDir())
	dir := t.TempDir()
	second := maxAgeRole(dir)
	second.Name = "second"
	f := newListFixture(t, ws, first)
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles = append(live.Roles, second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	firstKey := seedAsked(t, f, ws, first.Name, api.ShiftRequest{Cause: api.HandoffCauseManual})
	secondKey := seedAsked(t, f, ws, second.Name, api.ShiftRequest{Cause: api.HandoffCauseManual, Replace: true})
	writeHandoff(t, dir, "squad-second-g1-0", "state\nEND HANDOFF\n")
	// The first tick starts the reads; the next one applies them.
	f.evaluate()
	f.ctrl.handoffProbes.wait()
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		live.Roles[0].Shift = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := tick(t, f)
	if _, ok := got.ShiftRequests[firstKey]; ok {
		t.Error("the first role's request still stands")
	}
	if _, ok := got.ShiftRequests[secondKey]; ok {
		t.Error("the second role's request did not advance on its marker")
	}
}

// Control: a hibernate request reads the declaration through withShift, so it
// escalates with no block and does not panic.
func TestAHibernateRequestOutlivesItsShiftBlock(t *testing.T) {
	const ws = "test-policy-gone-hibernate"
	role := maxAgeRole(t.TempDir())
	f := newListFixture(t, ws, role)
	key := seedAsked(t, f, ws, role.Name, api.ShiftRequest{Cause: api.HandoffCauseManual})
	var req api.ShiftRequest
	if err := f.store.UpdateTeam(f.teamKey, func(live *api.Team) error {
		req = live.ShiftRequests[key]
		req.Cause = api.HandoffCauseHibernate
		delete(live.ShiftRequests, key)
		live.HibernateRequests = map[string]api.ShiftRequest{key: req}
		live.Roles[0].Shift = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(api.DefaultShiftHandoffWindow + time.Second)
	team, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		t.Fatal(err)
	}
	f.ctrl.advanceHibernateRequest(&team, req, f.clock.Now())
	got, err := f.store.GetTeam(f.teamKey)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HibernateRequests[key].Escalated {
		t.Fatalf("the hibernate request did not escalate: %+v", got.HibernateRequests[key])
	}
}

// Control: a failover request is not dropped. Its advance marks the asked
// handoff superseded, so the step reports the seat as missing.
func TestAFailoverRequestOutlivesItsShiftBlock(t *testing.T) {
	const ws = "test-policy-gone-failover"
	f, key := policyGone(t, ws, api.ShiftRequest{Cause: api.HandoffCauseFailover})
	applyWithoutShift(t, f, ws)
	got := tick(t, f)
	req, ok := got.ShiftRequests[key]
	if !ok {
		t.Fatal("the failover request was dropped, want it kept")
	}
	if !req.Superseded {
		t.Errorf("the request is not marked superseded: %+v", req)
	}
	if n := f.count(events.KindShiftHoldReleased); n != 0 {
		t.Errorf("%d hold-released events, want none", n)
	}
}

// The state a daemon that died here left behind: a saved request and a role
// with no shift block. A daemon that loads it ticks, drops the request and
// keeps the seat.
func TestTheTickRunsOnSavedStateWithARequestAndNoShiftBlock(t *testing.T) {
	const ws = "test-policy-gone-saved"
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	clock := newTestClock(listEpoch)

	saved := &listFixture{t: t, store: api.NewStore(), clock: clock, teamKey: ws + "/squad"}
	if err := saved.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	role := maxAgeRole(t.TempDir())
	createTeamFixture(t, saved.store, ws, "squad", []api.Role{role})
	key := seedAsked(t, saved, ws, role.Name, api.ShiftRequest{Cause: api.HandoffCauseManual})
	applyWithoutShift(t, saved, ws)
	if err := saved.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}

	store, _, ctrl, cleanup := setup(t)
	t.Cleanup(cleanup)
	if err := store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.CloseBolt() })
	ctrl.now = clock.Now
	f := &listFixture{t: t, store: store, ctrl: ctrl, clock: clock, ring: events.NewRing(0), teamKey: saved.teamKey}
	ctrl.Events = f.ring
	loaded, err := store.GetTeam(f.teamKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.ShiftRequests[key]; !ok || loaded.Roles[0].Shift != nil {
		t.Fatalf("the saved state did not load as written: requests %+v, shift %+v", loaded.ShiftRequests, loaded.Roles[0].Shift)
	}

	got := tick(t, f)
	if _, ok := got.ShiftRequests[key]; ok {
		t.Fatalf("the request still stands: %+v", got.ShiftRequests[key])
	}
	if _, err := store.GetSession(key); err != nil {
		t.Errorf("the seat did not survive the load: %v", err)
	}
	if n := f.count(events.KindShiftHoldReleased); n != 1 {
		t.Errorf("%d hold-released events, want 1", n)
	}
}
