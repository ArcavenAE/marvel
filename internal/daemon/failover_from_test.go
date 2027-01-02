package daemon

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/events"
)

// A move starts only when every live seat of its roles records the home of the
// account it moves from. An apply that changes the primary leaves the record's
// from on an account the seats are not on.
func TestAMoveDoesNotStartWhileASeatIsNotOnFrom(t *testing.T) {
	for _, tc := range []struct {
		name, home string
		unknown    bool
	}{
		{"another login", "/logins/c", false},
		{"none recorded", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newRunFixture(t)
			x.f.unknown = tc.unknown
			x.f.seat("builder", "builder-g1-1", tc.home)
			x.run(3)
			if got := x.d.store.ListFailoverMoves(); len(got) != 0 {
				t.Errorf("moves = %+v, want none started", got)
			}
			if len(x.f.calls) != 0 {
				t.Errorf("calls = %v, want no seat asked or shifted", x.f.calls)
			}
			var said []string
			for _, ev := range x.d.events.Snapshot(events.Filter{}, 0) {
				if strings.Contains(ev.Message, "builder-g1-1") && strings.Contains(ev.Message, "role builder") {
					said = append(said, ev.Message)
				}
			}
			if len(said) != 1 {
				t.Errorf("events naming the role and seat = %q, want one however many ticks", said)
			}
		})
	}
}
