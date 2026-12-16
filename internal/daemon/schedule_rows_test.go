package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

var rowsNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// waitingStatus is a status that is none of the special states: a due time and
// a fire time ahead, no firing.
func waitingStatus() api.ScheduleStatus {
	return api.ScheduleStatus{
		NextDueAt:  rowsNow.Add(time.Hour),
		NextFireAt: rowsNow.Add(time.Hour + 3*time.Minute),
	}
}

// One fixture per STATE word gives that word.
func TestScheduleStateOneFixturePerWord(t *testing.T) {
	mod := func(f func(*api.ScheduleStatus)) api.ScheduleStatus {
		st := waitingStatus()
		f(&st)
		return st
	}
	for _, tc := range []struct {
		name             string
		st               api.ScheduleStatus
		have             bool
		paused, starting bool
		want             string
	}{
		{"starting", waitingStatus(), true, false, true, "starting"},
		{"paused", waitingStatus(), true, true, false, "paused"},
		{"suspended", mod(func(s *api.ScheduleStatus) { s.Suspended = true }), true, false, false, "suspended"},
		{"frozen", mod(func(s *api.ScheduleStatus) { s.Frozen = true }), true, false, false, "frozen"},
		{"retrying", mod(func(s *api.ScheduleStatus) {
			s.Firing = "20261201T110000Z"
			s.RetryAfter = rowsNow.Add(30 * time.Second)
		}), true, false, false, "retrying"},
		{"firing", mod(func(s *api.ScheduleStatus) { s.Firing = "20261201T110000Z" }), true, false, false, "firing"},
		{"late", mod(func(s *api.ScheduleStatus) { s.NextFireAt = rowsNow.Add(-10 * time.Second) }), true, false, false, "late"},
		{"waiting", waitingStatus(), true, false, false, "waiting"},
		{"pending with no status", api.ScheduleStatus{}, false, false, false, "pending"},
		{"pending with no due time", api.ScheduleStatus{Key: "k"}, true, false, false, "pending"},
		// The list is ordered: the earlier word wins when two hold.
		{"starting beats paused", waitingStatus(), true, true, true, "starting"},
		{"paused beats suspended", mod(func(s *api.ScheduleStatus) { s.Suspended = true }), true, true, false, "paused"},
		{"frozen beats retrying", mod(func(s *api.ScheduleStatus) {
			s.Frozen = true
			s.Firing = "f"
			s.RetryAfter = rowsNow.Add(time.Minute)
		}), true, false, false, "frozen"},
	} {
		if got := scheduleState(tc.st, tc.have, rowsNow, tc.paused, tc.starting); got != tc.want {
			t.Errorf("%s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A role applied with suspend = true keeps a zero NextDueAt, so pending must
// not hide the suspension.
func TestScheduleStateSuspendedBeatsPending(t *testing.T) {
	st := api.ScheduleStatus{Suspended: true}
	if got := scheduleState(st, true, rowsNow, false, false); got != "suspended" {
		t.Errorf("state = %q, want suspended for a suspended role with a zero NextDueAt", got)
	}
}

// late means NextFireAt is past by more than the reconcile interval; one
// second past is still waiting.
func TestScheduleStateLateThreshold(t *testing.T) {
	past := func(d time.Duration) api.ScheduleStatus {
		st := waitingStatus()
		st.NextFireAt = rowsNow.Add(-d)
		return st
	}
	if got := scheduleState(past(10*time.Second), true, rowsNow, false, false); got != "late" {
		t.Errorf("10s past: state = %q, want late", got)
	}
	if got := scheduleState(past(time.Second), true, rowsNow, false, false); got != "waiting" {
		t.Errorf("1s past: state = %q, want waiting (the threshold is the %v reconcile interval)", got, ReconcileInterval)
	}
}

// seedSchedule applies one scheduled role in a workspace and returns the status
// key the clock would use for it.
func seedSchedule(t *testing.T, d *Daemon, ws string) string {
	t.Helper()
	resp := applyManifest(t, d, scheduledManifest(ws, `          cron: "17 6 * * *"
          timezone: Etc/UTC`))
	if resp.Error != "" {
		t.Fatalf("apply %s: %s", ws, resp.Error)
	}
	key := ws + "/timers-" + ws + "/board-refresh"
	if err := d.store.DeleteScheduleStatus(key); err != nil {
		t.Fatalf("clear status: %v", err)
	}
	return key
}

func scheduleRowFor(t *testing.T, rows []api.ScheduleRow, ws string) api.ScheduleRow {
	t.Helper()
	for _, r := range rows {
		if r.Workspace == ws {
			return r
		}
	}
	t.Fatalf("no row for workspace %s in %+v", ws, rows)
	return api.ScheduleRow{}
}

// With a status, NEXT-FIRE is NextFireAt, the time the clock fires, and not
// the nominal NextDueAt: they differ by the jitter drawn once.
func TestScheduleRowNextFireIsNextFireAtNotNextDueAt(t *testing.T) {
	d := newHandlerDaemon(t)
	key := seedSchedule(t, d, "nfire")
	due := rowsNow.Add(time.Hour)
	fire := due.Add(7 * time.Minute)
	if _, err := d.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		st.NextDueAt, st.NextFireAt = due, fire
		return true
	}); err != nil {
		t.Fatal(err)
	}
	r := scheduleRowFor(t, d.scheduleRows(rowsNow), "nfire")
	if !r.NextFireAt.Equal(fire) || r.NextFireAt.Equal(due) {
		t.Errorf("NextFireAt = %v, want the fire time %v and not the due time %v", r.NextFireAt, fire, due)
	}
	if !r.NextDueAt.Equal(due) {
		t.Errorf("NextDueAt = %v, want %v carried beside it", r.NextDueAt, due)
	}
}

// A suspended controller gives paused, and the stored NEXT-FIRE carries the
// uncertain mark, since nothing fires while the cluster is paused.
func TestScheduleRowPausedMarksNextFireUncertain(t *testing.T) {
	d := newHandlerDaemon(t)
	key := seedSchedule(t, d, "paused")
	if _, err := d.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		st.NextDueAt, st.NextFireAt = rowsNow.Add(-time.Hour), rowsNow.Add(-time.Hour)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	d.suspendHeld.Store(true)
	t.Cleanup(func() { d.suspendHeld.Store(false) })
	r := scheduleRowFor(t, d.scheduleRows(rowsNow), "paused")
	if r.State != "paused" || !r.NextFireUncertain {
		t.Errorf("row = state %q uncertain %v, want paused with the uncertain mark", r.State, r.NextFireUncertain)
	}
}

// get schedules answers one row per declared scheduled role, a role with no
// status yet reads pending with no zero time, and the kind is in the table.
func TestHandleGetSchedulesAnswersOneRowPerScheduledRole(t *testing.T) {
	d := newHandlerDaemon(t)
	ka := seedSchedule(t, d, "sa")
	kb := seedSchedule(t, d, "sb")
	// Apply may have recorded a status for each role; this test is of a role
	// with none, so clear both just before the read.
	for _, k := range []string{ka, kb} {
		if err := d.store.DeleteScheduleStatus(k); err != nil {
			t.Fatal(err)
		}
	}
	resp := d.handleGet(mustMarshal(t, map[string]string{"resource_type": "schedules"}))
	if resp.Error != "" {
		t.Fatalf("get schedules: %s", resp.Error)
	}
	var rows []api.ScheduleRow
	if err := json.Unmarshal(resp.Result, &rows); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, ws := range []string{"sa", "sb"} {
		r := scheduleRowFor(t, rows, ws)
		if r.Team != "timers-"+ws || r.Role != "board-refresh" || r.Cron != "17 6 * * *" || r.Timezone != "Etc/UTC" {
			t.Errorf("row %+v: want team timers-%s, role board-refresh, cron 17 6 * * *, zone Etc/UTC", r, ws)
		}
		if r.State != "pending" || !r.NextFireAt.IsZero() || !r.LastRunAt.IsZero() {
			t.Errorf("row %+v: want pending with no times for a role with no status", r)
		}
	}
	if _, ok := daemonrpc.FindGetKind("schedule"); !ok {
		t.Error("the singular name schedule is not in the kind table")
	}
}

// describe team's Schedules block is what it was: the join moved out of
// describeTeam, and the block for a fixture with every field set must not
// change.
func TestDescribeTeamSchedulesBlockIsUnchangedByTheSharedJoin(t *testing.T) {
	d := newHandlerDaemon(t)
	key := seedSchedule(t, d, "kept")
	ended := rowsNow.Add(-2 * time.Hour)
	if _, err := d.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		st.Since = ended.Add(-24 * time.Hour)
		st.LastSucceededAt = ended
		st.Stale, st.Frozen, st.Suspended = true, true, true
		st.Firing = "20261201T061700Z"
		st.NextDueAt = rowsNow.Add(time.Hour)
		st.AddRun(api.RunRecord{Session: "s1", StartedAt: ended.Add(-time.Minute), EndedAt: ended, Outcome: api.RunSucceeded},
			api.ScheduleHistory{Succeeded: 3, Failed: 3})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	out := describeTeam(t, d, "kept/timers-kept")
	blocks, _ := out["Schedules"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("Schedules = %v, want one block", out["Schedules"])
	}
	b, _ := blocks[0].(map[string]any)
	if b["role"] != "board-refresh" || b["cron"] != "17 6 * * *" || b["timezone"] != "Etc/UTC" || b["stale_after"] != "30h0m0s" {
		t.Errorf("block identity = %v", b)
	}
	if b["stale"] != true || b["frozen"] != true || b["suspended"] != true || b["firing"] != "20261201T061700Z" {
		t.Errorf("block flags = %v", b)
	}
	if _, ok := b["next_due"].(string); !ok {
		t.Errorf("next_due = %v, want the stored due time", b["next_due"])
	}
	runs, _ := b["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs = %v, want the one recorded run", b["runs"])
	}
	if r, _ := runs[0].(map[string]any); r["outcome"] != string(api.RunSucceeded) || r["duration"] != "1m0s" {
		t.Errorf("run = %v, want outcome succeeded and duration 1m0s", runs[0])
	}
}

// A stored scheduled role that apply would now refuse is held: it is not
// started, so its row says held, ahead of every other word, and not the
// pending that would promise a firing.
func TestScheduleRowHeldRoleIsHeldAheadOfEveryOtherWord(t *testing.T) {
	d := newHandlerDaemon(t)
	key := seedSchedule(t, d, "held")
	if _, err := d.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		st.NextDueAt, st.NextFireAt = rowsNow.Add(time.Hour), rowsNow.Add(time.Hour)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	holdRole := func(why string) {
		t.Helper()
		if err := d.store.UpdateTeam("held/timers-held", func(live *api.Team) error {
			for i := range live.Roles {
				live.Roles[i].Held = why
			}
			return nil
		}); err != nil {
			t.Fatalf("hold the role: %v", err)
		}
	}
	if r := scheduleRowFor(t, d.scheduleRows(rowsNow), "held"); r.State != "waiting" {
		t.Fatalf("before the hold the row reads %q, want waiting", r.State)
	}
	holdRole("the schedule would be refused now")
	if r := scheduleRowFor(t, d.scheduleRows(rowsNow), "held"); r.State != "held" {
		t.Errorf("a held role's row reads %q, want held", r.State)
	}
	d.suspendHeld.Store(true)
	t.Cleanup(func() { d.suspendHeld.Store(false) })
	if r := scheduleRowFor(t, d.scheduleRows(rowsNow), "held"); r.State != "held" {
		t.Errorf("a held role in a paused cluster reads %q, want held first in the list", r.State)
	}
}

// A held role is not started, so the stored NEXT-FIRE is a time that will not
// come: the row marks it uncertain, as it does for paused and starting.
func TestScheduleRowHeldMarksNextFireUncertain(t *testing.T) {
	d := newHandlerDaemon(t)
	key := seedSchedule(t, d, "heldmark")
	if _, err := d.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		st.NextDueAt, st.NextFireAt = rowsNow.Add(time.Hour), rowsNow.Add(time.Hour)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if r := scheduleRowFor(t, d.scheduleRows(rowsNow), "heldmark"); r.NextFireUncertain {
		t.Fatalf("before the hold the row is marked uncertain: %+v", r)
	}
	if err := d.store.UpdateTeam("heldmark/timers-heldmark", func(live *api.Team) error {
		for i := range live.Roles {
			live.Roles[i].Held = "the schedule would be refused now"
		}
		return nil
	}); err != nil {
		t.Fatalf("hold the role: %v", err)
	}
	r := scheduleRowFor(t, d.scheduleRows(rowsNow), "heldmark")
	if r.State != "held" || !r.NextFireUncertain {
		t.Errorf("row = state %q uncertain %v, want held with the uncertain mark", r.State, r.NextFireUncertain)
	}
	if r.NextFireAt.IsZero() {
		t.Errorf("the stored NextFireAt is dropped; the mark should keep it")
	}
}
