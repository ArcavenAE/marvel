package register

import "time"

// BeatValidFor is how long a heartbeat holds (docs/design/seat-register.md
// section 4, alive).
const BeatValidFor = 45 * time.Second

// The sources of the cells read from the session record and the daemon.
const (
	sourceSessionStore = "session-store"
	sourceDaemonHost   = "daemon-host"
	sourceStatusline   = "statusline"
	sourceHeartbeat    = "heartbeat"
)

// beatArrived is all the alive cell says: a beat came, not that a turn ran.
const beatArrived = "a heartbeat arrived"

// Held is what the daemon already holds for a seat. An empty value, or one
// with no time of its own, leaves its cell unmeasured.
type Held struct {
	Role, Team, Harness string
	// Since is when the session record was made, the time of the three above.
	Since time.Time
	// Host is the daemon's own host name, read at HostAt.
	Host   string
	HostAt time.Time
	// Version is the harness version a beat carried at VersionAt. Its time is
	// that beat's and it does not expire.
	Version   string
	VersionAt time.Time
	// Beat is the last heartbeat; DaemonStart is when this daemon started.
	Beat, DaemonStart time.Time
	// BeatLapsed says the wall clock would read Beat as fresh, but it is not
	// one this daemon received in the last BeatValidFor of time since boot.
	BeatLapsed bool
}

// heldCell is a standing cell: a value and its time, with no expiry.
func heldCell(value string, at time.Time, source string) Cell {
	if value == "" || at.IsZero() {
		return unmeasured()
	}
	return Cell{Value: value, ObservedAt: at, Source: source}
}

// aliveCell is the last beat, good for BeatValidFor. A lapsed beat, or one from
// before this daemon started, is past its time at once.
func aliveCell(beat, daemonStart time.Time, lapsed bool) Cell {
	c := heldCell(beatArrived, beat, sourceHeartbeat)
	if c.Value == "" {
		return c
	}
	c.ValidUntil = beat.Add(BeatValidFor)
	if lapsed || beat.Before(daemonStart) {
		c.ValidUntil = beat
	}
	return c
}
