package api

import (
	"errors"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The daemon's last-alive stamp (docs/design/resume-on-boot.md section 1.3 and
// RB3): a one-key record in the store, like the suspend record, that says when
// the daemon last ran. Resume on boot reads it to tell a store that is fresh
// from one rehydrated after weeks. Status, not spec.

// bucketAlive holds the stamp. It is new in a schema-compatible way: OpenBolt
// creates a missing bucket, so an older database opens unchanged.
var bucketAlive = []byte("alive")

// aliveKey is the one key in bucketAlive.
const aliveKey = "daemon"

// ErrBoltNotOpen is what PersistAliveStamp returns when the store has no bolt
// file: a stamp a restart will not find is not saved.
var ErrBoltNotOpen = errors.New("bolt is not open")

// PersistAliveStamp records that the daemon was alive at at. It refuses with
// ErrBoltNotOpen when bolt is not open.
func (s *Store) PersistAliveStamp(at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bolt == nil {
		return fmt.Errorf("persist alive stamp: %w", ErrBoltNotOpen)
	}
	return s.persistPut(bucketAlive, aliveKey, at.UTC())
}

// AliveStamp returns the stored stamp and true, or the zero time and false when
// there is none or bolt is not open.
func (s *Store) AliveStamp() (time.Time, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.bolt == nil {
		return time.Time{}, false, nil
	}
	var (
		at    time.Time
		found bool
	)
	err := s.bolt.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketAlive).Get([]byte(aliveKey))
		if v == nil {
			return nil
		}
		found = true
		return at.UnmarshalJSON(v)
	})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read alive stamp: %w", err)
	}
	return at, found, nil
}
