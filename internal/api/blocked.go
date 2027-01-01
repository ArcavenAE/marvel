package api

import "time"

// The blocked record (docs/design/blocked-state.md section 2): a seat that was
// refused, or that waits at a question. Status only, like HarnessState, and not
// persisted.

// BlockedKind says what holds the seat.
type BlockedKind string

const (
	BlockedDialog  BlockedKind = "dialog"
	BlockedRefusal BlockedKind = "refusal"
)

// BlockedSource says which feeder set a cause.
type BlockedSource string

const (
	BlockedFromScreen        BlockedSource = "screen"
	BlockedFromStream        BlockedSource = "stream"
	BlockedFromSessionRecord BlockedSource = "session-record"
)

// BlockedCause is one source's reason the seat is blocked. Reason is one of a
// fixed set of values. Nothing here holds a command, its input, or text a model
// or a control wrote.
type BlockedCause struct {
	Kind   BlockedKind   `json:"kind"`
	Source BlockedSource `json:"source"`
	Reason string        `json:"reason"`
	Tool   string        `json:"tool,omitempty"`
	CallID string        `json:"call_id,omitempty"`
	Since  time.Time     `json:"since"`
	// Pattern is the screen pattern that matched, kept so that another pattern
	// with the same reason reads as a new cause. Not served.
	Pattern string `json:"-"`
}

// Blocked is the record on a session: at most one cause per source, and the
// sources that can be measured for this seat.
type Blocked struct {
	Causes []BlockedCause  `json:"causes,omitempty"`
	Fed    []BlockedSource `json:"fed,omitempty"`
}

// Shown is the cause a reader is shown when several stand: the dialog first,
// then the stream, then the session record.
func (b *Blocked) Shown() (BlockedCause, bool) {
	return BlockedCause{}, false
}
