package daemon

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/panestate"
)

const blPermissionYAML = `id: may
version: 1
harness: claude
harness_version: 2.1.283
state: parked
reason: permission
sample_width: 80
var_runes: 40
rows:
  - "May this command run?"
  - "Command: {{var}}"
  - " 1. Allow   2. Refuse"
`

const blPermissionScreen = "chat above\nMay this command run?\nCommand: something\n 1. Allow   2. Refuse\n"

func (r *wdRig) causes() []api.BlockedCause {
	if b := r.get("a").Blocked; b != nil {
		return b.Causes
	}
	return nil
}

func (r *wdRig) screenFed() bool {
	b := r.get("a").Blocked
	return b != nil && slices.Contains(b.Fed, api.BlockedFromScreen)
}

func (r *wdRig) edges() (blocked, unblocked int) {
	return len(r.kinds(events.KindSessionBlocked)), len(r.kinds(events.KindSessionUnblocked))
}

func (r *wdRig) wantEdges(blocked, unblocked int) {
	r.t.Helper()
	if b, u := r.edges(); b != blocked || u != unblocked {
		r.t.Fatalf("session.blocked = %d and session.unblocked = %d, want %d and %d", b, u, blocked, unblocked)
	}
}

// quiet moves past the capture window, so the next pass reads the pane again.
func (r *wdRig) quiet() { r.now = r.now.Add(11 * time.Minute) }

// trustSeat is a seat held at the trust prompt, after the pass that saw it.
func trustSeat(t *testing.T) (*wdRig, *wdPane) {
	t.Helper()
	r := parkedRig(t)
	p := r.seat("a", "claude", "2.1.283", 11*time.Minute, 0)
	p.screen = wdParkedScreen
	r.w.Once()
	c := r.causes()
	if len(c) != 1 || c[0].Kind != api.BlockedDialog || c[0].Source != api.BlockedFromScreen || c[0].Reason != "trust" || !c[0].Since.Equal(r.now) {
		t.Fatalf("causes = %+v, want one trust dialog from the screen since now", c)
	}
	return r, p
}

func TestAScreenDialogBlocksOnceAndClears(t *testing.T) {
	r, p := trustSeat(t)
	r.withPattern("2.1.283", blPermissionYAML)
	since := r.now
	r.quiet()
	r.w.Once()
	if c := r.causes(); len(c) != 1 || !c[0].Since.Equal(since) {
		t.Fatalf("causes = %+v, want the same one with its first since", c)
	}
	r.wantEdges(1, 0)
	r.quiet()
	p.screen = "> \n"
	r.w.Once()
	if c := r.causes(); len(c) != 0 || !r.screenFed() {
		t.Fatalf("causes = %+v, fed = %v, want none on a screen that is still read", c, r.screenFed())
	}
	r.wantEdges(1, 1)
}

func TestTrustThenPermissionIsOneBlock(t *testing.T) {
	r, p := trustSeat(t)
	sets, err := panestate.Load(fstest.MapFS{"claude/2.1.283/may.yaml": {Data: []byte(blPermissionYAML)}}, ".")
	if err != nil {
		t.Fatal(err)
	}
	r.w.sets = append(r.w.sets, sets...)
	r.quiet()
	p.screen = blPermissionScreen
	r.w.Once()
	if c := r.causes(); len(c) != 1 || c[0].Reason != "permission" || !c[0].Since.Equal(r.now) {
		t.Fatalf("causes = %+v, want a permission dialog since the second pass", c)
	}
	r.wantEdges(1, 0)
}

func TestAnUnreadScreenChangesNothing(t *testing.T) {
	r, p := trustSeat(t)
	r.quiet()
	p.capErr = errors.New("no capture")
	r.w.Once()
	if c := r.causes(); len(c) != 1 {
		t.Fatalf("causes = %+v, want the trust cause to stand", c)
	}
	r.wantEdges(1, 0)
}

func TestAVersionWithoutAParkedPatternIsNotMeasurable(t *testing.T) {
	t.Run("the version changes under a standing cause", func(t *testing.T) {
		r, p := trustSeat(t)
		r.quiet()
		p.command = "2.1.999"
		r.w.Once()
		if c := r.causes(); len(c) != 0 || r.screenFed() {
			t.Fatalf("causes = %+v, fed = %v, want neither", c, r.screenFed())
		}
		r.wantEdges(1, 1)
	})
	t.Run("only a logged-out pattern covers it", func(t *testing.T) {
		full := fullRig(t)
		full.seat("a", "claude", "2.1.283", 11*time.Minute, 0).screen = "> \n"
		full.w.Once()
		if !full.screenFed() {
			t.Fatal("control: a version with both dialog patterns must read as fed")
		}
		only := newWDRig(t)
		p := only.seat("a", "claude", "2.1.283", 11*time.Minute, 0)
		p.screen = "> \n"
		only.w.Once()
		if only.screenFed() || p.caps != 1 {
			t.Fatalf("fed = %v after %d captures, want a read screen that is not fed", only.screenFed(), p.caps)
		}
	})
}

