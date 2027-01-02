// Package blocked applies what the feeders read to a session's blocked record
// and announces the two edges: blocked and unblocked
// (docs/design/blocked-state.md sections 2, 3 and 5).
package blocked

import (
	"fmt"
	"slices"
	"sync"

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
// about the source's measurability. A nil Refusals leaves the source's listed
// calls, and any other replaces them all.
type Reading struct {
	Source   api.BlockedSource
	Fed      *bool
	Op       Op
	Cause    api.BlockedCause
	Refusals *[]api.RefusedCall
}

// announce orders a store write and its event against the removal of a seat, so
// a removed seat is never announced blocked after it is announced gone.
var announce sync.Mutex

// beforeAnnounce runs between the store write and its event. Tests set it.
var beforeAnnounce = func() {}

// Apply takes every reading of one pass before anything is emitted, so a pass
// that finds several causes announces one block.
func Apply(store *api.Store, ring events.Emitter, key string, readings ...Reading) {
	announce.Lock()
	defer announce.Unlock()
	sess, was, ok := store.UpdateBlocked(key, func(b *api.Blocked) {
		for _, r := range readings {
			apply(b, r)
		}
	})
	if !ok {
		return
	}
	beforeAnnounce()
	var shown api.BlockedCause
	is := false
	if sess.Blocked != nil {
		shown, is = sess.Blocked.Shown()
	}
	switch {
	case is && !was:
		events.Emit(ring, events.Event{
			Kind: events.KindSessionBlocked, Severity: events.SeverityWarning,
			Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Name,
			Message: fmt.Sprintf("%s blocked: %s from %s, reason %s", sess.Name, shown.Kind, shown.Source, shown.Reason),
		})
	case was && !is:
		unblocked(ring, sess)
	}
}

func apply(b *api.Blocked, r Reading) {
	if r.Fed != nil {
		b.Fed = slices.DeleteFunc(b.Fed, func(s api.BlockedSource) bool { return s == r.Source })
		if *r.Fed {
			b.Fed = append(b.Fed, r.Source)
		}
	}
	if r.Refusals != nil {
		b.Refusals = slices.DeleteFunc(b.Refusals, func(x api.RefusedCall) bool { return x.Source == r.Source })
		b.Refusals = Newest(append(b.Refusals, *r.Refusals...))
	}
	if r.Op == Keep {
		return
	}
	i := slices.IndexFunc(b.Causes, func(c api.BlockedCause) bool { return c.Source == r.Source })
	switch {
	case r.Op == Clear:
		if i >= 0 {
			b.Causes = slices.Delete(b.Causes, i, i+1)
		}
	case i < 0:
		b.Causes = append(b.Causes, r.Cause)
	default:
		// The same observation keeps its first since.
		next := r.Cause
		old := b.Causes[i]
		next.Since = old.Since
		if next == old {
			return
		}
		b.Causes[i] = r.Cause
	}
}

// Newest is the last api.MaxRefusals of list, which is oldest first.
func Newest(list []api.RefusedCall) []api.RefusedCall {
	if over := len(list) - api.MaxRefusals; over > 0 {
		return slices.Clone(list[over:])
	}
	return list
}

// Removed announces the end of a blocked seat that is being removed. A stream
// cause belongs to a finished run, whose removal is announced by nothing.
func Removed(ring events.Emitter, sess api.Session) {
	if sess.Blocked == nil || !slices.ContainsFunc(sess.Blocked.Causes, func(c api.BlockedCause) bool {
		return c.Source != api.BlockedFromStream
	}) {
		return
	}
	announce.Lock()
	defer announce.Unlock()
	unblocked(ring, sess)
}

func unblocked(ring events.Emitter, sess api.Session) {
	events.Emit(ring, events.Event{
		Kind: events.KindSessionUnblocked, Severity: events.SeverityInfo,
		Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Name,
		Message: sess.Name + " no longer blocked",
	})
}
