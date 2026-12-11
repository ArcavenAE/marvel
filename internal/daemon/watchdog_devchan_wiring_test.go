package daemon

// The daemon's wiring of the development-channels answer, pinned where a change
// that drops it would otherwise pass: startWatchdog arms the answer, the
// watchdog's clear ends an appearance, and a seat that comes back under the
// same key is answered again.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/devchan"
	"github.com/arcavenae/marvel/internal/panestate"
)

type devchanWire struct {
	*wdRig
	sent *[]string
}

func newDevchanWire(t *testing.T) *devchanWire {
	t.Helper()
	sets, err := panestate.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	r := newWDRig(t)
	r.w.sets = sets
	sent := &[]string{}
	r.w.answer = devchan.New(devchan.Deps{
		Events:  r.ring,
		Send:    func(pane string) error { *sent = append(*sent, pane); return nil },
		Capture: func(string) (string, error) { return "> working\n", nil },
		Sleep:   func(time.Duration) {},
	})
	return &devchanWire{wdRig: r, sent: sent}
}

func (d *devchanWire) promptSeat() {
	d.t.Helper()
	raw, err := os.ReadFile("../devchan/testdata/claude-2.1.345-dev-channels.txt")
	if err != nil {
		d.t.Fatal(err)
	}
	p := d.seat("a", "claude", "2.1.345", 11*time.Minute, 0)
	p.screen = string(raw)
}

func TestStartWatchdogArmsTheDevChannelsAnswer(t *testing.T) {
	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.startWatchdog(ctx)
	t.Cleanup(func() { cancel(); d.wg.Wait() })
	if d.watchdog == nil || d.watchdog.answer == nil {
		t.Fatalf("startWatchdog left the development-channels answer unset: %+v", d.watchdog)
	}
}

// A seat whose session ends has its appearance cleared by the watchdog, so the
// next prompt of the seat is answered.
func TestAnEndedSeatsNextPromptIsAnsweredAgain(t *testing.T) {
	d := newDevchanWire(t)
	d.promptSeat()
	d.w.Once()
	if len(*d.sent) != 1 {
		t.Fatalf("sent = %v, want one answer", *d.sent)
	}
	end := func(state api.SessionState) {
		if err := d.store.UpdateSession("ws/a", func(s *api.Session) error { s.State = state; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	end(api.SessionSucceeded)
	d.w.Once() // the watchdog sees the session end and clears it
	end(api.SessionRunning)
	d.w.Once()
	if len(*d.sent) != 2 {
		t.Fatalf("sent = %v, want a second answer once the session ended and came back", *d.sent)
	}
}

// A session deleted and recreated under the same key, with no pass between, is a
// new seat: the earlier answer does not stand for it. And one the watchdog did not
// see for a pass is forgotten even if it comes back with the same fields.
func TestARecreatedSeatUnderTheSameKeyIsAnsweredAgain(t *testing.T) {
	t.Run("recreated between two passes", func(t *testing.T) {
		d := newDevchanWire(t)
		d.promptSeat()
		d.w.Once()
		if err := d.store.DeleteSession("ws/a"); err != nil {
			t.Fatal(err)
		}
		d.now = d.now.Add(11 * time.Minute) // past the capture window of the key
		d.promptSeat()                      // a new session under ws/a, created later
		d.w.Once()
		if len(*d.sent) != 2 {
			t.Fatalf("sent = %v, want one answer for each seat", *d.sent)
		}
	})
	t.Run("unseen for a pass, then back with the same fields", func(t *testing.T) {
		d := newDevchanWire(t)
		d.promptSeat()
		d.w.Once()
		if err := d.store.DeleteSession("ws/a"); err != nil {
			t.Fatal(err)
		}
		d.w.Once() // the pass in which the seat is gone
		d.promptSeat()
		d.w.Once()
		if len(*d.sent) != 2 {
			t.Fatalf("sent = %v, want one answer for each seat", *d.sent)
		}
	})
}
