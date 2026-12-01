// Package watcher is the daemon's watcher: a goroutine that reads each
// interactive seat's mail and keeps the latest reading, report only
// (docs/design/watcher-mail-age-first-slice.md, sections 2.1 and 2.2).
//
// It imports no NATS and never the JetStream adapter: the daemon's start-up
// wiring builds the mail.MailReader it reads through.
package watcher

import (
	"context"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/mail"
)

const (
	// Interval is the pass interval (ruling 3 of the watcher design).
	Interval = 60 * time.Second
	// StaleAfter is three intervals: a reading older than this is past its
	// valid_until, and with no completed pass for this long the watcher reads
	// as not run.
	StaleAfter = 3 * Interval
	// DefaultSeatBound bounds one seat's read, two tiers of the adapter's own
	// bound with room to spare.
	DefaultSeatBound = 2 * time.Second
)

// Options tunes a Watcher. The zero value is the production setting.
type Options struct {
	// Interval is the pass interval; zero reads Interval.
	Interval time.Duration
	// SeatBound bounds one seat's read; zero reads DefaultSeatBound.
	SeatBound time.Duration
	// Now is the clock; nil reads time.Now.
	Now func() time.Time
}

// Kind says what a seat's reading holds.
type Kind uint8

const (
	// KindUnknown: the seat's read failed, panicked or has not happened.
	KindUnknown Kind = iota
	// KindValue: State holds a reading. It may be past its valid_until;
	// the caller decides that from ObservedAt and StaleAfter.
	KindValue
	// KindNotRun: no pass has completed within StaleAfter.
	KindNotRun
)

// Reading is what the watcher knows about one seat's mail at one time.
type Reading struct {
	Kind Kind
	// State is the read, for KindValue only.
	State mail.MailState
	// ObservedAt is the read's own time for KindValue and the last completed
	// pass for KindNotRun.
	ObservedAt time.Time
}

// Watcher holds the latest reading of each seat.
type Watcher struct{}

// New returns a Watcher that reads seats through reader, listing them with
// sessions at the start of each pass.
func New(reader mail.MailReader, sessions func() []api.Session, o Options) *Watcher {
	return &Watcher{}
}

// Pass runs one pass and reports whether it completed.
func (w *Watcher) Pass(ctx context.Context) bool { return false }

// RunWatcher passes on every interval until ctx ends.
func (w *Watcher) RunWatcher(ctx context.Context) {}

// LastPassAt is when the last completed pass ended, or the zero time.
func (w *Watcher) LastPassAt() time.Time { return time.Time{} }

// Reading is the seat's reading at now.
func (w *Watcher) Reading(seat string, now time.Time) Reading { return Reading{} }
