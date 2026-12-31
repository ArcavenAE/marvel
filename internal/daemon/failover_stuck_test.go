package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// A no-target hold that lasts because a metered target has no usable reading
// is said once, after half an hour, per stretch (aae-orc-kxqek).

const foStuck = events.Kind("failover.no-target-stuck")

// foHot puts the primary over the bar, leaves the target as it is, and
// evaluates, at each of the given minutes after foT0.
func foHot(t *testing.T, d *Daemon, minutes ...int) {
	t.Helper()
	for _, m := range minutes {
		at := foT0.Add(time.Duration(m) * time.Minute)
		foRead(t, d, "ultra-a", 95, at)
		d.evaluateFailovers(at)
	}
}

func foStuckCount(d *Daemon) int { return len(failoverEvents(d, foStuck)) }

func TestAStuckNoTargetAlertsOnceAfterThirtyMinutes(t *testing.T) {
	for _, c := range []struct {
		name, why string
		seed      func(*testing.T, *Daemon)
	}{
		{"the target has no reading", "ultra-b: no reading", func(*testing.T, *Daemon) {}},
		{"the target's reading is stale", "ultra-b: stale", func(t *testing.T, d *Daemon) {
			foRead(t, d, "ultra-b", 10, foT0.Add(-time.Hour))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := evalDaemon(t, nil, t.TempDir())
			foPolicy(t, d, nil)
			c.seed(t, d)
			foHot(t, d, 0, 10, 20, 29)
			if v := foView(t, d); v.Decision != "hold: no-target" || v.Detail != c.why {
				t.Fatalf("setup: evaluation = %q %q, want hold: no-target %q", v.Decision, v.Detail, c.why)
			}
			if n := foStuckCount(d); n != 0 {
				t.Errorf("alerts before 30 minutes = %d, want 0", n)
			}
			foHot(t, d, 30)
			got := failoverEvents(d, foStuck)
			if len(got) != 1 {
				t.Fatalf("alerts at 30 minutes = %d, want 1", len(got))
			}
			if e := got[0]; e.Severity != events.SeverityWarning || e.Workspace != "demo" || e.Team != "alpha" ||
				!strings.Contains(e.Message, foKey) || !strings.Contains(e.Message, c.why) {
				t.Errorf("alert = %+v, want a warning for demo/alpha naming %s and %q", e, foKey, c.why)
			}
			foHot(t, d, 40, 60, 90, 200)
			if n := foStuckCount(d); n != 1 {
				t.Errorf("alerts over one long stretch = %d, want 1", n)
			}
			if n := len(d.store.ListFailoverOverrides()); n != 0 {
				t.Errorf("overrides = %d, want none: nothing may move", n)
			}
		})
	}
}

func TestAStretchThatClearsAndStartsAgainAlertsOnceMore(t *testing.T) {
	d := evalDaemon(t, nil, t.TempDir())
	foPolicy(t, d, nil)
	foHot(t, d, 0, 15, 30)
	foRead(t, d, "ultra-b", 10, foT0.Add(35*time.Minute))
	foHot(t, d, 35)
	if v := foView(t, d); v.Decision != "propose: failover" {
		t.Fatalf("setup: evaluation = %q, want the stretch cleared by a proposal", v.Decision)
	}
	// The target's reading is stale from minute 51, so the next stretch
	// starts at 60 and is due at 90.
	foHot(t, d, 60, 75, 89)
	if n := foStuckCount(d); n != 1 {
		t.Errorf("alerts before the second stretch is due = %d, want 1", n)
	}
	foHot(t, d, 90, 120)
	if n := foStuckCount(d); n != 2 {
		t.Errorf("alerts after two stretches = %d, want 2", n)
	}
}

// Each way out of the hold ends the stretch, not only a proposal.
func TestShortStretchesDoNotAddUp(t *testing.T) {
	for _, c := range []struct {
		name, want string
		account    string
		pct        float64
	}{
		{"cleared by a proposal", "propose: failover", "ultra-b", 10},
		{"cleared by the primary dropping below the bar", "hold: below", "ultra-a", 40},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := evalDaemon(t, nil, t.TempDir())
			foPolicy(t, d, nil)
			foHot(t, d, 0, 10, 20)
			at := foT0.Add(25 * time.Minute)
			foRead(t, d, c.account, c.pct, at)
			if c.account != "ultra-a" {
				foRead(t, d, "ultra-a", 95, at)
			}
			d.evaluateFailovers(at)
			if v := foView(t, d); v.Decision != c.want {
				t.Fatalf("setup: evaluation = %q, want %q", v.Decision, c.want)
			}
			foHot(t, d, 45, 55, 70)
			if n := foStuckCount(d); n != 0 {
				t.Errorf("alerts after two stretches under 30 minutes = %d, want 0", n)
			}
			foHot(t, d, 75)
			if n := foStuckCount(d); n != 1 {
				t.Errorf("alerts 30 minutes into the second stretch = %d, want 1", n)
			}
		})
	}
}

// Controls: these pass without the alert and must still pass with it.
func TestHoldsThatDoNotAlert(t *testing.T) {
	t.Run("the primary has no reading", func(t *testing.T) {
		d := evalDaemon(t, nil, t.TempDir())
		foPolicy(t, d, nil)
		for _, m := range []int{0, 30, 90} {
			d.evaluateFailovers(foT0.Add(time.Duration(m) * time.Minute))
		}
		if v := foView(t, d); v.Decision != "hold: no-reading" || foStuckCount(d) != 0 {
			t.Errorf("decision %q, alerts %d; want hold: no-reading and 0", v.Decision, foStuckCount(d))
		}
	})
	t.Run("the target is read and too full", func(t *testing.T) {
		d := evalDaemon(t, nil, t.TempDir())
		foPolicy(t, d, nil)
		for _, m := range []int{0, 30, 90} {
			foRead(t, d, "ultra-b", 99, foT0.Add(time.Duration(m)*time.Minute))
			foHot(t, d, m)
		}
		if v := foView(t, d); v.Detail != "ultra-b: too full" || foStuckCount(d) != 0 {
			t.Errorf("detail %q, alerts %d; want ultra-b: too full and 0", v.Detail, foStuckCount(d))
		}
	})
	t.Run("the target is held", func(t *testing.T) {
		d := evalDaemon(t, nil, t.TempDir())
		foPolicy(t, d, nil)
		hold := api.FailoverHold{Kind: api.FailoverHoldAccount, Name: "ultra-b", By: "mike", At: foT0}
		if _, err := d.store.HoldFailover(hold); err != nil {
			t.Fatal(err)
		}
		foHot(t, d, 0, 30, 90)
		if v := foView(t, d); v.Detail != "ultra-b: held" || foStuckCount(d) != 0 {
			t.Errorf("detail %q, alerts %d; want ultra-b: held and 0", v.Detail, foStuckCount(d))
		}
	})
}
