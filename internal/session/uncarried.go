package session

import (
	"maps"
	"sync"

	"github.com/arcavenae/marvel/internal/events"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// uncarriedCounts holds, per session key, how often each listed kind arrived
// (rtevents.Uncarried). It is in memory only: a daemon restart starts it
// again, and a later session of the same name adds to it.
type uncarriedCounts struct {
	mu sync.Mutex
	by map[string]map[string]int
}

// forwardStreamEvent hands one adapter event to the event ring, or counts it
// when it is a listed kind. The ring is short, so those would push real events
// out of it.
func (m *Manager) forwardStreamEvent(c coords, ev rtevents.Event) {
	if name, ok := rtevents.Uncarried(ev); ok {
		m.CountUncarried(c.Session, name)
		return
	}
	events.Emit(m.Events, bridgeEvent(c, ev))
}

// CountUncarried adds one to a session's count of a listed kind.
func (m *Manager) CountUncarried(key, name string) {
	m.uncarried.mu.Lock()
	defer m.uncarried.mu.Unlock()
	if m.uncarried.by == nil {
		m.uncarried.by = map[string]map[string]int{}
	}
	if m.uncarried.by[key] == nil {
		m.uncarried.by[key] = map[string]int{}
	}
	m.uncarried.by[key][name]++
}

// UncarriedEvents returns a copy of a session's counts, nil when it has none.
func (m *Manager) UncarriedEvents(key string) map[string]int {
	m.uncarried.mu.Lock()
	defer m.uncarried.mu.Unlock()
	return maps.Clone(m.uncarried.by[key])
}
