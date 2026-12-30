package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// accountEventsHarness is one account with a ring and a state directory, so a
// second harness over the same directory is a daemon restart.
type accountEventsHarness struct {
	ring *events.Ring
	ev   *accountEvents
	rd   *api.AccountReadings
	key  api.AccountKey
}

func newAccountEventsHarness(t *testing.T, dir string) *accountEventsHarness {
	t.Helper()
	ring := events.NewRing(256)
	return &accountEventsHarness{
		ring: ring, ev: newAccountEvents(ring, dir), rd: api.NewAccountReadings(),
		key: api.AccountKeyOf(accountSession("a", "claude")),
	}
}

func (h *accountEventsHarness) read(windows []api.AccountWindow, at time.Time) {
	h.rd.RecordObserved(h.key, windows, "ws/a", at, at)
}

func (h *accountEventsHarness) of(kind events.Kind) []events.Event {
	var out []events.Event
	for _, ev := range h.ring.Snapshot(events.Filter{Kind: kind}, 100) {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func win(name string, pct float64, reset time.Time) []api.AccountWindow {
	return []api.AccountWindow{{Name: name, UsedPercent: &pct, ResetsAt: reset}}
}

// The plan row: a 97% reading with resets_at one minute ahead, then the clock
// passes it with no new reading. Exactly one window-reset, source reset-time,
// within one evaluation period of resets_at, and the row reads reset-passed.
func TestAccountEventsResetByTime(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	reset := acctT0.Add(time.Minute)
	h.read(win("five_hour", 97, reset), acctT0)
	h.ev.evaluate(h.rd, acctT0)
	if n := len(h.of(events.KindAccountWindowReset)); n != 0 {
		t.Fatalf("window-reset before the reset time: %d", n)
	}
	for _, at := range []time.Time{reset.Add(10 * time.Second), reset.Add(accountEventsPeriod), reset.Add(5 * time.Minute)} {
		h.ev.evaluate(h.rd, at)
	}
	got := h.of(events.KindAccountWindowReset)
	if len(got) != 1 {
		t.Fatalf("window-reset events = %d, want exactly 1: %+v", len(got), got)
	}
	if got[0].Reason != "reset-time" {
		t.Errorf("source = %q, want reset-time", got[0].Reason)
	}
	rows := accountRowsAt(h.rd, []api.Session{accountSession("a", "claude")}, reset.Add(10*time.Second), 0)
	if len(rows) != 1 || rows[0].State != "reset-passed" {
		t.Errorf("row after the reset = %+v, want reset-passed", rows)
	}
}

// The same across a daemon restart: a second evaluator over the same state
// directory does not say it again.
func TestAccountEventsResetOnceAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	h := newAccountEventsHarness(t, dir)
	reset := acctT0.Add(time.Minute)
	h.read(win("five_hour", 97, reset), acctT0)
	h.ev.evaluate(h.rd, acctT0)
	h.ev.evaluate(h.rd, reset.Add(10*time.Second))
	if n := len(h.of(events.KindAccountWindowReset)); n != 1 {
		t.Fatalf("before the restart: %d window-reset events, want 1", n)
	}
	second := newAccountEventsHarness(t, dir)
	second.rd = h.rd
	second.ev.evaluate(second.rd, reset.Add(2*time.Minute))
	if n := len(second.of(events.KindAccountWindowReset)); n != 0 {
		t.Errorf("after the restart: %d window-reset events, want 0 (already said)", n)
	}
	// An approaching crossing is also remembered across the restart.
	h2 := newAccountEventsHarness(t, dir)
	h2.read(win("seven_day", 92, acctT0.Add(48*time.Hour)), acctT0)
	h2.ev.evaluate(h2.rd, acctT0)
	h3 := newAccountEventsHarness(t, dir)
	h3.rd = h2.rd
	h3.ev.evaluate(h3.rd, acctT0.Add(time.Minute))
	if n := len(h2.of(events.KindAccountWindowApproaching)) + len(h3.of(events.KindAccountWindowApproaching)); n != 1 {
		t.Errorf("approaching events across a restart = %d, want 1", n)
	}
}

// Ten evaluations at 92% give one approaching event at 90 (7-day window), and
// a later climb past 95 gives one more.
func TestAccountEventsApproachingOncePerCrossing(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	reset := acctT0.Add(48 * time.Hour)
	h.read(win("seven_day", 92, reset), acctT0)
	for i := range 10 {
		h.ev.evaluate(h.rd, acctT0.Add(time.Duration(i)*time.Second))
	}
	got := h.of(events.KindAccountWindowApproaching)
	if len(got) != 1 || !strings.Contains(got[0].Message, "90%") {
		t.Fatalf("approaching events = %+v, want one at 90%%", got)
	}
	h.read(win("seven_day", 96, reset), acctT0.Add(20*time.Second))
	h.ev.evaluate(h.rd, acctT0.Add(20*time.Second))
	h.ev.evaluate(h.rd, acctT0.Add(21*time.Second))
	got = h.of(events.KindAccountWindowApproaching)
	if len(got) != 2 || !strings.Contains(got[1].Message, "95%") {
		t.Fatalf("after 96%%: approaching events = %+v, want a second at 95%%", got)
	}
}

// The 5-hour window warns at 90 only: 85% says nothing, 91% says it once.
func TestAccountEventsFiveHourWarnsAtNinetyOnly(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	reset := acctT0.Add(4 * time.Hour)
	h.read(win("five_hour", 85, reset), acctT0)
	h.ev.evaluate(h.rd, acctT0)
	if n := len(h.of(events.KindAccountWindowApproaching)); n != 0 {
		t.Fatalf("85%% on the 5-hour window gave %d approaching events, want 0", n)
	}
	h.read(win("five_hour", 91, reset), acctT0.Add(time.Minute))
	h.ev.evaluate(h.rd, acctT0.Add(time.Minute))
	h.ev.evaluate(h.rd, acctT0.Add(2*time.Minute))
	if got := h.of(events.KindAccountWindowApproaching); len(got) != 1 || !strings.Contains(got[0].Message, "90%") {
		t.Fatalf("approaching events = %+v, want one at 90%%", got)
	}
}

// A full window says window-full once, and no approaching event.
func TestAccountEventsFullOnce(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	h.read(win("seven_day", 100, acctT0.Add(48*time.Hour)), acctT0)
	h.ev.evaluate(h.rd, acctT0)
	h.ev.evaluate(h.rd, acctT0.Add(time.Second))
	if n := len(h.of(events.KindAccountWindowFull)); n != 1 {
		t.Errorf("window-full events = %d, want 1", n)
	}
	if n := len(h.of(events.KindAccountWindowApproaching)); n != 0 {
		t.Errorf("approaching events at 100%% = %d, want 0", n)
	}
}

// A fresh reading that shows the window fell is a reset by reading.
func TestAccountEventsResetByReading(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	h.read(win("five_hour", 97, acctT0.Add(time.Hour)), acctT0)
	h.ev.evaluate(h.rd, acctT0)
	h.read(win("five_hour", 4, acctT0.Add(5*time.Hour)), acctT0.Add(30*time.Minute))
	h.ev.evaluate(h.rd, acctT0.Add(30*time.Minute))
	h.ev.evaluate(h.rd, acctT0.Add(31*time.Minute))
	got := h.of(events.KindAccountWindowReset)
	if len(got) != 1 || got[0].Reason != "reading" {
		t.Fatalf("window-reset events = %+v, want one with source reading", got)
	}
}

// A reading six hours old says reading-stale once, and a stale reading never
// says approaching, however full it was.
func TestAccountEventsReadingStaleAtSixHours(t *testing.T) {
	h := newAccountEventsHarness(t, t.TempDir())
	h.read(win("seven_day", 99, acctT0.Add(72*time.Hour)), acctT0)
	h.ev.evaluate(h.rd, acctT0.Add(5*time.Hour))
	if n := len(h.of(events.KindAccountReadingStale)); n != 0 {
		t.Fatalf("reading-stale at 5h: %d, want 0", n)
	}
	h.ev.evaluate(h.rd, acctT0.Add(6*time.Hour))
	h.ev.evaluate(h.rd, acctT0.Add(7*time.Hour))
	if n := len(h.of(events.KindAccountReadingStale)); n != 1 {
		t.Errorf("reading-stale events = %d, want 1", n)
	}
	if n := len(h.of(events.KindAccountWindowApproaching)); n != 0 {
		t.Errorf("a stale reading gave %d approaching events, want 0", n)
	}
}

// A session limited at 100% on the account ends on the same window-reset, and
// its end names that event instead of its own reset-reached rule.
func TestLimitedSessionEndsOnTheAccountWindowReset(t *testing.T) {
	reset := acctT0.Add(2 * time.Hour)
	d, key := limitDaemon(t, api.AccountWindow{Name: "seven_day", UsedPercent: acctPct(100), ResetsAt: reset})
	d.accountEvents = newAccountEvents(d.events, t.TempDir())
	d.evaluateLimits(acctT0.Add(time.Minute))
	d.evaluateAccountEvents(acctT0.Add(time.Minute))
	d.evaluateAccountEvents(reset)
	d.evaluateLimits(reset)
	if got, _ := d.store.GetSession(key); got.Condition != "" {
		t.Fatalf("condition = %q, want cleared at the reset", got.Condition)
	}
	resets := eventsOf(d, events.KindAccountWindowReset)
	if len(resets) != 1 {
		t.Fatalf("window-reset events = %d, want 1", len(resets))
	}
	un := eventsOf(d, events.KindSessionUnlimited)
	if len(un) != 1 || !strings.Contains(un[0].Message, "account.window-reset") || strings.Contains(un[0].Message, "reset-reached") {
		t.Errorf("session.unlimited = %+v, want its end to name account.window-reset", un)
	}
}
