package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/devchan"
)

// A look that gave no verdict leaves the screen not fed and the cause standing.
func TestALookWithNoVerdictIsNotFedAndKeepsTheCause(t *testing.T) {
	for name, fault := range map[string]func(*wdRig, *wdPane){
		"the capture fails":        func(_ *wdRig, p *wdPane) { p.capErr = errors.New("no capture") },
		"the screen has an escape": func(_ *wdRig, p *wdPane) { p.screen = "\x1b[1m> \n" },
		"the pane cannot be read":  func(r *wdRig, _ *wdPane) { delete(r.panes, "%a") },
		"the harness is not in front": func(_ *wdRig, p *wdPane) {
			p.command = "zsh"
		},
		"the block matches in part": func(_ *wdRig, p *wdPane) {
			p.screen = "chat above\nDo you trust the files in this folder?\nFolder: /some/where\n 1. Yes   3. Later\n"
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := fullRig(t)
			p := r.seat("a", "claude", "2.1.283", 11*time.Minute, 0)
			p.screen = wdParkedScreen
			r.w.Once()
			if len(r.causes()) != 1 || !r.screenFed() {
				t.Fatalf("control: causes = %+v, fed = %v, want the trust cause on a fed screen", r.causes(), r.screenFed())
			}
			r.quiet()
			fault(r, p)
			r.w.Once()
			if c := r.causes(); len(c) != 1 || r.screenFed() {
				t.Fatalf("causes = %+v, fed = %v, want the cause kept and the screen not fed", c, r.screenFed())
			}
			r.wantEdges(1, 0)
		})
	}
}

func TestALoggedOutTranscriptIsNotALookAtTheScreen(t *testing.T) {
	r := newTXRig(t)
	r.withPattern("2.1.283", wdParkedYAML)
	r.withPattern("2.1.283", blPermissionYAML)
	r.claude("a", txSession)
	r.panes["%a"].screen = wdParkedScreen
	r.quiet()
	r.w.Once()
	if len(r.causes()) != 1 || !r.screenFed() {
		t.Fatalf("control: causes = %+v, fed = %v, want the trust cause on a fed screen", r.causes(), r.screenFed())
	}
	r.write("-proj", txSession, txUser, txErr)
	r.quiet()
	r.w.Once()
	if hs := r.get("a").HarnessState; hs == nil || hs.Source != api.HarnessSourceTranscript {
		t.Fatalf("control: harness state = %+v, want the transcript's", hs)
	}
	if c := r.causes(); len(c) != 1 || r.screenFed() {
		t.Fatalf("causes = %+v, fed = %v, want the cause kept and the screen not fed", c, r.screenFed())
	}
	r.write("-proj", txSession, txReply)
	r.panes["%a"].screen = "> \n"
	r.quiet()
	r.w.Once()
	if c := r.causes(); len(c) != 0 || !r.screenFed() {
		t.Fatalf("causes = %+v, fed = %v, want the next definite look to clear the cause", c, r.screenFed())
	}
}

func TestAPassThatIsNotDueLeavesTheScreenFed(t *testing.T) {
	r := fullRig(t)
	p := r.seat("a", "claude", "2.1.283", 11*time.Minute, 0)
	p.screen = "> \n"
	r.w.Once()
	p.capErr = errors.New("no capture")
	r.w.Once()
	if p.caps != 1 || !r.screenFed() {
		t.Fatalf("captures = %d, fed = %v, want one capture and the screen still fed", p.caps, r.screenFed())
	}
}

func TestAGoodSecondLookIsFed(t *testing.T) {
	d := newDevchanWire(t)
	d.withPattern("2.1.345", wdParkedYAML)
	d.withPattern("2.1.345", blPermissionYAML)
	prompt := devchanPrompt(t)
	d.seat("a", "claude", "2.1.345", 11*time.Minute, 0)
	d.w.capture = func(string) (string, error) {
		if len(*d.sent) > 0 {
			return "> \n", nil
		}
		return prompt, nil
	}
	d.w.Once()
	if len(*d.sent) != 1 || len(d.causes()) != 0 || !d.screenFed() {
		t.Fatalf("sent = %v, causes = %+v, fed = %v, want one answer, no cause, fed", *d.sent, d.causes(), d.screenFed())
	}
}

func TestAFailedSecondLookIsNotFed(t *testing.T) {
	d := newDevchanWire(t)
	d.withPattern("2.1.345", wdParkedYAML)
	d.withPattern("2.1.345", blPermissionYAML)
	d.seat("a", "claude", "2.1.345", 11*time.Minute, 0)
	pane := d.panes["%a"]
	pane.screen = "> \n"
	d.w.Once()
	if !d.screenFed() {
		t.Fatal("control: a clean look on a covered version must be fed")
	}
	prompt := devchanPrompt(t)
	d.quiet()
	d.w.capture = func(string) (string, error) {
		if len(*d.sent) > 0 {
			return "", errors.New("no capture")
		}
		return prompt, nil
	}
	d.w.Once()
	if len(*d.sent) != 1 {
		t.Fatalf("sent = %v, want one answer of %s", *d.sent, devchan.PatternID)
	}
	if d.screenFed() {
		t.Fatalf("fed after a second look that read nothing, causes = %+v", d.causes())
	}
}
