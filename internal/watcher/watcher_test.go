package watcher

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/mail"
	"github.com/arcavenae/marvel/internal/register"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// clock is a settable clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

// fakeReader is a mail.MailReader whose answer for each seat is set by the
// test. Capture and Inject are counted too: the watcher has no use for either,
// so they must stay at zero.
type fakeReader struct {
	mu       sync.Mutex
	reads    map[string]int
	behave   map[string]func(ctx context.Context) (mail.MailState, error)
	captures int
	injects  int
}

func newFakeReader() *fakeReader {
	return &fakeReader{reads: map[string]int{}, behave: map[string]func(context.Context) (mail.MailState, error){}}
}

func (f *fakeReader) Read(ctx context.Context, seat api.Session) (mail.MailState, error) {
	f.mu.Lock()
	f.reads[seat.Name]++
	fn := f.behave[seat.Name]
	f.mu.Unlock()
	if fn == nil {
		return mail.MailState{
			OldestAge: mail.DurationOf(5 * time.Minute), Depth: mail.CountOf(2), LastAckAt: mail.NeverTime(),
			ObservedAt: t0, Source: "seatmail",
		}, nil
	}
	return fn(ctx)
}

func (f *fakeReader) Capture(string) { f.mu.Lock(); f.captures++; f.mu.Unlock() }
func (f *fakeReader) Inject(string)  { f.mu.Lock(); f.injects++; f.mu.Unlock() }

func seats(names ...string) func() []api.Session {
	return func() []api.Session {
		out := make([]api.Session, 0, len(names))
		for _, n := range names {
			out = append(out, api.Session{Name: n, Workspace: "ws", Team: "t", Role: "r", Runtime: api.Runtime{Mode: api.RuntimeModeInteractive}})
		}
		return out
	}
}

// The register's valid_until for a mail cell is the watcher's stale age.
func TestTheRegisterValidForEqualsTheStaleAge(t *testing.T) {
	if register.MailValidFor != StaleAfter {
		t.Errorf("register.MailValidFor %v, watcher.StaleAfter %v", register.MailValidFor, StaleAfter)
	}
}

// Test 1: one pass reads each seat once and stores both states; nothing is
// captured or injected.
func TestOnePassReadsEachSeatOnceAndStoresBothStates(t *testing.T) {
	r := newFakeReader()
	c := &clock{t: t0}
	w := New(r, seats("a", "b"), Options{Now: c.now})
	if !w.Pass(context.Background()) {
		t.Fatal("the pass did not complete")
	}
	if r.reads["a"] != 1 || r.reads["b"] != 1 {
		t.Errorf("reads = %v, want one for each seat", r.reads)
	}
	for _, seat := range []string{"ws/a", "ws/b"} {
		got := w.Reading(seat, c.now())
		if got.Kind != KindValue {
			t.Fatalf("%s: kind %d, want a stored value", seat, got.Kind)
		}
		if age, ok := got.State.OldestAge.Value(); !ok || age != 5*time.Minute {
			t.Errorf("%s: oldest age %v %v, want 5m", seat, age, ok)
		}
	}
	if !w.LastPassAt().Equal(t0) {
		t.Errorf("last pass at %v, want %v", w.LastPassAt(), t0)
	}
	if r.captures != 0 || r.injects != 0 {
		t.Errorf("capture %d, inject %d: a report-only pass calls neither", r.captures, r.injects)
	}
}

// Test 2: a reader that blocks past the bound gives that seat unknown and does
// not stop the pass for the other seat.
func TestAReaderThatBlocksPastTheBoundGivesThatSeatUnknown(t *testing.T) {
	r := newFakeReader()
	r.behave["slow"] = func(ctx context.Context) (mail.MailState, error) {
		<-ctx.Done()
		return mail.MailState{}, ctx.Err()
	}
	c := &clock{t: t0}
	w := New(r, seats("slow", "fast"), Options{Now: c.now, SeatBound: 50 * time.Millisecond})
	start := time.Now()
	if !w.Pass(context.Background()) {
		t.Fatal("the pass did not complete")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the pass took %v: a blocked read held it", took)
	}
	if got := w.Reading("ws/slow", c.now()); got.Kind != KindUnknown {
		t.Errorf("slow seat kind %d, want unknown", got.Kind)
	}
	if got := w.Reading("ws/fast", c.now()); got.Kind != KindValue {
		t.Errorf("fast seat kind %d, want its value", got.Kind)
	}
}

