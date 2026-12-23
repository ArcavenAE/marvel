package session

import "os"

// A seat's home exists before the session record names it, so the home sweep
// cannot learn of it from the records yet. homePrepMu covers the choosing and
// making of a home. A confirmed sweep takes it for its last checks on a home,
// and releases it before the slow work: a home it will remove is listed as
// being removed, which preparation reads and never waits for. From the choice
// until Create returns a home is listed as starting. Neither list is stored: a
// daemon that stops during a removal leaves an ordinary orphan home.

// markStarting lists home as the home of the seat with this session key, which
// is starting. The caller holds homePrepMu.
func (m *Manager) markStarting(key, home string) {
	m.homeMu.Lock()
	defer m.homeMu.Unlock()
	if m.startingHomes == nil {
		m.startingHomes = map[string]string{}
	}
	m.startingHomes[key] = home
}

// doneStarting drops the seat's mark, if it has one.
func (m *Manager) doneStarting(key string) {
	m.homeMu.Lock()
	defer m.homeMu.Unlock()
	delete(m.startingHomes, key)
}

// starting lists the homes of seats that are starting.
func (m *Manager) starting() []string {
	m.homeMu.Lock()
	defer m.homeMu.Unlock()
	out := make([]string, 0, len(m.startingHomes))
	for _, home := range m.startingHomes {
		out = append(out, home)
	}
	return out
}

// markRemoving lists home as being removed. The caller holds homePrepMu.
func (m *Manager) markRemoving(home string) (done func()) {
	m.homeMu.Lock()
	defer m.homeMu.Unlock()
	if m.removingHomes == nil {
		m.removingHomes = map[string]bool{}
	}
	m.removingHomes[home] = true
	return func() {
		m.homeMu.Lock()
		defer m.homeMu.Unlock()
		delete(m.removingHomes, home)
	}
}

// removing lists the homes a sweep is removing.
func (m *Manager) removing() []string {
	m.homeMu.Lock()
	defer m.homeMu.Unlock()
	out := make([]string, 0, len(m.removingHomes))
	for home := range m.removingHomes {
		out = append(out, home)
	}
	return out
}

// beingRemoved reports whether a sweep is removing the directory at dir. The
// caller holds homePrepMu, so no removal can start while it decides.
func (m *Manager) beingRemoved(dir string) bool {
	fi, err := os.Stat(dir)
	return err == nil && isRecorded(fi, statAll(m.removing()))
}
