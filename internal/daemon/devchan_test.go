package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/devchan"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/panestate"
)

// The real sender, through a fake driver: exactly one SendKeys call, Enter and
// nothing else. A digit, an arrow or a second call fails this.
func TestDevChannelsSenderSendsExactlyOneEnter(t *testing.T) {
	t.Parallel()
	fake := &fakeKeys{}
	if err := devChannelsSender(fake)("%9"); err != nil {
		t.Fatal(err)
	}
	want := sendCall{pane: "%9", text: "", literal: true, enter: true}
	if len(fake.calls) != 1 || fake.calls[0] != want {
		t.Fatalf("calls = %+v, want exactly [%+v]", fake.calls, want)
	}
}

// A quiet claude 2.1.345 seat at the director prompt is answered once through the
// watchdog, and a later pass over the same screen does not answer again. The
// screen is the reconstructed fixture (internal/devchan/testdata/README.md).
func TestWatchdogAnswersTheDirectorPromptOnce(t *testing.T) {
	sets, err := panestate.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../devchan/testdata/claude-2.1.345-dev-channels.reconstructed.txt")
	if err != nil {
		t.Fatal(err)
	}
	r := newWDRig(t)
	r.w.sets = sets
	p := r.seat("a", "claude", "2.1.345", 11*time.Minute, 0)
	p.screen = string(raw)
	var sent []string
	r.w.answer = devchan.New(devchan.Deps{
		Events:  r.ring,
		Send:    func(pane string) error { sent = append(sent, pane); return nil },
		Capture: func(string) (string, error) { return "> working\n", nil },
		Sleep:   func(time.Duration) {},
	})
	r.w.Once()
	r.now = r.now.Add(11 * time.Minute)
	r.w.Once()
	if len(sent) != 1 || sent[0] != "%a" {
		t.Fatalf("sent = %v, want one answer to pane %%a", sent)
	}
	if hs := r.get("a").HarnessState; hs == nil || hs.State != api.HarnessStateParked {
		t.Fatalf("harness state = %+v, want parked", hs)
	}
	if evs := r.kinds(events.KindSessionInjected); len(evs) != 1 {
		t.Fatalf("inject events = %+v, want one", evs)
	}
}

// The prompt of another channel still parks the seat and is never answered.
func TestWatchdogParksAnotherChannelAndDoesNotAnswer(t *testing.T) {
	sets, err := panestate.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../devchan/testdata/claude-2.1.345-dev-channels.reconstructed.txt")
	if err != nil {
		t.Fatal(err)
	}
	r := newWDRig(t)
	r.w.sets = sets
	p := r.seat("a", "claude", "2.1.345", 11*time.Minute, 0)
	p.screen = string(raw)
	p.screen = strings.ReplaceAll(p.screen, "server:director", "server:other")
	var sent []string
	r.w.answer = devchan.New(devchan.Deps{
		Events:  r.ring,
		Send:    func(pane string) error { sent = append(sent, pane); return nil },
		Capture: func(string) (string, error) { return "", nil },
		Sleep:   func(time.Duration) {},
	})
	r.w.Once()
	if len(sent) != 0 {
		t.Fatalf("a key was sent for another channel: %v", sent)
	}
	if hs := r.get("a").HarnessState; hs == nil || hs.State != api.HarnessStateParked {
		t.Fatalf("harness state = %+v, want parked so the event is raised", hs)
	}
}
