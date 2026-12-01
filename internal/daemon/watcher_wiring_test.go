package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/mail"
	"github.com/arcavenae/marvel/internal/register"
)

var wt0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

// stubReader answers every seat from fn.
type stubReader struct {
	mu    sync.Mutex
	calls int
	fn    func(seat api.Session) (mail.MailState, error)
}

func (r *stubReader) Read(_ context.Context, seat api.Session) (mail.MailState, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	return r.fn(seat)
}

func okState(age time.Duration, observed time.Time, note string) mail.MailState {
	return mail.MailState{
		Depth: mail.CountOf(2), OldestAge: mail.DurationOf(age), LastAckAt: mail.NeverTime(),
		ObservedAt: observed, Source: "seatmail", Note: note,
	}
}

// watchedDaemon is a handler daemon with the register fixture, one supervisor
// seat, mode report, and a stub reader behind the watcher.
func watchedDaemon(t *testing.T, r mail.MailReader, c *testClock) (*Daemon, []*api.Session) {
	t.Helper()
	d := newHandlerDaemon(t)
	seats := registerFixture(t, d)
	team := &api.Team{Name: "ops", Workspace: "regws", Roles: []api.Role{{Name: "supervisor", Replicas: 1}}}
	if err := d.store.CreateTeam(team); err != nil {
		t.Fatal(err)
	}
	sup := &api.Session{Name: "ops-supervisor-g1-0", Workspace: "regws", Team: "ops", Role: "supervisor", Generation: 1, State: api.SessionRunning}
	if err := d.store.CreateSession(sup); err != nil {
		t.Fatal(err)
	}
	seats = append(seats, sup)
	old := watcherModeFn
	watcherModeFn = func() string { return WatcherModeReport }
	t.Cleanup(func() { watcherModeFn = old })
	d.watcherReader, d.watcherNow = r, c.now
	if !d.buildWatcher() {
		t.Fatal("the watcher was not built in mode report")
	}
	return d, seats
}

func cellText(c register.Cell, now time.Time) string {
	return c.Render(now, func(v string) string { return v })
}

func plainSeat(seats []*api.Session) *api.Session {
	for _, s := range seats {
		if s.Role == "plain" {
			return s
		}
	}
	return nil
}

// Test 3: with no pass for 181 s every cell reads "-" with watcher-not-run and
// observed_at the last pass; at 179 s the last values show.
func TestWithNoPassFor181SecondsEveryMailCellReadsNotRun(t *testing.T) {
	c := &testClock{t: wt0}
	r := &stubReader{fn: func(api.Session) (mail.MailState, error) { return okState(5*time.Minute, wt0, ""), nil }}
	d, seats := watchedDaemon(t, r, c)
	d.watch.Pass(context.Background())
	s := plainSeat(seats)

	row := d.registerRowFor(*s)
	if got := cellText(row.MailOldestAge, wt0.Add(179*time.Second)); got != "300" {
		t.Errorf("at 179 s mail.oldest_age = %q, want the last value 300", got)
	}
	c.set(wt0.Add(181 * time.Second))
	row = d.registerRowFor(*s)
	for name, cell := range map[string]register.Cell{"mail.oldest_age": row.MailOldestAge, "mail.last_ack_at": row.MailLastAckAt, "mail.source": row.MailSource} {
		if got := cellText(cell, c.now()); got != "-" || cell.Source != register.ReasonWatcherNotRun {
			t.Errorf("at 181 s %s = %q source %q, want - with watcher-not-run", name, got, cell.Source)
		}
		if !cell.ObservedAt.Equal(wt0) {
			t.Errorf("%s observed_at %v, want the last pass %v", name, cell.ObservedAt, wt0)
		}
	}
}

// Test 4: a stored state older than 180 s reads "?", never its value.
func TestAStoredStateOlderThan180SecondsReadsStale(t *testing.T) {
	c := &testClock{t: wt0}
	r := &stubReader{fn: func(api.Session) (mail.MailState, error) {
		return okState(5*time.Minute, wt0.Add(-200*time.Second), ""), nil
	}}
	d, seats := watchedDaemon(t, r, c)
	d.watch.Pass(context.Background())
	row := d.registerRowFor(*plainSeat(seats))
	for name, cell := range map[string]register.Cell{"mail.oldest_age": row.MailOldestAge, "mail.last_ack_at": row.MailLastAckAt, "mail.source": row.MailSource} {
		if got := cellText(cell, c.now()); got != "?" {
			t.Errorf("%s = %q, want ? for a reading past its valid_until", name, got)
		}
	}
}

