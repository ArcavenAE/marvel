package api

import "time"

// ScheduleRow is one row of `marvel get schedules`: a declared scheduled role
// joined to its stored status (aae-orc-sikii). A role with no status yet has
// the zero time in every time field and the state pending.
type ScheduleRow struct {
	Workspace string `json:"workspace"`
	Team      string `json:"team"`
	Role      string `json:"role"`
	Cron      string `json:"cron"`
	Timezone  string `json:"timezone"`
	// State is one word from a closed list, first match wins: starting,
	// paused, suspended, frozen, retrying, firing, late, pending, waiting.
	State string `json:"state"`
	// NextFireAt is the time the clock fires, with the jitter drawn once;
	// NextDueAt is the nominal due time before it.
	NextFireAt time.Time `json:"next_fire_at,omitzero"`
	NextDueAt  time.Time `json:"next_due_at,omitzero"`
	// NextFireUncertain is true while State is paused or starting: nothing
	// fires then, so the stored time can be in the past.
	NextFireUncertain bool      `json:"next_fire_uncertain,omitempty"`
	LastRunAt         time.Time `json:"last_run_at,omitzero"`
	Outcome           string    `json:"outcome,omitempty"`
	LastSucceededAt   time.Time `json:"last_succeeded_at,omitzero"`
	Stale             bool      `json:"stale,omitempty"`
	// Blocked is the last run's, absent when that run could not be measured.
	Blocked *RunBlocked `json:"blocked,omitempty"`
}
