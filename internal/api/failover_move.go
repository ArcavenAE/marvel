package api

import "time"

// Red-test stub (aae-orc-4kpzt): declarations only, so the tests compile.
// Every function does nothing.

// Move states.
const (
	FailoverMoveRunning = "running"
	FailoverMoveDone    = "done"
	FailoverMoveStopped = "stopped"
	FailoverMoveFault   = "fault"
)

// FailoverMove is the stored record of one move of a policy's scope.
type FailoverMove struct {
	Workspace string    `json:"workspace"`
	Policy    string    `json:"policy"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	State     string    `json:"state"`
	Detail    string    `json:"detail,omitempty"`
	ResetAt   time.Time `json:"reset_at,omitzero"`
	StartedAt time.Time `json:"started_at"`
}

// PutFailoverMove stores a move record.
func (s *Store) PutFailoverMove(m *FailoverMove) error { return nil }

// ListFailoverMoves returns the stored move records.
func (s *Store) ListFailoverMoves() []FailoverMove { return nil }

// FailoverMoveRefusal is why a move of p from one account to another may not
// start, or nil.
func (s *Store) FailoverMoveRefusal(p Failover, from, to string) error { return nil }