// Test 6: mode off starts no goroutine and the cells read watcher-off; get
// sessions' status prints the mode in both modes.
func TestModeOffStartsNoGoroutineAndTheCellsReadWatcherOff(t *testing.T) {
	d := newHandlerDaemon(t)
	seats := registerFixture(t, d)
	old := watcherModeFn
	t.Cleanup(func() { watcherModeFn = old })
	for _, mode := range []string{WatcherModeOff, WatcherModeReport} {
		watcherModeFn = func() string { return mode }
		d.watch, d.watchCode = nil, ""
		d.watcherReader = &stubReader{fn: func(api.Session) (mail.MailState, error) { return okState(time.Minute, time.Now(), ""), nil }}
		ctx, cancel := context.WithCancel(context.Background())
		started := d.startWatcher(ctx)
		cancel()
		if want := mode == WatcherModeReport; started != want {
			t.Errorf("mode %s: startWatcher = %v, want %v", mode, started, want)
		}
		resp := d.handleDaemonStatus()
		var st DaemonStatus
		if err := json.Unmarshal(resp.Result, &st); err != nil {
			t.Fatal(err)
		}
		if st.Watcher != mode {
			t.Errorf("mode %s: daemon.status watcher = %q", mode, st.Watcher)
		}
		if mode == WatcherModeOff {
			if d.watch != nil {
				t.Error("mode off built a watcher")
			}
			row := d.registerRowFor(*plainSeat(seats))
			if row.MailOldestAge.Source != register.ReasonWatcherOff {
				t.Errorf("mode off: mail.oldest_age source %q, want watcher-off", row.MailOldestAge.Source)
			}
		}
	}
}

// Test 7: no managed bus gives no-managed-bus, and no dial is attempted.
func TestNoManagedBusGivesNoManagedBusAndNoDial(t *testing.T) {
	d := newHandlerDaemon(t)
	seats := registerFixture(t, d)
	old := watcherModeFn
	watcherModeFn = func() string { return WatcherModeReport }
	t.Cleanup(func() { watcherModeFn = old })
	dials := 0
	d.openJS = func(context.Context, string, string, string) (bus.JetStream, func(), error) {
		dials++
		return nil, nil, errors.New("must not dial")
	}
	if d.bus != nil {
		t.Fatal("fixture: the daemon has a managed bus")
	}
	if d.startWatcher(context.Background()) {
		t.Error("the watcher started with no managed bus")
	}
	row := d.registerRowFor(*plainSeat(seats))
	if row.MailOldestAge.Source != register.ReasonNoManagedBus {
		t.Errorf("mail.oldest_age source %q, want no-managed-bus", row.MailOldestAge.Source)
	}
	if dials != 0 {
		t.Errorf("%d dial(s) with no managed bus", dials)
	}
}

// Test 10: a seat whose role resolves to supervisor shows all three cells "-"
// with global-tier-ungranted; a seat with no global role shows its local
// reading; "no global address" appears in no cell.
func TestASeatWithAGlobalAddressReadsGlobalTierUngranted(t *testing.T) {
	c := &testClock{t: wt0}
	r := &stubReader{fn: func(api.Session) (mail.MailState, error) {
		return okState(5*time.Minute, wt0, "local: no durable; global: no global address"), nil
	}}
	d, seats := watchedDaemon(t, r, c)
	d.watch.Pass(context.Background())
	for _, s := range seats {
		row := d.registerRowFor(*s)
		blob, _ := json.Marshal(row)
		if strings.Contains(string(blob), "no global address") {
			t.Errorf("%s: a cell carries 'no global address': %s", s.Name, blob)
		}
		if s.Role == "supervisor" {
			for name, cell := range map[string]register.Cell{"mail.oldest_age": row.MailOldestAge, "mail.last_ack_at": row.MailLastAckAt, "mail.source": row.MailSource} {
				if cellText(cell, c.now()) != "-" || cell.Source != register.ReasonGlobalTierUngranted {
					t.Errorf("supervisor %s = %q source %q, want - with global-tier-ungranted", name, cellText(cell, c.now()), cell.Source)
				}
			}
			continue
		}
		if s.Role == "plain" {
			if got := cellText(row.MailOldestAge, c.now()); got != "300" {
				t.Errorf("plain seat mail.oldest_age = %q, want its local reading 300", got)
			}
		}
	}
}

// Test 10b: a read that fails with a planted error string shows "-" with
// mail-unknown, and the string is in no cell, no RPC row and no pull file.
func TestAPlantedErrorStringReachesNoSurface(t *testing.T) {
	const planted = "planted-secret-7f3a9c"
	c := &testClock{t: wt0}
	r := &stubReader{fn: func(api.Session) (mail.MailState, error) {
		st := mail.UnknownState("seatmail", wt0, errors.New(planted))
		return st, errors.New(planted)
	}}
	d, seats := watchedDaemon(t, r, c)
	d.registerDir = t.TempDir()
	d.watch.Pass(context.Background())
	row := d.registerRowFor(*plainSeat(seats))
	if got := cellText(row.MailOldestAge, c.now()); got != "-" || row.MailOldestAge.Source != register.ReasonMailUnknown {
		t.Errorf("mail.oldest_age = %q source %q, want - with mail-unknown", got, row.MailOldestAge.Source)
	}
	_, rpc := getRegister(t, d)
	if err := d.writeRegisterPull(wt0); err != nil {
		t.Fatal(err)
	}
	pull, err := os.ReadFile(filepath.Join(d.registerDir, register.PullFileName))
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(row)
	for name, text := range map[string]string{"row": string(blob), "rpc rows": string(rpc), "pull file": string(pull), "rendered row": row.Render(c.now())} {
		if strings.Contains(text, planted) {
			t.Errorf("the planted error text reached the %s", name)
		}
	}
}
