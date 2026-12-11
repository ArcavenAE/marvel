package devchan

// The fixture is reconstructed from an 8-line excerpt, pending a raw 2.1.345
// capture (testdata/README.md). Nothing here sends a key to a real pane: Send
// and Capture are recorders.

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/panestate"
)

const fixture = "testdata/claude-2.1.345-dev-channels.reconstructed.txt"

type rig struct {
	t      *testing.T
	ring   *events.Ring
	a      *Answerer
	sent   []string
	after  string // what Capture returns once a key has gone
	sendEr error
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, ring: events.NewRing(64), after: "> claude is working\n"}
	r.a = New(Deps{
		Events: r.ring,
		Send:   func(p string) error { r.sent = append(r.sent, p); return r.sendEr },
		Capture: func(string) (string, error) {
			return r.after, nil
		},
		Sleep: func(time.Duration) {},
	})
	return r
}

func screen(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func parkedAt(t *testing.T, raw string) panestate.Result {
	t.Helper()
	sets, err := panestate.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := panestate.Normalize("%9", raw)
	if err != nil {
		t.Fatal(err)
	}
	return panestate.Classify(sets, "claude", "2.1.345", rows)
}

func seat(off bool) api.Session {
	rt := api.Runtime{Name: "claude"}
	if off {
		f := false
		rt.FirstRunAnswers = &f
	}
	return api.Session{Workspace: "ws", Name: "seat", PaneID: "%9", State: api.SessionRunning, Runtime: rt}
}

func (r *rig) kinds(k events.Kind) []events.Event {
	return r.ring.Snapshot(events.Filter{Kind: k}, 0)
}

// The pattern set reads the 2.1.345 prompt as parked, as it does at 2.1.310.
func TestThe2_1_345PromptReadsParkedOther(t *testing.T) {
	res := parkedAt(t, screen(t))
	if res.State != panestate.StateParked || res.PatternID != PatternID || res.Reason != "other" {
		t.Fatalf("result = %+v, want parked by %s with reason other", res, PatternID)
	}
}

func TestTheDirectorPromptIsAnsweredOnceAndConfirmed(t *testing.T) {
	r := newRig(t)
	raw := screen(t)
	res := parkedAt(t, raw)
	r.a.Parked(seat(false), raw, res)
	r.a.Parked(seat(false), raw, res) // the next watchdog pass sees the same screen
	if len(r.sent) != 1 || r.sent[0] != "%9" {
		t.Fatalf("sent = %v, want one answer to pane %%9", r.sent)
	}
	evs := r.kinds(events.KindSessionInjected)
	if len(evs) != 1 || evs[0].Severity != events.SeverityInfo ||
		!strings.Contains(evs[0].Message, PatternID) || !strings.Contains(evs[0].Message, "option 1") || !strings.Contains(evs[0].Message, Injector) {
		t.Fatalf("events = %+v, want one info event naming the prompt, option 1 and the injector", evs)
	}
}

func TestAnotherChannelIsNeverAnsweredAndIsSaid(t *testing.T) {
	r := newRig(t)
	raw := strings.ReplaceAll(screen(t), "server:director", "server:other")
	r.a.Parked(seat(false), raw, parkedAt(t, raw))
	if len(r.sent) != 0 {
		t.Fatalf("a key was sent for another channel: %v", r.sent)
	}
	evs := r.kinds(events.KindSessionHarnessState)
	if len(evs) != 1 || evs[0].Severity != events.SeverityWarning || !strings.Contains(evs[0].Message, "not answered") {
		t.Fatalf("events = %+v, want one warning saying the prompt was not answered", evs)
	}
}

func TestARoleThatTurnedFirstRunAnswersOffIsNotAnswered(t *testing.T) {
	r := newRig(t)
	raw := screen(t)
	r.a.Parked(seat(true), raw, parkedAt(t, raw))
	if len(r.sent) != 0 {
		t.Fatalf("a key was sent although first_run_answers = false: %v", r.sent)
	}
	evs := r.kinds(events.KindSessionHarnessState)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "first_run_answers") {
		t.Fatalf("events = %+v, want one event naming first_run_answers", evs)
	}
}

func TestAPromptWithTheCursorOffOptionOneIsNotAnswered(t *testing.T) {
	r := newRig(t)
	raw := strings.Replace(strings.Replace(screen(t), "❯ 1.", "  1.", 1), "    2. Exit", "  ❯ 2. Exit", 1)
	r.a.Parked(seat(false), raw, parkedAt(t, raw))
	if len(r.sent) != 0 {
		t.Fatalf("a key was sent with the cursor on Exit: %v", r.sent)
	}
	if evs := r.kinds(events.KindSessionHarnessState); len(evs) != 1 || !strings.Contains(evs[0].Message, "not answered") {
		t.Fatalf("events = %+v, want one event saying the prompt was not answered", evs)
	}
}

