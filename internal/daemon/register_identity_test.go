package daemon

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/register"
)

const identitySeat = "regws/squad-worker-g1-0"

// identityRow is the fixture worker's row after mutate has set what the daemon
// holds on its session record.
func identityRow(t *testing.T, started time.Time, mutate func(*api.Session)) register.Row {
	t.Helper()
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	d.startedAt = started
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
	row := identityRow(t, now.Add(-2*time.Hour), func(s *api.Session) {
		s.CreatedAt, s.LastHeartbeat = created, beat
		s.Role, s.Team, s.Host = "worker", "squad", "node-a"
		s.Runtime.Name = "claude"
		s.HarnessVersion, s.HarnessVersionAt = "2.1.200", read
		s.PaneID = "%7"
	})
	never := time.Time{}
	wantCell(t, "role", row.Role, "worker", created, never, "session-store")
	wantCell(t, "team", row.Team, "squad", created, never, "session-store")
	wantCell(t, "harness", row.Harness, "claude", created, never, "session-store")
	wantCell(t, "host", row.Host, "node-a", created, never, "session-store")
	wantCell(t, "harness.version", row.HarnessVersion, "2.1.200", read, never, "statusline")
	wantCell(t, "alive", row.Alive, "a heartbeat arrived", beat, beat.Add(45*time.Second), "heartbeat")
	// A pane id says which pane, not that it was seen at any time.
	wantCellUnmeasured(t, "pane.alive", row.PaneAlive)
}

// A cell with nothing held stays unmeasured.
func TestRegisterLeavesUnheldCellsUnmeasured(t *testing.T) {
	now := time.Now().UTC()
	row := identityRow(t, now.Add(-time.Hour), func(s *api.Session) {
		s.CreatedAt = now.Add(-time.Minute)
		s.LastHeartbeat, s.Host, s.Runtime.Name = time.Time{}, "", ""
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
	row := identityRow(t, now.Add(-2*time.Second), func(s *api.Session) { s.LastHeartbeat = beat })
	wantCell(t, "alive", row.Alive, "a heartbeat arrived", beat, beat, "heartbeat")
}
