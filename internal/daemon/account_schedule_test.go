package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

func enterpriseAccount() api.Account {
	return api.Account{
		Name: "enterprise", Harness: "claude", Metered: false,
		Windows: []api.AccountSchedule{{Name: "monthly_spend", Kind: "fixed", Duration: "month", Unit: "usd"}},
	}
}

// A declared account with a schedule and no reading shows the scheduled window
// with its absolute reset and no number.
func TestADeclaredScheduleShowsItsResetWithNoReading(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	rows := accountRowsWith(api.NewAccountReadings(), nil, []api.Account{enterpriseAccount()}, now, 0)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	r := rows[0]
	want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if r.AccountWindow != "monthly_spend" || r.Reading != "none" || r.State != "unknown" {
		t.Errorf("row = %+v, want window monthly_spend, reading none, state unknown", r)
	}
	if r.ResetsAt == nil || !r.ResetsAt.Equal(want) {
		t.Errorf("resets_at = %v, want %v", r.ResetsAt, want)
	}
	if r.Observed != 0 || r.ObservedPercent != nil {
		t.Errorf("a scheduled window with no reading carries a number: %+v", r)
	}
}

// A reading of that window with no resets_at of its own takes the scheduled one.
func TestAReadingOfAScheduledWindowTakesTheScheduledReset(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	acct := enterpriseAccount()
	rd := api.NewAccountReadings()
	rd.Record(acct.AccountKey(), []api.AccountWindow{{Name: "monthly_spend", UsedPercent: acctPct(46)}}, "ws/a", now.Add(-time.Minute))
	rows := accountRowsWith(rd, nil, []api.Account{acct}, now, 0)
	if len(rows) != 1 || rows[0].Reading != "fresh" || rows[0].Observed != 46 {
		t.Fatalf("rows = %+v, want the one fresh reading row", rows)
	}
	if want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC); rows[0].ResetsAt == nil || !rows[0].ResetsAt.Equal(want) {
		t.Errorf("resets_at = %v, want the scheduled %v", rows[0].ResetsAt, want)
	}
}

// The plan row: the clock moves from 23:59Z to 00:01Z across the month end and
// there is exactly one window-reset with source schedule, none before it, none
// again later, and none for a restart that already said it.
func TestAScheduledResetFiresOnceWithSourceSchedule(t *testing.T) {
	dir := t.TempDir()
	h := newAccountEventsHarness(t, dir)
	declared := []api.Account{enterpriseAccount()}
	before := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	after := time.Date(2026, 12, 1, 0, 1, 0, 0, time.UTC)
	h.ev.evaluateSchedules(declared, h.rd, before)
	if n := len(h.of(events.KindAccountWindowReset)); n != 0 {
		t.Fatalf("window-reset before the boundary or on first sight: %d", n)
	}
	h.ev.evaluateSchedules(declared, h.rd, after)
	h.ev.evaluateSchedules(declared, h.rd, after.Add(time.Hour))
	got := h.of(events.KindAccountWindowReset)
	if len(got) != 1 || got[0].Reason != "schedule" {
		t.Fatalf("window-reset events = %+v, want exactly one with source schedule", got)
	}
	again := newAccountEventsHarness(t, dir)
	again.ev.evaluateSchedules(declared, again.rd, after.Add(2*time.Hour))
	if n := len(again.of(events.KindAccountWindowReset)); n != 0 {
		t.Errorf("after a restart: %d window-reset events, want 0", n)
	}
	// The next month end says it again, once.
	next := time.Date(2027, 1, 1, 0, 2, 0, 0, time.UTC)
	h.ev.evaluateSchedules(declared, h.rd, next)
	if n := len(h.of(events.KindAccountWindowReset)); n != 2 {
		t.Errorf("after the next month end: %d events, want 2", n)
	}
}

// A window whose reading carries its own resets_at says its reset through the
// reading path, so the schedule does not say it a second time.
func TestAScheduledResetIsNotSaidTwiceForAWindowWithAReading(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	acct := enterpriseAccount()
	h.key = acct.AccountKey()
	reset := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h.read(win("monthly_spend", 46, reset), time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC))
	for _, at := range []time.Time{time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 1, 0, 0, time.UTC)} {
		h.ev.evaluate(h.rd, at)
		h.ev.evaluateSchedules([]api.Account{acct}, h.rd, at)
	}
	if got := h.of(events.KindAccountWindowReset); len(got) != 1 || got[0].Reason != "reset-time" {
		t.Fatalf("window-reset events = %+v, want one, by reset-time", got)
	}
}

// A boundary the reading path said while it owned the window is not said again
// by the schedule once a later reading stops carrying its own resets_at. The
// schedule skips an owned window, so its memory has to move with it.
func TestAScheduledResetIsNotSaidAgainWhenAReadingLapses(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	acct := enterpriseAccount()
	h.key = acct.AccountKey()
	declared := []api.Account{acct}
	step := func(at time.Time) {
		h.ev.evaluate(h.rd, at)
		h.ev.evaluateSchedules(declared, h.rd, at)
	}

	// First sight, no reading: the schedule records the 11-01 boundary silently.
	step(time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC))
	// A reading with its own resets_at takes the window over.
	h.read(win("monthly_spend", 46, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)), time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC))
	step(time.Date(2026, 11, 20, 12, 1, 0, 0, time.UTC))
	// The clock crosses 12-01: the reading path says the reset.
	step(time.Date(2026, 12, 1, 0, 1, 0, 0, time.UTC))
	// A later reading carries no resets_at, so the schedule owns the window again.
	h.read(win("monthly_spend", 3, time.Time{}), time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	step(time.Date(2026, 12, 2, 0, 1, 0, 0, time.UTC))

	got := h.of(events.KindAccountWindowReset)
	if len(got) != 1 || got[0].Reason != "reset-time" {
		t.Fatalf("window-reset events = %+v, want exactly one, by reset-time, for the 12-01 boundary", got)
	}
}
