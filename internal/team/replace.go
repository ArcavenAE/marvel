package team

import "github.com/arcavenae/marvel/internal/api"

// Per-seat replacement (docs/design/per-seat-replace.md, ticket 3). One seat
// is replaced by a successor at its own generation, outside t.Shift, so its
// siblings are never drained.

// seatOps are the two session-manager calls a replacement makes. A test
// replaces them; production leaves both nil and the controller uses sessMgr.
type seatOps struct {
	create func(*api.Session) error
	remove func(key string) error
}

// advanceReplacements moves each standing replacement one step on a reconcile
// tick. Caller holds c.mu.
func (c *Controller) advanceReplacements(t *api.Team) {}

// ReplaceSession replaces one seat of a team, as `marvel shift --session`
// does. It takes the controller lock, as InitiateShift does.
func (c *Controller) ReplaceSession(teamKey, sessionKey string, opts ShiftOpts) error {
	return nil
}
