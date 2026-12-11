package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// The one definition of a passed reset, api.WindowResetPassed, serves the
// failover evaluator, the budgets rows and the window events. For one
// reading, read at one time and resetting at another, the row says
// reset-passed and the events say the window reset exactly when
// WindowResetPassed says the reset has passed (tolerance zero, which is what
// the rows and events have always used). A copy of the rule that drifts from
// it fails here by outcome, not by what the source text looks like.
func TestRowsAndEventsAgreeWithWindowResetPassed(t *testing.T) {
	t.Parallel()
	now := acctT0.Add(time.Hour)
	read := now.Add(-2 * time.Minute)
	for _, c := range []struct {
		name   string
		resets time.Time
	}{
		{"the reset is in the future", now.Add(time.Hour)},
		{"the reset passed a minute ago", now.Add(-time.Minute)},
		{"the reset is exactly now", now},
		{"the reset passed half a second ago", now.Add(-500 * time.Millisecond)},
		{"the reset came before the reading was taken", now.Add(-time.Hour)},
		{"the reading carries no reset time", time.Time{}},
	} {
		want := api.WindowResetPassed(c.resets, read, now, 0)

		h := newAccountEventsHarness(t, t.TempDir())
		h.read(win("seven_day", 92, c.resets), read)
		h.ev.evaluate(h.rd, now)
		said := len(h.of(events.KindAccountWindowReset)) > 0
		rows := accountRowsAt(h.rd, []api.Session{accountSession("a", "claude")}, now, 0)
		shown := len(rows) == 1 && rows[0].State == rowStateResetPassed

		if said != want {
			t.Errorf("%s: window-reset event = %v, WindowResetPassed = %v", c.name, said, want)
		}
		if shown != want {
			t.Errorf("%s: row reset-passed = %v, WindowResetPassed = %v (rows %+v)", c.name, shown, want, rows)
		}
	}
}
