package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/register"
	"github.com/arcavenae/marvel/internal/suspend"
)

// beatThroughStore registers the fixture, sends one heartbeat for the worker
// seat the way a seat does, and returns the time the store stamped it.
func beatThroughStore(t *testing.T) (*Daemon, time.Time) {
	t.Helper()
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	d.startedAt = time.Now().UTC().Add(-time.Hour)
	if _, err := d.store.UpdateSessionHeartbeat(api.HeartbeatRequest{SessionKey: identitySeat, ContextPercent: 1}); err != nil {
		t.Fatal(err)
	}
	s, err := d.store.GetSession(identitySeat)
	if err != nil {
		t.Fatal(err)
	}
	return d, s.LastHeartbeat
}

func aliveRow(t *testing.T, d *Daemon) register.Cell {
	t.Helper()
	rows, _ := getRegister(t, d)
	return rowFor(t, rows, identitySeat).Alive
}

// A resume moves the stored beat forward by the pause for the health checks.
// No beat arrived then, so alive keeps the time one did.
func TestAResumeDoesNotMoveTheAliveCell(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before        time.Duration // beat to hold
		resumes       int
		restartedHeld bool
	}{
		{"once", 10 * time.Second, 1, false},
		{"twice", 10 * time.Minute, 2, false},
		{"with the daemon restarted during the hold", 10 * time.Second, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, arrived := beatThroughStore(t)
			rec := suspend.Record{Since: arrived.Add(tc.before)}
			end := rec.Since.Add(time.Hour)
			for range tc.resumes {
				if err := d.applyPause(rec, end); err != nil {
					t.Fatal(err)
				}
			}
			until := arrived.Add(45 * time.Second)
			if tc.restartedHeld {
				d.startedAt = end
				until = arrived
			}
			wantCell(t, "alive", aliveRow(t, d), "a heartbeat arrived", arrived, until, "heartbeat")
		})
	}
}

// A beat stamped after the time the register is read is not one.
func TestABeatFromTheFutureIsUnmeasured(t *testing.T) {
	d, arrived := beatThroughStore(t)
	d.watcherNow = func() time.Time { return arrived.Add(-time.Hour) }
	wantCellUnmeasured(t, "alive", aliveRow(t, d))
}

// A record with a beat time and no record of its arrival reads unmeasured
// until the next beat.
func TestABeatTimeWithNoArrivalIsUnmeasured(t *testing.T) {
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	if err := d.store.UpdateSession(identitySeat, func(s *api.Session) error {
		s.LastHeartbeat = time.Now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantCellUnmeasured(t, "alive", aliveRow(t, d))
}
