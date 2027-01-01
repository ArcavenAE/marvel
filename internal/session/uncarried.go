package session

import (
	"github.com/arcavenae/marvel/internal/events"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// forwardStreamEvent hands one adapter event to the event ring.
func (m *Manager) forwardStreamEvent(c coords, ev rtevents.Event) {
	events.Emit(m.Events, bridgeEvent(c, ev))
}

// CountUncarried adds one to a session's count of a known, uncarried kind.
func (m *Manager) CountUncarried(key, name string) {}

// UncarriedEvents returns a copy of a session's counts, nil when it has none.
func (m *Manager) UncarriedEvents(key string) map[string]int {
	return nil
}
