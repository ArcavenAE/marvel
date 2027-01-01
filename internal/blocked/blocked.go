// Package blocked applies what the feeders read to a session's blocked record
// and announces the two edges: blocked and unblocked
// (docs/design/blocked-state.md sections 2, 3 and 5).
package blocked

import (
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// Op is what one source read about its cause.
type Op int

const (
	// Keep leaves the source's cause as it is: nothing was read.
	Keep Op = iota
	// Clear removes the source's cause.
	Clear
	// Set records Cause for the source.
	Set
)

// Reading is one source's answer in one pass. A nil Fed leaves what is known
// about the source's measurability.
type Reading struct {
	Source api.BlockedSource
	Fed    *bool
	Op     Op
	Cause  api.BlockedCause
}

// Apply takes every reading of one pass before anything is emitted.
func Apply(store *api.Store, ring *events.Ring, key string, readings ...Reading) {}

// Removed announces the end of a blocked seat that is being removed.
func Removed(ring *events.Ring, sess api.Session) {}
