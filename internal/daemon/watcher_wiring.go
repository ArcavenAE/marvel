package daemon

import (
	"context"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/register"
)

// The watcher's modes (docs/design/watcher-mail-age-first-slice.md, 2.3).
const (
	WatcherModeOff    = "off"
	WatcherModeReport = "report"
)

// watcherModeFn reads the configured mode. Tests replace it.
var watcherModeFn = func() string { return WatcherModeReport }

// buildWatcher decides the watcher's mode and builds it, without starting a
// goroutine. It reports whether a watcher was built.
func (d *Daemon) buildWatcher() bool {
	_ = d.watcherInterval
	return false
}

// startWatcher builds the watcher and starts its goroutine beside RunLimits.
// It reports whether a goroutine started.
func (d *Daemon) startWatcher(ctx context.Context) bool { return false }

// mailInput is the register's input for one seat's mail cells, or nil when
// the watcher was never set up.
func (d *Daemon) mailInput(s api.Session, now time.Time) *register.MailInput { return nil }

// dropWatcherConn closes the watcher's long-lived broker connection, so the
// next pass redials.
func (d *Daemon) dropWatcherConn() {}
