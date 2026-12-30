package devchan

import (
	"errors"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/panestate"
)

// parked hands the answer a second look that finds the screen unchanged.
func (r *rig) parked(s api.Session, raw string, res panestate.Result) {
	r.a.Parked(s, raw, res, func() (string, panestate.Result, error) { return raw, res, nil })
}

func looks(screen string, res panestate.Result, err error) Look {
	return func() (string, panestate.Result, error) { return screen, res, err }
}

func TestAScreenThatChangedBeforeTheKeyGetsNoKey(t *testing.T) {
	raw := screen(t)
	good := parkedAt(t, raw)
	other := strings.ReplaceAll(raw, "server:director", "server:other")
	moved := strings.ReplaceAll(strings.ReplaceAll(raw, "\u276f 1.", "  1."), "    2.", "  \u276f 2.")
	gone := "> claude is working\n"
	low := good
	low.Confidence = panestate.ConfLow
	another := good
	another.PatternID = "another-prompt"
	notParked := good
	notParked.State = panestate.StateLoggedOut
	for name, again := range map[string]Look{
		"the prompt is gone":          looks(gone, parkedAt(t, gone), nil),
		"the channel changed":         looks(other, parkedAt(t, other), nil),
		"the cursor moved":            looks(moved, good, nil),
		"the match is not a full one": looks(raw, low, nil),
		"the screen cannot be read":   looks("", panestate.Result{}, errors.New("no pane")),
		"another prompt matches":      looks(raw, another, nil),
		"the seat is not parked":      looks(raw, notParked, nil),
		"there is no second look":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.a.Parked(seat(false), raw, good, again)
			if len(r.sent) != 0 {
				t.Fatalf("a key was sent after the second look: %v", r.sent)
			}
			evs := r.kinds(events.KindSessionHarnessState)
			if len(evs) != 1 || evs[0].Severity != events.SeverityWarning || !strings.Contains(evs[0].Message, "second look") {
				t.Fatalf("events = %+v, want one warning that names the second look", evs)
			}
			if name == "the screen cannot be read" && !strings.Contains(evs[0].Message, "no pane") {
				t.Errorf("warning = %q, want it to say why", evs[0].Message)
			}
		})
	}
}

func TestAnUnchangedScreenIsReadTwiceAndGetsExactlyOneKey(t *testing.T) {
	r := newRig(t)
	raw := screen(t)
	res := parkedAt(t, raw)
	read := 0
	again := func() (string, panestate.Result, error) {
		read++
		if len(r.sent) != 0 {
			t.Error("the second look came after the key")
		}
		return raw, res, nil
	}
	r.a.Parked(seat(false), raw, res, again)
	r.a.Parked(seat(false), raw, res, again)
	if read != 1 || len(r.sent) != 1 {
		t.Fatalf("second looks = %d, keys = %v, want one of each", read, r.sent)
	}
}

// A refusal on the second look does not mark the seat as answered: a prompt that
// is still there on a later pass is answered then.
func TestAPromptRefusedOnTheSecondLookIsTriedAgain(t *testing.T) {
	r := newRig(t)
	raw := screen(t)
	res := parkedAt(t, raw)
	r.a.Parked(seat(false), raw, res, looks("", panestate.Result{}, errors.New("no pane")))
	if len(r.sent) != 0 {
		t.Fatalf("a key was sent although the screen could not be read: %v", r.sent)
	}
	r.parked(seat(false), raw, res)
	if len(r.sent) != 1 {
		t.Fatalf("sent = %v, want one answer on the later pass", r.sent)
	}
}
