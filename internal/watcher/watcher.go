// Package watcher is the daemon's watcher: a goroutine that reads each
// interactive seat's mail and keeps the latest reading, report only
// (docs/design/watcher-mail-age-first-slice.md, sections 2.1 and 2.2).
//
// It imports no NATS and never the JetStream adapter: the daemon's start-up
// wiring builds the mail.MailReader it reads through.
package watcher

import (
	"context"
	"log"
	"sync"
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
type Watcher struct {
	reader   mail.MailReader
	sessions func() []api.Session
	interval time.Duration
	bound    time.Duration
	now      func() time.Time

	startedAt time.Time

	mu       sync.Mutex
	states   map[string]stored
	lastPass time.Time
}

// stored is one seat's latest reading.
type stored struct {
	ok    bool
	state mail.MailState
}

// New returns a Watcher that reads seats through reader, listing them with
// sessions at the start of each pass.
func New(reader mail.MailReader, sessions func() []api.Session, o Options) *Watcher {
	w := &Watcher{reader: reader, sessions: sessions, interval: o.Interval, bound: o.SeatBound, now: o.Now, states: map[string]stored{}}
	if w.interval <= 0 {
		w.interval = Interval
	}
	if w.bound <= 0 {
		w.bound = DefaultSeatBound
	}
	if w.now == nil {
		w.now = time.Now
	}
	w.startedAt = w.now()
	return w
}

// Pass runs one pass and reports whether it completed: it lists the
// interactive seats, reads each once and keeps the latest reading of each, then
// stamps the pass.
//
// A panic outside any seat's read is recovered here: that pass ends without
// advancing the stamp, and the loop goes on with the next tick.
func (w *Watcher) Pass(ctx context.Context) (completed bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("watcher: pass ended by a panic: %v", r)
			completed = false
		}
	}()
	var seats []api.Session
	for _, s := range w.sessions() {
		if s.Runtime.Mode == api.RuntimeModeInteractive {
			seats = append(seats, s)
		}
	}
	next := make(map[string]stored, len(seats))
	for _, s := range seats {
		next[s.Key()] = w.readSeat(ctx, s)
	}
	w.mu.Lock()
	w.states = next
	w.lastPass = w.now()
	w.mu.Unlock()
	return true
}

// readSeat is one bounded read of one seat. A failed read is not a state: it
// keeps no value from an earlier pass.
func (w *Watcher) readSeat(ctx context.Context, s api.Session) (out stored) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("watcher: read of %s ended by a panic: %v", s.Key(), r)
			out = stored{}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, w.bound)
	defer cancel()
	st, err := w.reader.Read(ctx, s)
	if err != nil {
		return stored{}
	}
	return stored{ok: true, state: st}
}

// RunWatcher passes at once and then on every interval until ctx ends.
func (w *Watcher) RunWatcher(ctx context.Context) {
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		w.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// LastPassAt is when the last completed pass ended, or the zero time.
func (w *Watcher) LastPassAt() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastPass
}

// Reading is the seat's reading at now. With no pass completed within three
// intervals it is not run, whatever was stored: the parent design's "not-run
// since T", T being the last completed pass. Before the first pass it reads
// unknown until three intervals after the watcher started.
func (w *Watcher) Reading(seat string, now time.Time) Reading {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastPass.IsZero() {
		// Before the first pass completes the watcher has not failed to run, it
		// has not run yet: unknown until three intervals after it started, and
		// not run after that (spec 2.2).
		if now.Sub(w.startedAt) <= 3*w.interval {
			return Reading{Kind: KindUnknown}
		}
		return Reading{Kind: KindNotRun}
	}
	if now.Sub(w.lastPass) > 3*w.interval {
		return Reading{Kind: KindNotRun, ObservedAt: w.lastPass}
	}
	st, ok := w.states[seat]
	if !ok || !st.ok {
		return Reading{Kind: KindUnknown}
	}
	return Reading{Kind: KindValue, State: st.state, ObservedAt: st.state.ObservedAt}
}
