package devchan

import (
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/events"
)

// Exactly one Channels line is answered. Two lines are refused whichever one
// reads as the director's, so a change that takes the first or the last of them
// fails here.
func TestTwoChannelsLinesAreNeverAnswered(t *testing.T) {
	const one = "  Channels: server:director\n"
	for name, lines := range map[string]string{
		"director then other": one + "  Channels: server:other\n",
		"other then director": "  Channels: server:other\n" + one,
		"director twice":      one + one,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			raw := screen(t)
			if !strings.Contains(raw, one) {
				t.Fatalf("the capture has no %q line to double", one)
			}
			raw = strings.Replace(raw, one, lines, 1)
			r.a.Parked(seat(false), raw, parkedAt(t, raw))
			if len(r.sent) != 0 {
				t.Fatalf("a key was sent for two Channels lines: %v", r.sent)
			}
			if evs := r.kinds(events.KindSessionHarnessState); len(evs) != 1 || !strings.Contains(evs[0].Message, "not answered") {
				t.Fatalf("events = %+v, want one event saying the prompt was not answered", evs)
			}
		})
	}
}
