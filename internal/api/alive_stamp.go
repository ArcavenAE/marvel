package api

import "time"

// The daemon's last-alive stamp (docs/design/resume-on-boot.md section 1.3 and
// RB3): a one-key record in the store, like the suspend record, that says when
// the daemon last ran. Resume on boot reads it to tell a store that is fresh
// from one rehydrated after weeks. Status, not spec.

// PersistAliveStamp records that the daemon was alive at at. It refuses when
// bolt is not open.
//
// RB3 red: declared so the tests compile. Nothing is written until the green
// commit.
func (s *Store) PersistAliveStamp(at time.Time) error {
	return nil
}

// AliveStamp returns the stored stamp and true, or the zero time and false when
// there is none or bolt is not open.
//
// RB3 red: declared so the tests compile. It reports no stamp until the green
// commit.
func (s *Store) AliveStamp() (time.Time, bool, error) {
	return time.Time{}, false, nil
}
