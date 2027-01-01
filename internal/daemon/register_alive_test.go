package daemon

import (
	"path/filepath"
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

// beat sends one more heartbeat for the worker seat, after the clock has moved,
// and returns the time the store stamped it.
func beat(t *testing.T, d *Daemon, r api.HeartbeatRequest) time.Time {
	t.Helper()
	time.Sleep(5 * time.Millisecond)
	r.SessionKey = identitySeat
	if _, err := d.store.UpdateSessionHeartbeat(r); err != nil {
		t.Fatal(err)
	}
	s, err := d.store.GetSession(identitySeat)
	if err != nil {
		t.Fatal(err)
	}
	return s.LastHeartbeat
}

// Every beat moves the arrival, including one that carries no context reading.
func TestEachBeatMovesTheAliveCell(t *testing.T) {
	for name, next := range map[string]api.HeartbeatRequest{
		"a second beat":               {ContextPercent: 2},
		"a beat with context refused": {ContextRefused: true},
	} {
		t.Run(name, func(t *testing.T) {
			d, first := beatThroughStore(t)
			second := beat(t, d, next)
			if !second.After(first) {
				t.Fatalf("second beat %v is not after the first %v", second, first)
			}
			wantCell(t, "alive", aliveRow(t, d), "a heartbeat arrived", second, second.Add(45*time.Second), "heartbeat")
		})
	}
}

// The arrival is kept across a restart of the store, and the daemon that reads
// it did not see it, so it is past its time.
func TestTheArrivalSurvivesReopeningTheStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	d := newHandlerDaemon(t)
	if err := d.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	registerFixture(t, d)
	arrived := beat(t, d, api.HeartbeatRequest{ContextPercent: 1})
	if err := d.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	d.store = api.NewStore()
	if err := d.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.store.CloseBolt() })
	d.startedAt = time.Now().UTC()
	wantCell(t, "alive", aliveRow(t, d), "a heartbeat arrived", arrived, arrived, "heartbeat")
}

// reopenStore closes the daemon's store and loads it again, as a restarted
// daemon does.
func reopenStore(t *testing.T, d *Daemon, path string) {
	t.Helper()
	if err := d.store.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	d.store = api.NewStore()
	if err := d.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.store.CloseBolt() })
}

// The host clock is set back after a seat's last beat. An hour later it reads
// the beat's own window again, and nothing read the register in between.
func TestAClockSetBackDoesNotFreshenAnOldBeat(t *testing.T) {
	d, arrived := beatThroughStore(t)
	// Far past any beat's window by time since boot.
	d.uptimeNow = func() time.Duration { return 100 * 365 * 24 * time.Hour }
	d.watcherNow = func() time.Time { return arrived.Add(20 * time.Second) }
	wantCell(t, "alive", aliveRow(t, d), "a heartbeat arrived", arrived, arrived, "heartbeat")
}

// The same, with the daemon restarted while the clock was behind: it starts
// before the stored beat by its own clock, and never received it.
func TestARestartedDaemonDoesNotTakeAStoredBeatAsReceived(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.bolt")
	d := newHandlerDaemon(t)
	if err := d.store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	registerFixture(t, d)
	arrived := beat(t, d, api.HeartbeatRequest{ContextPercent: 1})
	reopenStore(t, d, path)
	d.startedAt = arrived.Add(-55 * time.Minute)
	d.watcherNow = func() time.Time { return arrived.Add(20 * time.Second) }
	wantCell(t, "alive", aliveRow(t, d), "a heartbeat arrived", arrived, arrived, "heartbeat")
}

// A resume moves the stored beat and leaves the version's time where the beat
// that carried it put it.
func TestAResumeDoesNotMoveTheVersionTime(t *testing.T) {
	d, _ := beatThroughStore(t)
	version := "2.1.200"
	carried := beat(t, d, api.HeartbeatRequest{ContextPercent: 1, HarnessVersion: &version})
	rec := suspend.Record{Since: carried.Add(10 * time.Second)}
	if err := d.applyPause(rec, rec.Since.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, _ := getRegister(t, d)
	got := rowFor(t, rows, identitySeat).HarnessVersion
	wantCell(t, "harness.version", got, "2.1.200", carried, time.Time{}, "statusline")
}

// With no clock for time since boot, a beat's age cannot be told.
func TestAnUnreadableUptimeClockReadsUnmeasured(t *testing.T) {
	d, _ := beatThroughStore(t)
	d.uptimeNow = func() time.Duration { return 0 }
	wantCellUnmeasured(t, "alive", aliveRow(t, d))
}

// A seat made again under the same name has had no beat.
func TestAReplacedSeatStartsWithNoArrival(t *testing.T) {
	d, _ := beatThroughStore(t)
	s, err := d.store.GetSession(identitySeat)
	if err != nil {
		t.Fatal(err)
	}
	next := api.Session{Name: s.Name, Workspace: s.Workspace, Team: s.Team, Role: s.Role, CreatedAt: time.Now().UTC()}
	if err := d.store.DeleteSession(identitySeat); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateSession(&next); err != nil {
		t.Fatal(err)
	}
	wantCellUnmeasured(t, "alive", aliveRow(t, d))
}
