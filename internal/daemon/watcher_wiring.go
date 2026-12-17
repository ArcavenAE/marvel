package daemon

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/mail"
	maildjs "github.com/arcavenae/marvel/internal/mail/jetstream"
	"github.com/arcavenae/marvel/internal/register"
	"github.com/arcavenae/marvel/internal/watcher"
)

// The watcher's modes (docs/design/watcher-mail-age-first-slice.md, 2.3).
const (
	WatcherModeOff    = config.WatcherModeOff
	WatcherModeReport = config.WatcherModeReport
)

// watcherModeFn reads the configured mode. Tests replace it.
var watcherModeFn = func() string {
	cfg, err := config.Load()
	if cfg == nil {
		if err != nil {
			log.Printf("watcher: client config unreadable, using mode report: %v", err)
		}
		return WatcherModeReport
	}
	mode, merr := cfg.WatcherMode()
	if merr != nil {
		log.Printf("watcher: %v, using report", merr)
	}
	return mode
}

// buildWatcher decides the watcher's mode and builds it, without starting a
// goroutine. It reports whether a watcher was built. With mode off, or with no
// managed bus, nothing is built and every mail cell reads the matching code.
func (d *Daemon) buildWatcher() bool {
	d.watch, d.watchCode = nil, ""
	d.watchMode = watcherModeFn()
	if d.watchMode == WatcherModeOff {
		d.watchCode = register.ReasonWatcherOff
		return false
	}
	reader := d.watcherReader
	if reader == nil {
		if d.bus == nil {
			d.watchCode = register.ReasonNoManagedBus
			return false
		}
		d.watchConn = &busMail{d: d}
		reader = d.watchConn
	}
	d.watch = watcher.New(reader, d.store.ListSessions, watcher.Options{Interval: d.watcherInterval, Now: d.watcherNow})
	return true
}

// startWatcher builds the watcher and starts its goroutine beside RunLimits,
// never inside the reconcile pass. It reports whether a goroutine started.
func (d *Daemon) startWatcher(ctx context.Context) bool {
	if !d.buildWatcher() {
		return false
	}
	w, conn := d.watch, d.watchConn
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		w.RunWatcher(ctx)
		if conn != nil {
			conn.close()
		}
	}()
	return true
}

// watcherClock is the clock the register reads the watcher at.
func (d *Daemon) watcherClock() time.Time {
	if d.watcherNow != nil {
		return d.watcherNow()
	}
	return time.Now().UTC()
}

// dropWatcherConn closes the watcher's long-lived broker connection, so the
// next pass redials.
func (d *Daemon) dropWatcherConn() {
	if d.watchConn != nil {
		d.watchConn.close()
	}
}

// mailInput is the register's input for one seat's mail cells, or nil when
// the watcher was never set up.
func (d *Daemon) mailInput(s api.Session, now time.Time) *register.MailInput {
	if d.watchCode != "" {
		return &register.MailInput{Code: d.watchCode}
	}
	if d.watch == nil {
		return nil
	}
	rd := d.watch.Reading(s.Key(), now)
	switch {
	case rd.Kind == watcher.KindNotRun:
		return &register.MailInput{Code: register.ReasonWatcherNotRun, At: rd.ObservedAt}
	case d.holdsGlobalAddress(s):
		// The slice reads the local tier only (Global is nil), so a seat that
		// holds a global address has a global tier it does not read: its mail
		// is unknown, never its local reading alone.
		return &register.MailInput{Code: register.ReasonGlobalTierUngranted}
	case rd.Kind == watcher.KindUnknown:
		return &register.MailInput{Code: register.ReasonMailUnknown}
	}
	return &register.MailInput{State: rd.State}
}

// holdsGlobalAddress is whether the session's role holds a global role, which
// is how marvel knows a cluster supervisor has a global address. Director's own
// address has no marker in marvel (spec 2.5, a known gap).
func (d *Daemon) holdsGlobalAddress(s api.Session) bool {
	role := d.roleOfSession(s)
	if d.bus != nil {
		return d.bus.GlobalRole(role) == api.GlobalRoleSupervisor
	}
	return config.ResolvedGlobalRole(role, nil) == api.GlobalRoleSupervisor
}

// redialWindow is how long a failed dial stands for the seats of one pass, so
// a pass redials once and not once for each seat.
const redialWindow = time.Second

// busMail is the watcher's MailReader: a long-lived connection to the managed
// broker as its admin identity, with the JetStream queue over it. Only the
// daemon's start-up wiring builds the adapter.
type busMail struct {
	d *Daemon

	mu       sync.Mutex
	js       bus.JetStream
	closeFn  func()
	reader   *mail.SeatMail
	failedAt time.Time
	failErr  error
}

func (b *busMail) Read(ctx context.Context, seat api.Session) (mail.MailState, error) {
	r, err := b.ready(ctx)
	if err != nil {
		return mail.UnknownState("seatmail", time.Now(), err), err
	}
	return r.Read(ctx, seat)
}

// ready returns the reader over a live connection, dialing once when there is
// none or it has closed. A failed dial keeps no reader, so no reading from an
// earlier connection is served.
func (b *busMail) ready(ctx context.Context) (*mail.SeatMail, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.js != nil && b.js.Conn() != nil && !b.js.Conn().IsClosed() {
		return b.reader, nil
	}
	b.closeLocked()
	if b.failErr != nil && time.Since(b.failedAt) < redialWindow {
		return nil, b.failErr
	}
	open := b.d.openJS
	if open == nil {
		open = bus.OpenJetStream
	}
	admin := b.d.bus.Admin()
	js, closeFn, err := open(ctx, b.d.bus.URL(), admin.Name, admin.Password)
	if err != nil {
		b.failedAt, b.failErr = time.Now(), err
		return nil, err
	}
	b.failErr = nil
	b.js, b.closeFn = js, closeFn
	b.reader = &mail.SeatMail{Queue: maildjs.NewQueue(js, maildjs.LocalPresence), Global: nil}
	return b.reader, nil
}

func (b *busMail) closeLocked() {
	if b.closeFn != nil {
		b.closeFn()
	}
	b.js, b.closeFn, b.reader = nil, nil, nil
}

func (b *busMail) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeLocked()
	b.failErr = nil
}
