package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/register"
)

const identitySeat = "regws/squad-worker-g1-0"

// identityRow is the fixture worker's row after mutate has set what the daemon
// holds on its session record.
func identityRow(t *testing.T, started time.Time, hostName string, mutate func(*api.Session)) register.Row {
	t.Helper()
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	d.startedAt = started
	d.readHostName = nil
	if hostName != "" {
		d.readHostName = func() (string, error) { return hostName, nil }
	}
	if err := d.store.UpdateSession(identitySeat, func(s *api.Session) error {
		mutate(s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, _ := getRegister(t, d)
	return rowFor(t, rows, identitySeat)
}

func wantCell(t *testing.T, name string, got register.Cell, value string, observed, until time.Time, source string) {
	t.Helper()
	if got.Value != value || !got.ObservedAt.Equal(observed) || !got.ValidUntil.Equal(until) || got.Source != source {
		t.Errorf("%s = %+v, want value %q observed %v valid_until %v source %q", name, got, value, observed, until, source)
	}
}

func wantCellUnmeasured(t *testing.T, name string, got register.Cell) {
	t.Helper()
	wantCell(t, name, got, "", time.Time{}, time.Time{}, register.SourceUnmeasured)
}

// Each cell held on the session record carries its value, time and source.
func TestRegisterCarriesTheSessionRecordsCells(t *testing.T) {
	now := time.Now().UTC()
	created, beat, read := now.Add(-time.Hour), now.Add(-5*time.Second), now.Add(-9*time.Second)
	row := identityRow(t, now.Add(-2*time.Hour), "Node-A.example.net", func(s *api.Session) {
		s.CreatedAt, s.HeartbeatArrivedAt = created, beat
		s.ArrivalUptime = api.Uptime() // received by this daemon
		s.Role, s.Team = "worker", "squad"
		s.Runtime.Name = "claude"
		s.HarnessVersion, s.HarnessVersionAt = "2.1.200", read
		s.PaneID = "%7"
	})
	never := time.Time{}
	wantCell(t, "role", row.Role, "worker", created, never, "session-store")
	wantCell(t, "team", row.Team, "squad", created, never, "session-store")
	wantCell(t, "harness", row.Harness, "claude", created, never, "session-store")
	// The host is the daemon's own, read when the row is built.
	if row.Host.Value != "node-a" || row.Host.Source != "daemon-host" || !row.Host.ValidUntil.IsZero() ||
		row.Host.ObservedAt.Before(now.Add(-time.Second)) || row.Host.ObservedAt.After(time.Now().Add(time.Second)) {
		t.Errorf("host = %+v, want node-a from daemon-host, observed now", row.Host)
	}
	wantCell(t, "harness.version", row.HarnessVersion, "2.1.200", read, never, "statusline")
	wantCell(t, "alive", row.Alive, "a heartbeat arrived", beat, beat.Add(45*time.Second), "heartbeat")
	// A pane id says which pane, not that it was seen: the fixture has no tmux
	// session to list, so there is no reading.
	wantCell(t, "pane.alive", row.PaneAlive, "", never, never, register.ReasonTmuxUnread)
}

// A cell with nothing held stays unmeasured.
func TestRegisterLeavesUnheldCellsUnmeasured(t *testing.T) {
	now := time.Now().UTC()
	row := identityRow(t, now.Add(-time.Hour), "", func(s *api.Session) {
		s.CreatedAt = now.Add(-time.Minute)
		s.HeartbeatArrivedAt, s.Runtime.Name = time.Time{}, ""
		s.HarnessVersion, s.HarnessVersionAt = "", time.Time{}
	})
	for name, c := range map[string]register.Cell{
		"harness": row.Harness, "host": row.Host, "harness.version": row.HarnessVersion,
		"alive": row.Alive, "pane.alive": row.PaneAlive,
	} {
		wantCellUnmeasured(t, name, c)
	}
	if row.Role.Value != "worker" || row.Team.Value != "squad" {
		t.Errorf("role %+v team %+v, want the record's own", row.Role, row.Team)
	}
}

// A beat older than this daemon is already expired, even inside 45 seconds:
// the daemon did not see it arrive.
func TestABeatFromBeforeTheDaemonStartedIsExpired(t *testing.T) {
	now := time.Now().UTC()
	beat := now.Add(-10 * time.Second)
	row := identityRow(t, now.Add(-2*time.Second), "", func(s *api.Session) { s.HeartbeatArrivedAt = beat })
	wantCell(t, "alive", row.Alive, "a heartbeat arrived", beat, beat, "heartbeat")
}

// A beat this daemon saw, now more than 45 seconds old, is past its time.
func TestAnOldBeatIsExpired(t *testing.T) {
	now := time.Now().UTC()
	beat := now.Add(-2 * time.Minute)
	row := identityRow(t, now.Add(-time.Hour), "", func(s *api.Session) { s.HeartbeatArrivedAt = beat })
	wantCell(t, "alive", row.Alive, "a heartbeat arrived", beat, beat.Add(45*time.Second), "heartbeat")
	if !row.Alive.ValidUntil.Before(now) {
		t.Errorf("valid_until %v is not past", row.Alive.ValidUntil)
	}
}

// No cell gets a time the record does not hold, and no empty value is shown.
func TestNoCellInventsATime(t *testing.T) {
	now := time.Now().UTC()
	t.Run("no creation time", func(t *testing.T) {
		row := identityRow(t, now.Add(-time.Hour), "", func(s *api.Session) {
			s.CreatedAt, s.Runtime.Name = time.Time{}, "claude"
		})
		wantCellUnmeasured(t, "role", row.Role)
		wantCellUnmeasured(t, "team", row.Team)
		wantCellUnmeasured(t, "harness", row.Harness)
	})
	t.Run("empty role and team", func(t *testing.T) {
		row := identityRow(t, now.Add(-time.Hour), "", func(s *api.Session) {
			s.CreatedAt, s.Runtime.Name = now.Add(-time.Minute), "claude"
			s.Role, s.Team = "", ""
		})
		wantCellUnmeasured(t, "role", row.Role)
		wantCellUnmeasured(t, "team", row.Team)
		if row.Harness.Value != "claude" {
			t.Errorf("harness = %+v, want the record's own", row.Harness)
		}
	})
	t.Run("a version with no read time", func(t *testing.T) {
		row := identityRow(t, now.Add(-time.Hour), "", func(s *api.Session) {
			s.HarnessVersion, s.HarnessVersionAt = "2.1.200", time.Time{}
		})
		wantCellUnmeasured(t, "harness.version", row.HarnessVersion)
	})
}

// A host name that cannot be read, or reads empty, leaves the cell unmeasured.
func TestNoHostNameLeavesHostUnmeasured(t *testing.T) {
	for name, read := range map[string]func() (string, error){
		"error": func() (string, error) { return "node-a", errors.New("no name") },
		"empty": func() (string, error) { return "", nil },
	} {
		t.Run(name, func(t *testing.T) {
			d := newHandlerDaemon(t)
			registerFixture(t, d)
			d.readHostName = read
			rows, _ := getRegister(t, d)
			wantCellUnmeasured(t, "host", rowFor(t, rows, identitySeat).Host)
		})
	}
}