// Test 5: a panic in one seat's read gives that seat unknown and the stamp
// advances.
func TestAPanicInOneSeatsReadGivesThatSeatUnknownAndTheStampAdvances(t *testing.T) {
	r := newFakeReader()
	r.behave["bad"] = func(context.Context) (mail.MailState, error) { panic("planted") }
	c := &clock{t: t0}
	w := New(r, seats("bad", "good"), Options{Now: c.now})
	if !w.Pass(context.Background()) {
		t.Fatal("a panic in a seat's read ended the pass")
	}
	if got := w.Reading("ws/bad", c.now()); got.Kind != KindUnknown {
		t.Errorf("bad seat kind %d, want unknown", got.Kind)
	}
	if got := w.Reading("ws/good", c.now()); got.Kind != KindValue {
		t.Errorf("good seat kind %d, want its value", got.Kind)
	}
	if !w.LastPassAt().Equal(t0) {
		t.Errorf("stamp %v, want it advanced to %v", w.LastPassAt(), t0)
	}
}

// Test 5a: a panic outside any seat's read (in the session lister) ends that
// pass without advancing the stamp; the loop keeps running and the next tick
// completes a pass.
func TestAPanicOutsideASeatsReadEndsThePassAndTheLoopKeepsRunning(t *testing.T) {
	r := newFakeReader()
	c := &clock{t: t0}
	var mu sync.Mutex
	calls := 0
	lister := func() []api.Session {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			panic("planted in the lister")
		}
		return seats("a")()
	}
	w := New(r, lister, Options{Now: c.now, Interval: 5 * time.Millisecond})
	if w.Pass(context.Background()) {
		t.Fatal("a pass whose lister panicked reported completion")
	}
	if !w.LastPassAt().IsZero() {
		t.Fatalf("the stamp advanced to %v on a failed pass", w.LastPassAt())
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.RunWatcher(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for w.LastPassAt().IsZero() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if w.LastPassAt().IsZero() {
		t.Fatal("the loop never completed a pass after the panic")
	}
}

// The not-run rule belongs to the reading: no completed pass within three
// intervals reads not run, and at the edge the last values still show.
func TestNoCompletedPassWithinThreeIntervalsReadsNotRun(t *testing.T) {
	r := newFakeReader()
	c := &clock{t: t0}
	w := New(r, seats("a"), Options{Now: c.now})
	w.Pass(context.Background())
	if got := w.Reading("ws/a", t0.Add(179*time.Second)); got.Kind != KindValue {
		t.Errorf("at 179s kind %d, want the last value", got.Kind)
	}
	got := w.Reading("ws/a", t0.Add(181*time.Second))
	if got.Kind != KindNotRun {
		t.Fatalf("at 181s kind %d, want not run", got.Kind)
	}
	if !got.ObservedAt.Equal(t0) {
		t.Errorf("not-run observed_at %v, want the last pass %v", got.ObservedAt, t0)
	}
}

// Before the first pass completes, a seat reads unknown until three intervals
// after the watcher started, and not run after that (spec 2.2).
func TestBeforeTheFirstPassASeatReadsUnknownUntilThreeIntervalsPass(t *testing.T) {
	r := newFakeReader()
	c := &clock{t: t0}
	w := New(r, seats("a"), Options{Now: c.now})
	if got := w.Reading("ws/a", t0.Add(10*time.Second)); got.Kind != KindUnknown {
		t.Errorf("10 s after start with no pass: kind %d, want unknown", got.Kind)
	}
	if got := w.Reading("ws/a", t0.Add(179*time.Second)); got.Kind != KindUnknown {
		t.Errorf("179 s after start with no pass: kind %d, want unknown", got.Kind)
	}
	got := w.Reading("ws/a", t0.Add(181*time.Second))
	if got.Kind != KindNotRun {
		t.Fatalf("181 s after start with no pass: kind %d, want not run", got.Kind)
	}
	if !got.ObservedAt.IsZero() {
		t.Errorf("not-run before any pass has observed_at %v, want none", got.ObservedAt)
	}
}
