package api

import "fmt"

// LibraryHold is a role whose library check or checked start was refused. No
// further check is made until the hold is released or the role's inputs change.
// Inputs is a hash, because a role's parameter values are never stored here.
type LibraryHold struct {
	Key    string `json:"key"` // workspace/team/role
	Inputs string `json:"inputs"`
	Reason string `json:"reason"`
}

// PutLibraryHold records a hold. The hold stands in memory even when the write
// to disk fails, so a full disk does not let the role be tried again. Such a
// hold is gone after a restart: the role is then checked again before anything
// starts, never started unchecked.
func (s *Store) PutLibraryHold(h LibraryHold) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.libraryHolds[h.Key] = h
	return s.persistPut(bucketLibraryHolds, h.Key, h)
}

// LibraryHold returns the hold of one role.
func (s *Store) LibraryHold(key string) (LibraryHold, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.libraryHolds[key]
	return h, ok
}

// LibraryHolds returns every hold.
func (s *Store) LibraryHolds() []LibraryHold {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]LibraryHold, 0, len(s.libraryHolds))
	for _, h := range s.libraryHolds {
		out = append(out, h)
	}
	return out
}

// DeleteLibraryHold drops a role's hold. It writes nothing when there is none.
func (s *Store) DeleteLibraryHold(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.libraryHolds[key]; !ok {
		return nil
	}
	if s.LibraryHoldDeleteFault != nil {
		if err := s.LibraryHoldDeleteFault(); err != nil {
			return fmt.Errorf("delete library hold %s: %w", key, err)
		}
	}
	if err := s.persistDelete(bucketLibraryHolds, key); err != nil {
		return fmt.Errorf("delete library hold %s: %w", key, err)
	}
	delete(s.libraryHolds, key)
	return nil
}
