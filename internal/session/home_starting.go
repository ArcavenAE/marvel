package session

// A seat's home exists before the session record names it, so the home sweep
// cannot learn of it from the records yet. homePrepMu covers the choosing and
// making of a home, and a confirmed sweep takes it before it acts on one. From
// there until Create returns the home is listed as starting.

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
