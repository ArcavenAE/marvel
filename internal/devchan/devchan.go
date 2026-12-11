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
	"sync"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/panestate"
)

// PatternID is the shipped pattern whose parked verdict this answers.
const PatternID = "dev-channels-consent"

// Injector tags the daemon's own inject in the event ring.
const Injector = "transport=daemon injector=marvel:dev-channels"

// Deps is the whole of what the answerer reaches.
type Deps struct {
	Events events.Emitter
	// Send delivers the answering key to the pane. It takes no key.
	Send func(paneID string) error
	// Capture reads the pane's visible screen, to confirm the screen moved on.
	Capture func(paneID string) (string, error)
}

// Answerer answers the prompt once per seat per appearance.
type Answerer struct {
	deps Deps
	mu   sync.Mutex
	done map[string]bool
}

// New returns the answerer.
func New(d Deps) *Answerer { return &Answerer{deps: d, done: map[string]bool{}} }

// Parked is called when the watchdog reads a seat as parked, with the captured
// screen and the verdict. It does nothing for any pattern but PatternID.
func (a *Answerer) Parked(sess api.Session, screen string, res panestate.Result) {}

// Cleared ends an appearance: the next one may be answered once.
func (a *Answerer) Cleared(sess api.Session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.done, sess.Key())
}
