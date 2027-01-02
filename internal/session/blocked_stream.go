package session

import (
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/blocked"
	"github.com/arcavenae/marvel/internal/panestate"
)

// The stream feeder (docs/design/blocked-state.md sections 3 and 4): a one-off
// run is read from its stream, once, at its end event.

// streamRefusalReason is the reason a harness's stream refusals carry. A
// harness not listed cannot tell a refusal in its stream.
var streamRefusalReason = map[string]string{"claude": "denied", "freehand": "guard"}

// streamReading is what a finished run's stream says. ok is false when it
// cannot be measured: no stream, no end event, refusals the adapter did not
// read, no adapter registry, or a harness that does not tell a refusal. The run
// is blocked when it reported failure and holds a refusal, and then the last
// refusal is the cause. The pane's exit status says nothing.
func (m *Manager) streamReading(sess api.Session, tail runTail) (blocked.Reading, bool) {
	if !tail.ended || !tail.refusalsRead || sess.Runtime.Mode != api.RuntimeModeHeadless || m.adapters == nil {
		return blocked.Reading{}, false
	}
	reason, known := streamRefusalReason[m.adapters.Resolve(sess.Runtime.Name).Name()]
	if !known {
		return blocked.Reading{}, false
	}
	at := tail.endAt
	if at.IsZero() {
		at = m.now()
	}
	list := []api.RefusedCall{}
	for _, d := range tail.refused {
		list = append(list, api.RefusedCall{
			At: at, Source: api.BlockedFromStream, Reason: reason,
			Tool: panestate.PlainName(d.Tool), CallID: panestate.PlainName(d.CallID),
		})
	}
	list = blocked.Newest(list)
	fed := true
	out := blocked.Reading{Source: api.BlockedFromStream, Fed: &fed, Refusals: &list}
	if tail.endFailed && len(list) > 0 {
		last := list[len(list)-1]
		out.Op, out.Cause = blocked.Set, api.BlockedCause{
			Kind: api.BlockedRefusal, Source: api.BlockedFromStream,
			Reason: reason, Tool: last.Tool, CallID: last.CallID, Since: at,
		}
	}
	return out, true
}

// applyStream records a finished run's reading on its session. A run that
// cannot be measured changes nothing.
func (m *Manager) applyStream(sess api.Session, tail runTail) {
	if reading, ok := m.streamReading(sess, tail); ok {
		blocked.Apply(m.store, m.Events, sess.Key(), reading)
	}
}
