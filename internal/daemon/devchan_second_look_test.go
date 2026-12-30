package daemon

import (
	"os"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/devchan"
	"github.com/arcavenae/marvel/internal/panestate"
)

// secondLookRig is a claude 2.1.345 seat held at the real prompt, with the
// answer wired to the watchdog.
func secondLookRig(t *testing.T) (*wdRig, *wdPane, *[]string) {
	t.Helper()
	sets, err := panestate.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../devchan/testdata/claude-2.1.345-dev-channels.txt")
	if err != nil {
		t.Fatal(err)
	}
	r := newWDRig(t)
	r.w.sets = sets
	p := r.seat("a", "claude", "2.1.345", 11*time.Minute, 0)
	p.screen = string(raw)
	sent := &[]string{}
	r.w.answer = devchan.New(devchan.Deps{
		Events:  r.ring,
		Send:    func(pane string) error { *sent = append(*sent, pane); return nil },
		Capture: func(string) (string, error) { return "> working\n", nil },
		Sleep:   func(time.Duration) {},
	})
	return r, p, sent
}

func TestWatchdogSendsNoKeyWhenTheScreenChangesBeforeIt(t *testing.T) {
	r, p, sent := secondLookRig(t)
	prompt := p.screen
	reads := 0
	r.w.capture = func(string) (string, error) {
		reads++
		if reads == 2 {
			return "> working\n", nil
		}
		return prompt, nil
	}
	r.w.Once()
	if len(*sent) != 0 {
		t.Fatalf("sent = %v, want no key for a screen that changed", *sent)
	}
	r.now = r.now.Add(11 * time.Minute)
	r.w.Once()
	if len(*sent) != 1 {
		t.Fatalf("sent = %v, want one answer once the prompt holds still", *sent)
	}
}

func TestWatchdogSendsNoKeyWhenTheVersionChangesBeforeIt(t *testing.T) {
	r, _, sent := secondLookRig(t)
	reads := 0
	r.w.readPane = func(string) (string, int, error) {
		reads++
		if reads > 1 {
			return "2.1.358", 120, nil
		}
		return "2.1.345", 120, nil
	}
	r.w.Once()
	if len(*sent) != 0 {
		t.Fatalf("sent = %v, want no key once another version holds the pane", *sent)
	}
}
