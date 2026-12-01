package daemon

import (
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// scheduleState is the STATE word of a scheduled role. Not built yet.
func scheduleState(_ api.ScheduleStatus, _ bool, _ time.Time, _, _ bool) string { return "" }

// scheduleRows is the rows of `get schedules`. Not built yet.
func (d *Daemon) scheduleRows(_ time.Time) []api.ScheduleRow { return nil }
