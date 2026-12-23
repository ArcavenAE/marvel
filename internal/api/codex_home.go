package api

import "path/filepath"

// CodexHome is the record that marvel made the codex home at Path for one seat
// and one login directory. marvel uses a codex home again only through such a
// record (docs/design/codex-account-failover.md section 2.2 step 4). It is kept
// in the store and not in the home, where the seat could change it.
type CodexHome struct {
	Session string `json:"session"` // full session key, workspace included
	Login   string `json:"login"`
	Path    string `json:"path"`
	// Scope is the digest of the write rule the home was made for, empty for a
	// seat with no write_paths.
	Scope string `json:"scope,omitempty"`
}

// Key names the record: one for each seat and login directory.
func (h CodexHome) Key() string { return h.Session + "\x00" + h.Login }

// CodexHome returns the codex home recorded for this seat and login directory.
func (s *Store) CodexHome(session, login string) (path string, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.codexHomes[CodexHome{Session: session, Login: login}.Key()]
	if !ok {
		return "", false
	}
	return h.Path, true
}

// CodexHomeScope returns the write scope digest of the home recorded for this
// seat and login directory.
func (s *Store) CodexHomeScope(session, login string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if h, ok := s.codexHomes[CodexHome{Session: session, Login: login}.Key()]; ok {
		return h.Scope
	}
	return ""
}

// PutCodexHome stores a record, in place of any other for its seat and login.
func (s *Store) PutCodexHome(h CodexHome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.persistPut(bucketCodexHomes, h.Key(), h); err != nil {
		return err
	}
	s.codexHomes[h.Key()] = &h
	return nil
}

// DeleteCodexHomesAt removes every record naming the home at path, for a home
// that is gone.
func (s *Store) DeleteCodexHomesAt(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path = filepath.Clean(path)
	for key, h := range s.codexHomes {
		if filepath.Clean(h.Path) != path {
			continue
		}
		if err := s.persistDelete(bucketCodexHomes, key); err != nil {
			return err
		}
		delete(s.codexHomes, key)
	}
	return nil
}
