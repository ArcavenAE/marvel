package api

import "time"

// BootstrapOutcome is what a launch's bootstrap did
// (docs/design/seat-bootstrap.md section 5b).
type BootstrapOutcome string

const (
	BootstrapDone     BootstrapOutcome = "done"
	BootstrapDegraded BootstrapOutcome = "degraded"
	BootstrapRefused  BootstrapOutcome = "refused"
	// BootstrapNone is for an adapter that prepares nothing.
	BootstrapNone BootstrapOutcome = "none"
	// BootstrapElsewhere is for an adapter whose harness marvel does prepare
	// outside the bootstrap, which this record says nothing about.
	BootstrapElsewhere BootstrapOutcome = "elsewhere"
	// BootstrapUnknown is for an adopted pane with no record of its launch.
	BootstrapUnknown BootstrapOutcome = "unknown"
)

// BootstrapStep is one lever a bootstrap tried.
type BootstrapStep struct {
	Name    string           `json:"name"`
	Lever   string           `json:"lever"` // "env", "flag" or "file"
	Target  string           `json:"target,omitempty"`
	Outcome BootstrapOutcome `json:"outcome"`
	Reason  string           `json:"reason,omitempty"`
	Wrote   bool             `json:"wrote"` // false on an idempotent second run
}

// SessionBootstrap is the record of a launch's bootstrap.
type SessionBootstrap struct {
	Outcome BootstrapOutcome `json:"outcome"`
	// Detail says in words what an outcome that is not self-explaining means.
	Detail        string          `json:"detail,omitempty"`
	Steps         []BootstrapStep `json:"steps,omitempty"`
	Lost          []string        `json:"lost,omitempty"`
	LaunchedAt    time.Time       `json:"launched_at,omitzero"`
	MarvelVersion string          `json:"marvel_version,omitempty"`
}