func TestTheEndOfABlockedSeatUnblocksOnce(t *testing.T) {
	t.Run("the session ends", func(t *testing.T) {
		r, _ := trustSeat(t)
		if err := r.store.UpdateSession("ws/a", func(s *api.Session) error { s.State = api.SessionSucceeded; return nil }); err != nil {
			t.Fatal(err)
		}
		r.w.Once()
		r.w.Once()
		if c := r.causes(); len(c) != 0 {
			t.Fatalf("causes = %+v, want none", c)
		}
		r.wantEdges(1, 1)
	})
	t.Run("the seat is removed and replaced under one key", func(t *testing.T) {
		r, _ := trustSeat(t)
		if err := r.store.DeleteSession("ws/a"); err != nil {
			t.Fatal(err)
		}
		r.wantEdges(1, 1)
		p := r.seat("a", "claude", "2.1.283", 11*time.Minute, 0)
		p.screen = "> \n"
		r.w.Once()
		if c := r.causes(); len(c) != 0 {
			t.Fatalf("causes = %+v on the replacing seat, want none", c)
		}
		r.wantEdges(1, 1)
	})
}

// An adopted seat, or one a restarted daemon reads again, has no record and gets
// one from its screen, with a new since.
func TestARecordlessSeatIsDerivedAgainFromItsScreen(t *testing.T) {
	r, p := trustSeat(t)
	r.quiet()
	next := newWatchdog(r.store, r.ring, r.w.sets, 10*time.Minute)
	next.now, next.readPane, next.capture = r.w.now, r.w.readPane, r.w.capture
	if err := r.store.UpdateSession("ws/a", func(s *api.Session) error { s.Blocked = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	p.screen = wdParkedScreen
	next.Once()
	if c := r.causes(); len(c) != 1 || !c[0].Since.Equal(r.now) {
		t.Fatalf("causes = %+v, want the cause derived again since now", c)
	}
	r.wantEdges(2, 0)
}

func devchanPrompt(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../devchan/testdata/claude-2.1.345-dev-channels.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheDevChannelsPromptBlocksOnlyIfItOutlivesTheAnswer(t *testing.T) {
	// after is what a capture returns once the key has gone.
	run := func(t *testing.T, after func(prompt string) (string, error), old bool) (*devchanWire, []api.BlockedCause) {
		d := newDevchanWire(t)
		prompt := devchanPrompt(t)
		d.promptSeat()
		pane := d.panes["%a"]
		d.w.capture = func(string) (string, error) {
			pane.caps++
			if len(*d.sent) > 0 {
				return after(prompt)
			}
			return pane.screen, nil
		}
		if old {
			if err := d.store.UpdateSession("ws/a", func(s *api.Session) error {
				s.Blocked = &api.Blocked{Causes: []api.BlockedCause{{Kind: api.BlockedDialog, Source: api.BlockedFromScreen, Reason: "trust", Pattern: "ask"}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		d.w.Once()
		if len(*d.sent) != 1 {
			t.Fatalf("sent = %v, want one answer", *d.sent)
		}
		return d, d.causes()
	}
	t.Run("still showing", func(t *testing.T) {
		d, c := run(t, func(p string) (string, error) { return p, nil }, false)
		if len(c) != 1 || c[0].Reason != "other" {
			t.Fatalf("causes = %+v, want the prompt as a dialog", c)
		}
		d.wantEdges(1, 0)
	})
	t.Run("answered", func(t *testing.T) {
		d, c := run(t, func(string) (string, error) { return "> \n", nil }, false)
		if len(c) != 0 || d.screenFed() {
			t.Fatalf("causes = %+v, fed = %v, want no cause, and no fed screen on this version", c, d.screenFed())
		}
		d.wantEdges(0, 0)
	})
	t.Run("unreadable after the answer", func(t *testing.T) {
		d, c := run(t, func(string) (string, error) { return "", errors.New("no capture") }, true)
		if len(c) != 1 || !strings.EqualFold(c[0].Reason, "trust") || d.screenFed() {
			t.Fatalf("causes = %+v, fed = %v, want the older cause to stand on a screen not fed", c, d.screenFed())
		}
	})
}