func TestAKeyThatLeavesThePromptUpIsSaidAndNotRepeated(t *testing.T) {
	r := newRig(t)
	raw := screen(t)
	r.after = raw // the screen did not move on
	res := parkedAt(t, raw)
	r.a.Parked(seat(false), raw, res)
	r.a.Parked(seat(false), raw, res)
	if len(r.sent) != 1 {
		t.Fatalf("sent = %v, want one key even though the prompt stayed", r.sent)
	}
	var warned bool
	for _, e := range r.kinds(events.KindSessionHarnessState) {
		warned = warned || (e.Severity == events.SeverityWarning && strings.Contains(e.Message, "still"))
	}
	if !warned {
		t.Fatal("no warning that the prompt was still showing after the key")
	}
}

func TestClearedAllowsTheNextAppearanceToBeAnswered(t *testing.T) {
	r := newRig(t)
	raw := screen(t)
	res := parkedAt(t, raw)
	r.a.Parked(seat(false), raw, res)
	r.a.Cleared(seat(false))
	r.a.Parked(seat(false), raw, res)
	if len(r.sent) != 2 {
		t.Fatalf("sent = %v, want one answer per appearance", r.sent)
	}
}

// "Exactly" means the whole line: a longer channel name, a list of channels and
// a line that merely contains the director line are all left alone.
func TestNearMissesOfTheDirectorLineAreNeverAnswered(t *testing.T) {
	for name, line := range map[string]string{
		"longer name":    "Channels: server:director-x",
		"channel list":   "Channels: server:director, server:other",
		"prefixed":       "Channels: plugin:server:director",
		"list reordered": "Channels: server:other, server:director",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			raw := strings.ReplaceAll(screen(t), "Channels: server:director", line)
			r.a.Parked(seat(false), raw, parkedAt(t, raw))
			if len(r.sent) != 0 {
				t.Fatalf("a key was sent for %q: %v", line, r.sent)
			}
			if evs := r.kinds(events.KindSessionHarnessState); len(evs) != 1 || !strings.Contains(evs[0].Message, "not answered") {
				t.Fatalf("events = %+v, want one event saying the prompt was not answered", evs)
			}
		})
	}
}

// Only a parked verdict from the dev-channels pattern is answered, whatever the
// screen says.
func TestOnlyAParkedDevChannelsVerdictIsAnswered(t *testing.T) {
	raw := screen(t)
	good := parkedAt(t, raw)
	other := good
	other.PatternID = "trust"
	notParked := good
	notParked.State = panestate.StateUnknown
	for name, res := range map[string]panestate.Result{"another pattern": other, "not parked": notParked} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.a.Parked(seat(false), raw, res)
			if len(r.sent) != 0 || len(r.ring.Snapshot(events.Filter{}, 0)) != 0 {
				t.Fatalf("sent %v and %d events for %s", r.sent, len(r.ring.Snapshot(events.Filter{}, 0)), name)
			}
		})
	}
}

func TestAScreenThatIsNotThePromptIsLeftAlone(t *testing.T) {
	r := newRig(t)
	raw := "> hello\n"
	r.a.Parked(seat(false), raw, parkedAt(t, raw))
	if len(r.sent) != 0 || len(r.ring.Snapshot(events.Filter{}, 0)) != 0 {
		t.Fatalf("sent %v and %d events for a screen that is not the prompt", r.sent, len(r.ring.Snapshot(events.Filter{}, 0)))
	}
}

func TestASendErrorIsSaidAndTheKeyIsNotRetried(t *testing.T) {
	r := newRig(t)
	r.sendEr = errors.New("no such pane")
	raw := screen(t)
	res := parkedAt(t, raw)
	r.a.Parked(seat(false), raw, res)
	r.a.Parked(seat(false), raw, res)
	if len(r.sent) != 1 {
		t.Fatalf("sent = %v, want one attempt", r.sent)
	}
	evs := r.kinds(events.KindSessionHarnessState)
	if len(evs) != 1 || evs[0].Severity != events.SeverityWarning || !strings.Contains(evs[0].Message, "no such pane") {
		t.Fatalf("events = %+v, want one warning carrying the send error", evs)
	}
	if got := r.kinds(events.KindSessionInjected); len(got) != 0 {
		t.Fatalf("an inject event was emitted for a key that did not go: %+v", got)
	}
}
