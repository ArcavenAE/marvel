// Package devchan answers the development-channels consent prompt a claude
// seat shows at startup, so a restarted seat does not wait for a person.
//
// It answers one screen and one channel: the prompt for "Channels:
// server:director", with option 1 ("I am using this for local development")
// under the cursor. Any other channel, or a screen that is not that prompt, is
// left alone and said so, so marvel never consents to an unknown channel for a
// seat. Like internal/limitact it holds no tmux driver: it is handed a sender
// that takes a pane and no key, and the key is fixed where the sender is built.
package devchan

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/panestate"
)

// PatternID is the shipped pattern whose parked verdict this answers.
const PatternID = "dev-channels-consent"

// Injector tags the daemon's own inject in the event ring.
const Injector = "transport=daemon injector=marvel:dev-channels"

// The director channel line, exactly. Another channel, a longer channel list
// or a line that only contains this one is not it.
const directorLine = "Channels: server:director"

// The confirmation window after the key: Polls looks, Interval apart.
const (
	Polls    = 10
	Interval = 500 * time.Millisecond
)

// Deps is the whole of what the answerer reaches.
type Deps struct {
	Events events.Emitter
	// Send delivers the answering key to the pane. It takes no key.
	Send func(paneID string) error
	// Capture reads the pane's visible screen, to confirm the screen moved on.
	Capture func(paneID string) (string, error)
	// Sleep waits between confirmation looks; nil is time.Sleep.
	Sleep func(time.Duration)
}

// Look reads the pane afresh and classifies it, for the same harness version as
// the verdict the answer was handed. It errors when the screen cannot be read or
// the version is no longer that one.
type Look func() (screen string, res panestate.Result, err error)

// Answerer answers the prompt once per seat per appearance. A seat is its key
// together with its creation time and pane, so a seat deleted and recreated under
// the same key is a new seat and is answered on its own.
type Answerer struct {
	deps Deps
	mu   sync.Mutex
	done map[string]string // key -> identity of the seat that was answered
}

// identity tells one incarnation of a seat from the next under the same key.
func identity(s api.Session) string {
	return s.PaneID + "@" + s.CreatedAt.UTC().Format(time.RFC3339Nano)
}

// New returns the answerer.
func New(d Deps) *Answerer {
	if d.Sleep == nil {
		d.Sleep = time.Sleep
	}
	return &Answerer{deps: d, done: map[string]string{}}
}

// Parked is called when the watchdog reads a seat as parked, with the captured
// screen and the verdict. It does nothing for any verdict but a parked
// PatternID, and it acts once per appearance of the prompt.
func (a *Answerer) Parked(sess api.Session, screen string, res panestate.Result, again Look) {
	if res.State != panestate.StateParked || res.PatternID != PatternID {
		return
	}
	key := sess.Key()
	a.mu.Lock()
	if a.done[key] == identity(sess) {
		a.mu.Unlock()
		return
	}
	a.done[key] = identity(sess)
	a.mu.Unlock()

	if !sess.Runtime.FirstRunAnswersOn() {
		a.warn(sess, "dev-channels prompt not answered: this role declares runtime.first_run_answers = false; nothing was sent")
		return
	}
	if why := refusal(screen); why != "" {
		a.warn(sess, "dev-channels prompt not answered: "+why+"; nothing was sent")
		return
	}
	// The verdict is from an earlier read. Read again just before the key, and
	// on a refusal leave the seat unmarked so a later pass can answer it.
	if why := secondLook(again, res); why != "" {
		a.Cleared(sess)
		a.warn(sess, "dev-channels prompt not answered on the second look: "+why+"; nothing was sent")
		return
	}
	if err := a.deps.Send(sess.PaneID); err != nil {
		a.warn(sess, fmt.Sprintf("dev-channels prompt not answered: the key could not be sent: %v", err))
		return
	}
	events.Emit(a.deps.Events, events.Event{
		Kind: events.KindSessionInjected, Severity: events.SeverityInfo,
		Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Name,
		Message: "inject key (" + PatternID + ") answer=option 1 enter=true " + Injector,
	})
	a.confirm(sess)
}

// Cleared ends an appearance: the next one may be answered once.
func (a *Answerer) Cleared(sess api.Session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.done, sess.Key())
}

// Forget drops every record whose key is not in seen, so a seat the watchdog did
// not see for a pass is answered afresh if it comes back.
func (a *Answerer) Forget(seen map[string]bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.done {
		if !seen[k] {
			delete(a.done, k)
		}
	}
}

// secondLook is why the key may not go after reading the pane again, or empty
// when it may: the same prompt at full match, passing the checks the first
// screen passed. It fails closed.
func secondLook(again Look, first panestate.Result) string {
	if again == nil {
		return "the screen cannot be read again"
	}
	screen, res, err := again()
	switch {
	case err != nil:
		return err.Error()
	case res.State != panestate.StateParked || res.PatternID != first.PatternID || res.Confidence != panestate.ConfHigh:
		return "the screen is no longer that prompt"
	}
	return refusal(screen)
}

// refusal is why the screen may not be answered, or empty when it may. The one
// channel line must be exactly the director line, and the cursor must sit on
// option 1 with option 2 unmarked.
func refusal(screen string) string {
	var channels []string
	one, two := false, false
	for _, line := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "Channels:"):
			channels = append(channels, t)
		case strings.HasPrefix(t, "\u276f 1."):
			one = true
		case strings.HasPrefix(t, "\u276f 2."):
			two = true
		}
	}
	switch {
	case len(channels) != 1 || channels[0] != directorLine:
		return "the channel line is not exactly " + directorLine
	case !one || two:
		return "the cursor is not on option 1"
	}
	return ""
}

func (a *Answerer) warn(sess api.Session, msg string) {
	events.Emit(a.deps.Events, events.Event{
		Kind: events.KindSessionHarnessState, Severity: events.SeverityWarning,
		Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Name,
		Message: msg,
	})
}

// confirm looks for the screen to move on. A prompt still showing after the
// window is said once; the key is not sent again.
func (a *Answerer) confirm(sess api.Session) {
	for i := 0; i < Polls; i++ {
		a.deps.Sleep(Interval)
		screen, err := a.deps.Capture(sess.PaneID)
		if err != nil {
			a.warn(sess, fmt.Sprintf("dev-channels prompt: the screen could not be read after the key: %v", err))
			return
		}
		if !strings.Contains(screen, "I am using this for local development") {
			return
		}
	}
	a.warn(sess, "dev-channels prompt still showing after the key; the key is not sent again")
}
