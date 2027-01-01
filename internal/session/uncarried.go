package session

import (
	"maps"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/events"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// uncarriedCounts holds, per session key, how often each listed kind arrived
// (rtevents.Uncarried). It is in memory only, so a daemon restart starts it
// again.
type uncarriedCounts struct {
	mu sync.Mutex
	by map[string]*sessionCounts
}

// sessionCounts belongs to one session row, told apart from a later row of the
// same name by when it was created.
type sessionCounts struct {
	born time.Time
	n    map[string]int
}

// forwardStreamEvent hands one adapter event to the event ring, or counts it
// when it is a listed kind. The ring is short, so those would push real events
// out of it.
func (m *Manager) forwardStreamEvent(c coords, ev rtevents.Event) {
	// A late event of a deleted row has nowhere to be counted, so it rings
	// rather than vanish or land on a later row of the same name.
	if name, ok := rtevents.Uncarried(ev); ok && m.count(c.Session, c.Born, name) {
		return
	}
	events.Emit(m.Events, bridgeEvent(c, ev))
}

// rowBorn returns when the session row of key was created, and false once the
// row is deleted. Reading the row, rather than hooking each place that deletes
// one, is what keeps a finished run's counts and drops a deleted session's.
func (m *Manager) rowBorn(key string) (time.Time, bool) {
	if m.store == nil {
		return time.Time{}, true
	}
	sess, err := m.store.GetSession(key)
	if err != nil {
		return time.Time{}, false
	}
	return sess.CreatedAt, true
}

// CountUncarried adds one to a session's count of a listed kind.
func (m *Manager) CountUncarried(key, name string) {
	if born, ok := m.rowBorn(key); ok {
		m.count(key, born, name)
	}
}

// count adds one to the count of the row created at born, and reports false
// when that row is gone. A new entry first sweeps out those whose rows are.
// The row is read under uncarried.mu, so a late event cannot pass the check and
// then replace the entry of a later row that counted in between. Lock order is
// uncarried.mu, then the store's.
func (m *Manager) count(key string, born time.Time, name string) bool {
	m.uncarried.mu.Lock()
	defer m.uncarried.mu.Unlock()
	if row, ok := m.rowBorn(key); !ok || !row.Equal(born) {
		return false
	}
	c := m.uncarried.by[key]
	if c == nil || !c.born.Equal(born) {
		if m.uncarried.by == nil {
			m.uncarried.by = map[string]*sessionCounts{}
		}
		for k, old := range m.uncarried.by {
			if b, ok := m.rowBorn(k); !ok || !b.Equal(old.born) {
				delete(m.uncarried.by, k)
			}
		}
		c = &sessionCounts{born: born, n: map[string]int{}}
		m.uncarried.by[key] = c
	}
	c.n[name]++
	return true
}

// UncarriedEvents returns a copy of a session's counts, nil when it has none.
func (m *Manager) UncarriedEvents(key string) map[string]int {
	born, ok := m.rowBorn(key)
	m.uncarried.mu.Lock()
	defer m.uncarried.mu.Unlock()
	c := m.uncarried.by[key]
	if !ok || c == nil || !c.born.Equal(born) {
		return nil
	}
	return maps.Clone(c.n)
}
