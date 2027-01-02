package api

import (
	"slices"
	"time"
)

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

// BlockedSources lists the sources in the order their causes are shown: the
// dialog first, then the stream, then the session record.
var BlockedSources = []BlockedSource{BlockedFromScreen, BlockedFromStream, BlockedFromSessionRecord}

// BlockedCause is one source's reason the seat is blocked. Reason is one of a
// fixed set of values. Nothing here holds a command, its input or its output.
// Tool names and call ids are kept only when short and made of a fixed set of
// characters.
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

// RefusedCall is one refused call, whether or not it blocked.
type RefusedCall struct {
	At     time.Time     `json:"at"`
	Source BlockedSource `json:"source"`
	Tool   string        `json:"tool,omitempty"`
	CallID string        `json:"call_id,omitempty"`
	Reason string        `json:"reason"`
}

// MaxRefusals is how many of the newest refused calls a record keeps.
const MaxRefusals = 20

// Blocked is the record on a session: at most one cause per source, the
// sources that can be measured for this seat, and the newest refused calls.
type Blocked struct {
	Causes   []BlockedCause  `json:"causes,omitempty"`
	Fed      []BlockedSource `json:"fed,omitempty"`
	Refusals []RefusedCall   `json:"refusals,omitempty"`
}

// RunBlocked is what a run record keeps of the blocked record. Both fields are
// written also when they are empty, so that a record without them reads not
// measurable.
type RunBlocked struct {
	Cause    *BlockedCause `json:"cause"`
	Refusals []RefusedCall `json:"refusals"`
}

// Shown is the cause a reader is shown when several stand: the dialog first,
// then the stream, then the session record.
func (b *Blocked) Shown() (BlockedCause, bool) {
	for _, src := range BlockedSources {
		for _, c := range b.Causes {
			if c.Source == src {
				return c, true
			}
		}
	}
	return BlockedCause{}, false
}

func cloneBlocked(b *Blocked) *Blocked {
	if b == nil {
		return nil
	}
	return &Blocked{Causes: slices.Clone(b.Causes), Fed: slices.Clone(b.Fed), Refusals: slices.Clone(b.Refusals)}
}

// UpdateBlocked applies fn to a copy of the session's record and stores it,
// without persisting: the feeders derive it again. It returns the session as it
// then is and whether it was blocked before. A missing session is ignored.
func (s *Store) UpdateBlocked(key string, fn func(*Blocked)) (Session, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return Session{}, false, false
	}
	next := cloneBlocked(sess.Blocked)
	if next == nil {
		next = &Blocked{}
	}
	was := len(next.Causes) > 0
	fn(next)
	if len(next.Causes) == 0 && len(next.Fed) == 0 && len(next.Refusals) == 0 {
		next = nil
	}
	sess.Blocked = next
	return cloneSession(sess), was, true
}

// OnSessionRemoved sets what is told each session DeleteSession removes. It is
// called outside the store's lock.
func (s *Store) OnSessionRemoved(fn func(Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessionRemoved = fn
}
