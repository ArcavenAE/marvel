package daemon

import (
	"errors"
	"os"
	"strings"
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

// The second look returns what was read before along with an error: the error
// wins.
func TestWatchdogSendsNoKeyWhenTheScreenChangesBeforeItCannotBeRead(t *testing.T) {
	r, p, sent := secondLookRig(t)
	prompt := p.screen
	reads := 0
	r.w.capture = func(string) (string, error) {
		reads++
		if reads == 2 {
			return prompt, errors.New("no pane")
		}
		return prompt, nil
	}
	r.w.Once()
	if len(*sent) != 0 {
		t.Fatalf("sent = %v, want no key when the second capture fails", *sent)
	}
}

func TestWatchdogSendsNoKeyWhenTheVersionChangesBeforeItCannotBeRead(t *testing.T) {
	r, _, sent := secondLookRig(t)
	reads := 0
	r.w.readPane = func(string) (string, int, error) {
		reads++
		if reads > 1 {
			return "2.1.345", 120, errors.New("no pane")
		}
		return "2.1.345", 120, nil
	}
	r.w.Once()
	if len(*sent) != 0 {
		t.Fatalf("sent = %v, want no key when the second pane read fails", *sent)
	}
}

// The channel line and the cursor still pass, and the screen is no longer the
// prompt: the second look classifies again and does not reuse the first verdict.
func TestWatchdogSendsNoKeyWhenTheScreenChangesBeforeItStopsMatching(t *testing.T) {
	r, p, sent := secondLookRig(t)
	prompt := p.screen
	altered := strings.Replace(prompt, "enter to confirm", "enter to continue", 1)
	if altered == prompt {
		t.Fatal("the fixture has no footer row to alter")
	}
	reads := 0
	r.w.capture = func(string) (string, error) {
		reads++
		if reads == 2 {
			return altered, nil
		}
		return prompt, nil
	}
	r.w.Once()
	if len(*sent) != 0 {
		t.Fatalf("sent = %v, want no key for a screen that no longer matches", *sent)
	}
}
