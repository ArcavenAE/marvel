package daemon

import (
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// accountEventsPeriod is how often the account window events are evaluated.
const accountEventsPeriod = time.Minute

// accountEvents emits the account window events. Not built yet: the red tests
// of aae-orc-pugqi pin its contract.
type accountEvents struct{}

func newAccountEvents(em events.Emitter, stateDir string) *accountEvents { return &accountEvents{} }

func (e *accountEvents) evaluate(rd *api.AccountReadings, now time.Time) {}

// evaluateAccountEvents runs one evaluation on the daemon's readings.
func (d *Daemon) evaluateAccountEvents(now time.Time) {}
