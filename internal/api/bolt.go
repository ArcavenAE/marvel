package api

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/arcavenae/marvel/internal/timing"
	bolt "go.etcd.io/bbolt"
	boltErrors "go.etcd.io/bbolt/errors"
)

// L2 (durable record) for marvel's authoritative state — bbolt-backed
// write-ahead log behind the in-memory Store. Opens optionally via
// OpenBolt; default NewStore() stays in-memory only so existing tests
// don't pay the persistence cost.
//
// Persisted: Workspaces, Teams (incl. Roles + ShiftState), Sessions
// (incl. PaneID, State, Generation, Runtime, restart counters, CreatedAt),
// Endpoints, RoleHealth, ScheduleStatus. Volatile session fields (LastHeartbeat,
// HealthState, LastHealthCheck, PID) are persisted with the rest of the
// struct but treated as may-be-stale on rehydrate; the reconciler
// refreshes them. HeartbeatArrivedAt is persisted too, but ArrivalUptime is
// not, so a stored arrival never reads as one this daemon received.
//
// A STREAM-DERIVED SessionContext block is the exception: rehydrate zeroes
// it, because nothing refreshes it after a restart. The FIFO reader is gone
// and an adopted pane has no instance entry, so marvel will never produce
// another reading for a session it inherits. An absent CTX% after a restart
// is honest; a frozen percentage indistinguishable from a live one is not.
//
// A cooperative-heartbeat reading survives, as it did before the accountant
// existed: the agent that sent it keeps sending, so it is may-be-stale in
// the same way as the LastHeartbeat beside it, not orphaned. The two are
// told apart by ContextRequests, which only the accountant writes.
// Its spend slice (SpendOut, SpendPromptTokens, OutRate) is the one part
// that is kept for every source: the counters are cumulative, so a kept total
// is a lower bound, and the rate cell expires on its own.
//
// RoleHealth is the one bucket with no in-memory mirror here: its live
// copy is team.Controller's roleHealth map, and the Store is only the
// write-through record. See RoleHealthRecord.
//
// See orc question-marvel-transaction-log + finding-048 for the
// architectural reasoning.

var (
	bucketWorkspaces = []byte("workspaces")
	bucketTeams      = []byte("teams")
	bucketSessions   = []byte("sessions")
	bucketEndpoints  = []byte("endpoints")
	bucketPolicies   = []byte("policies")
	// bucketAccounts is new in a schema-compatible way: OpenBolt creates a
	// missing bucket, so an older database opens unchanged, and an older binary
	// leaves the bucket alone.
	bucketAccounts = []byte("accounts")
	// bucketFailovers holds the stored failover policies (I-1076 FO3), new in
	// the same schema-compatible way as bucketAccounts.
	bucketFailovers = []byte("failovers")
	// bucketFailoverOverrides and bucketFailoverHolds hold the account override
	// records and the failover holds (I-1104 FO5), new in the same
	// schema-compatible way.
	bucketFailoverOverrides = []byte("failover_overrides")
	bucketFailoverMoves     = []byte("failover_moves")
	bucketFailoverHolds     = []byte("failover_holds")
	bucketRoleHealth        = []byte("role_health")
	// bucketCodexHomes holds the record of each codex home marvel made, new in
	// the same schema-compatible way.
	bucketCodexHomes = []byte("codex_homes")
	// bucketScheduleStatus is new in a schema-compatible way: OpenBolt
	// creates a missing bucket, so an older database opens unchanged.
	bucketScheduleStatus = []byte("schedule_status")
	// bucketCadenceStatus is new the same way: a declared cadence's slot
	// clock and slot records.
	bucketCadenceStatus = []byte("cadence_status")
	// bucketLibraryHolds is new the same way: a role held after a refused
	// library check.
	bucketLibraryHolds = []byte("library_holds")
	bucketMeta         = []byte("meta")
)

var (
	metaKeyResourceVersion = []byte("resource_version")
	metaKeySchemaVersion   = []byte("schema_version")
)

// boltSchemaVersion is the on-disk schema version. Bumped when the
// bucket layout or record format changes incompatibly, or when a record
// needs a one-time pass. OpenBolt refuses a database newer than the binary
// and migrates a version-1 database; version 2 stamps the teams that had no
// root so they keep their place (see migrateV1 and
// docs/design/seat-bootstrap.md section 3).
const boltSchemaVersion uint64 = 2

// allBuckets is the canonical set of buckets bolt initializes on Open.
// Listed here so test helpers can iterate them.
var allBuckets = [][]byte{
	bucketWorkspaces,
	bucketTeams,
	bucketSessions,
	bucketEndpoints,
	bucketPolicies,
	bucketAccounts,
	bucketFailovers,
	bucketFailoverOverrides,
	bucketFailoverHolds,
	bucketFailoverMoves,
	bucketCodexHomes,
	bucketRoleHealth,
	bucketScheduleStatus,
	bucketCadenceStatus,
	bucketDutyReadiness,
	bucketExposure,
	bucketExposureSeal,
	bucketSuspend,
	bucketResumeJournal,
	bucketAlive,
	bucketLibraryHolds,
	bucketMeta,
}

// OpenBolt enables persistence on the Store. The bbolt DB at `path` is
// opened (created if absent), buckets are initialized, the schema
// version is checked, and any existing records are rehydrated into
// in-memory state.
//
// Must be called before the Store is used for writes if persistence
// is desired. Calling OpenBolt on a Store that has already accepted
// in-memory writes is undefined — the rehydrate would clobber the
// in-memory state. The intended call site is daemon startup, before
// the reconciler or any RPC handler has had a chance to mutate the
// store.
//
// Concurrent OpenBolt calls are not safe. Single-host, single-daemon
// assumption.
func (s *Store) OpenBolt(path string) error {
	return s.OpenBoltWithOptions(path, BoltOptions{})
}

// OpenBoltWithOptions is OpenBolt with the migration inputs.
func (s *Store) OpenBoltWithOptions(path string, opts BoltOptions) error {
	if s.bolt != nil {
		return fmt.Errorf("bolt already open at %s", s.boltPath)
	}
	if err := ensureParentDir(path); err != nil {
		return err
	}
	lockTimeout := opts.LockTimeout
	if lockTimeout <= 0 {
		lockTimeout = 5 * time.Second
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: lockTimeout})
	if err != nil {
		if errors.Is(err, boltErrors.ErrTimeout) {
			return fmt.Errorf("open bbolt at %s: %w: %w", path, ErrBoltLocked, err)
		}
		return fmt.Errorf("open bbolt at %s: %w", path, err)
	}

	version, err := onDiskSchemaVersion(db)
	if err != nil {
		_ = db.Close()
		return err
	}
	switch {
	case version > boltSchemaVersion:
		_ = db.Close()
		return fmt.Errorf("on-disk schema version %d is newer than binary's %d: refusing to load",
			version, boltSchemaVersion)
	case version == 1:
		if err = migrateV1(db, path, opts); err != nil {
			_ = db.Close()
			return err
		}
	case version != 0 && version < boltSchemaVersion:
		_ = db.Close()
		return fmt.Errorf("on-disk schema version %d is older than binary's %d: no migration from it", version, boltSchemaVersion)
	}

	// Initialize buckets + write schema version on first open. Wrapped
	// in a single Update so partial initialization can't leave the file
	// in a half-initialized state.
	if err := db.Update(func(tx *bolt.Tx) error {
		for _, name := range allBuckets {
			if _, berr := tx.CreateBucketIfNotExists(name); berr != nil {
				return fmt.Errorf("create bucket %s: %w", string(name), berr)
			}
		}
		meta := tx.Bucket(bucketMeta)
		if meta.Get(metaKeySchemaVersion) == nil {
			if perr := meta.Put(metaKeySchemaVersion, encodeUint64(boltSchemaVersion)); perr != nil {
				return fmt.Errorf("write schema version: %w", perr)
			}
		}
		return nil
	}); err != nil {
		_ = db.Close()
		return err
	}

	s.bolt = db
	s.boltPath = path

	if err := s.rehydrate(); err != nil {
		_ = db.Close()
		s.bolt = nil
		s.boltPath = ""
		return fmt.Errorf("rehydrate from %s: %w", path, err)
	}
	// Orphan readiness rows are removed here, after the read-only load, so a
	// seat respawned under the same name never inherits a dead seat's record.
	if err := s.purgeOrphanDuties(); err != nil {
		_ = db.Close()
		s.bolt = nil
		s.boltPath = ""
		return fmt.Errorf("purge orphan readiness from %s: %w", path, err)
	}

	return nil
}

// CloseBolt flushes pending writes and closes the bbolt DB. Safe to
// call when bolt was never opened (returns nil).
func (s *Store) CloseBolt() error {
	if s.bolt == nil {
		return nil
	}
	db := s.bolt
	s.bolt = nil
	s.boltPath = ""
	// The last-written bytes describe the file just closed, not whichever file
	// is opened next.
	s.persisted = nil
	return db.Close()
}

// Checkpoint forces an fsync of pending writes without closing the DB.
// Called from daemon shutdown (both the detach and teardown paths, just
// before CloseBolt) and from Daemon.Checkpoint, the seam a future
// syscall.Exec self-update uses to flush before handing the process
// over. Safe to call when bolt was never opened.
func (s *Store) Checkpoint() error {
	if s.bolt == nil {
		return nil
	}
	// Write the spend the interval has been holding back (marvel#777), so a
	// detach, a teardown and a re-exec leave the file at the live totals.
	s.mu.Lock()
	s.flushSpendLocked()
	s.mu.Unlock()
	return s.bolt.Sync()
}

// BoltPath returns the path of the open bbolt file, or empty string if
// bolt is not open. Used by tests and observability.
func (s *Store) BoltPath() string {
	return s.boltPath
}

// rehydrate loads every persisted record from bbolt into the in-memory
// state. The caller must hold the write lock — but we don't take it
// here because OpenBolt is documented to be called pre-use, where no
// concurrent readers exist. Lock acquisition is deferred to the
// reflexive invariant: rehydrate is called from OpenBolt only.
//
// Records are deserialized via cloneSession / cloneTeam helpers to
// match the path used by every other Store method, keeping snapshot
// semantics consistent.
func (s *Store) rehydrate() error {
	return s.bolt.View(func(tx *bolt.Tx) error {
		// Workspaces
		if err := tx.Bucket(bucketWorkspaces).ForEach(func(_, v []byte) error {
			var w Workspace
			if err := json.Unmarshal(v, &w); err != nil {
				return fmt.Errorf("unmarshal workspace: %w", err)
			}
			if err := rehydrateNameError("workspaces", w.Key(), nameField{"workspace", w.Name}); err != nil {
				s.skipRehydrated(err)
				return nil
			}
			s.workspaces[w.Key()] = &w
			return nil
		}); err != nil {
			return err
		}
		if err := tx.Bucket(bucketLibraryHolds).ForEach(func(k, v []byte) error {
			var h LibraryHold
			if err := json.Unmarshal(v, &h); err != nil {
				return fmt.Errorf("unmarshal library hold %s: %w", string(k), err)
			}
			s.libraryHolds[string(k)] = h
			return nil
		}); err != nil {
			return err
		}
		// Teams
		if err := tx.Bucket(bucketTeams).ForEach(func(_, v []byte) error {
			var t Team
			if err := json.Unmarshal(v, &t); err != nil {
				return fmt.Errorf("unmarshal team: %w", err)
			}
			if err := rehydrateNameError("teams", t.Key(), nameField{"workspace", t.Workspace}, nameField{"team", t.Name}); err != nil {
				s.skipRehydrated(err)
				return nil
			}
			// A scheduled role stored before apply refused it loads held: it
			// never launches, and its siblings load as before. A re-apply of a
			// valid manifest replaces the role and clears the mark.
			for i := range t.Roles {
				if len(t.Roles[i].UnknownKeys) > 0 {
					log.Printf("rehydrate: team %s role %s is held: %s", t.Key(), t.Roles[i].Name, t.Roles[i].Held)
					continue
				}
				if why := StoredScheduleRefusal(t.Roles[i]); why != "" {
					t.Roles[i].Held = why
					log.Printf("rehydrate: team %s role %s is a stored scheduled role refused now and is held: %s", t.Key(), t.Roles[i].Name, why)
				}
			}
			t.rekeyShiftRequests()
			s.teams[t.Key()] = &t
			return nil
		}); err != nil {
			return err
		}
		// Sessions
		if err := tx.Bucket(bucketSessions).ForEach(func(_, v []byte) error {
			var sess Session
			if err := json.Unmarshal(v, &sess); err != nil {
				return fmt.Errorf("unmarshal session: %w", err)
			}
			// The blocked record is not carried over a restart: the feeders
			// derive it again (docs/design/blocked-state.md section 5).
			sess.Blocked = nil
			// An ad hoc run (marvel run) can carry no team or role, so an
			// empty field is not a name and passes; a set one must be in class.
			if err := rehydrateNameError("sessions", sess.Key(), setFields(
				nameField{"workspace", sess.Workspace}, nameField{"team", sess.Team}, nameField{"role", sess.Role})...); err != nil {
				return err
			}
			// Nothing can refresh a STREAM reading for a session this
			// daemon did not launch, so drop it rather than serve a frozen
			// percentage. A heartbeat reading is refreshed by the agent
			// itself and survives. See the persistence note at the top of
			// the file.
			//
			// Keyed on the declared producer, not on "has a request count":
			// an accountant reading that never resolved a window looks
			// identical to a heartbeat by field shape, so the old test
			// dropped some readings it should have kept and kept some it
			// should have dropped. See aae-orc-ibu9.
			//
			// The ContextRequests arm is the pre-ContextSource legacy
			// case: marvel upgrades in place (daemon reexec), so a bolt
			// file written by an older binary carries readings with no
			// declared producer. Only the accountant ever wrote a request
			// count, so it is a sound legacy marker. Remove once no
			// supported upgrade path crosses this boundary.
			if sess.ContextSource == ContextSourceAccountant ||
				(sess.ContextSource == ContextSourceNone && sess.ContextRequests > 0) {
				// The spend slice is cumulative, so it is a lower bound and the
				// exact total up to where the stream ended, not an occupancy
				// that has gone stale. It crosses the clear; the rate cell
				// carries its own validity and reads "?" once that passes
				// (aae-orc-88bm0).
				out, prompt, rate, partial, tail := sess.SpendOut, sess.SpendPromptTokens, sess.OutRate, sess.SpendPartial, sess.SpendTail
				fresh, read, write := sess.SpendFresh, sess.SpendCacheRead, sess.SpendCacheWrite
				sess.SessionContext = SessionContext{}
				sess.SpendOut, sess.SpendPromptTokens, sess.OutRate, sess.SpendPartial, sess.SpendTail = out, prompt, rate, partial, tail
				sess.SpendFresh, sess.SpendCacheRead, sess.SpendCacheWrite = fresh, read, write
			}
			s.sessions[sess.Key()] = &sess
			s.noteTask(sess.Key(), sess.Task)
			return nil
		}); err != nil {
			return err
		}
		// Endpoints
		if err := tx.Bucket(bucketEndpoints).ForEach(func(_, v []byte) error {
			var e Endpoint
			if err := json.Unmarshal(v, &e); err != nil {
				return fmt.Errorf("unmarshal endpoint: %w", err)
			}
			if err := rehydrateNameError("endpoints", e.Key(), nameField{"workspace", e.Workspace}, nameField{"endpoint", e.Name}); err != nil {
				s.skipRehydrated(err)
				return nil
			}
			s.endpoints[e.Key()] = &e
			return nil
		}); err != nil {
			return err
		}
		// Policies
		if err := tx.Bucket(bucketPolicies).ForEach(func(_, v []byte) error {
			var p Policy
			if err := json.Unmarshal(v, &p); err != nil {
				return fmt.Errorf("unmarshal policy: %w", err)
			}
			if err := rehydrateNameError("policies", p.Key(), nameField{"workspace", p.Workspace}, nameField{"policy", p.Name}); err != nil {
				return err
			}
			s.policies[p.Key()] = &p
			return nil
		}); err != nil {
			return err
		}
		// Declared accounts
		if err := tx.Bucket(bucketAccounts).ForEach(func(_, v []byte) error {
			var a Account
			if err := json.Unmarshal(v, &a); err != nil {
				return fmt.Errorf("unmarshal account: %w", err)
			}
			if err := ValidateName("account", a.Name); err != nil {
				s.skipRehydrated(fmt.Errorf("accounts %q: %w", a.Name, err))
				return nil
			}
			s.accounts[a.Name] = &a
			return nil
		}); err != nil {
			return err
		}
		// Failover policies
		if err := tx.Bucket(bucketFailovers).ForEach(func(_, v []byte) error {
			var f Failover
			if err := json.Unmarshal(v, &f); err != nil {
				return fmt.Errorf("unmarshal failover: %w", err)
			}
			if err := ValidateName("failover", f.Name); err != nil {
				s.skipRehydrated(fmt.Errorf("failovers %q: %w", f.Name, err))
				return nil
			}
			s.failovers[f.Key()] = &f
			return nil
		}); err != nil {
			return err
		}
		// Failover overrides and holds
		if err := tx.Bucket(bucketFailoverOverrides).ForEach(func(_, v []byte) error {
			var o FailoverOverride
			if err := json.Unmarshal(v, &o); err != nil {
				return fmt.Errorf("unmarshal failover override: %w", err)
			}
			s.failoverOverrides[o.Key()] = &o
			return nil
		}); err != nil {
			return err
		}
		if err := tx.Bucket(bucketFailoverHolds).ForEach(func(_, v []byte) error {
			var h FailoverHold
			if err := json.Unmarshal(v, &h); err != nil {
				return fmt.Errorf("unmarshal failover hold: %w", err)
			}
			s.failoverHolds[h.Key()] = &h
			return nil
		}); err != nil {
			return err
		}
		if err := s.loadFailoverMoves(tx); err != nil {
			return err
		}
		if err := tx.Bucket(bucketCodexHomes).ForEach(func(_, v []byte) error {
			var h CodexHome
			if err := json.Unmarshal(v, &h); err != nil {
				return fmt.Errorf("unmarshal codex home: %w", err)
			}
			s.codexHomes[h.Key()] = &h
			return nil
		}); err != nil {
			return err
		}
		// Schedule status
		if err := tx.Bucket(bucketScheduleStatus).ForEach(func(k, v []byte) error {
			var st ScheduleStatus
			if err := json.Unmarshal(v, &st); err != nil {
				return fmt.Errorf("unmarshal schedule status %s: %w", string(k), err)
			}
			st.Key = string(k)
			s.scheduleStatus[st.Key] = &st
			return nil
		}); err != nil {
			return err
		}
		// Cadence status
		if err := tx.Bucket(bucketCadenceStatus).ForEach(func(k, v []byte) error {
			var st CadenceStatus
			if err := json.Unmarshal(v, &st); err != nil {
				return fmt.Errorf("unmarshal cadence status %s: %w", string(k), err)
			}
			st.Key = string(k)
			s.cadenceStatus[st.Key] = &st
			return nil
		}); err != nil {
			return err
		}
		// Seat readiness
		if err := s.rehydrateDuties(tx); err != nil {
			return err
		}
		// Slot exposure records
		return s.rehydrateExposures(tx)
	})
}

// persistPut writes a single record to bbolt and bumps the resource-
// version counter atomically. Called from mutation paths under the
// Store's write lock. Returns nil if bolt isn't open (in-memory-only
// mode is the default).
//
// The resource-version bump is per-transaction, so a Create+Update
// pair appears as two version increments — useful for future watch-
// resumption work. Single-host; concurrent transactions on the same
// bucket serialize on bbolt's internal lock.
func (s *Store) persistPut(bucket []byte, key string, value any) error {
	if s.bolt == nil {
		return nil
	}
	value = stored(value)
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal %s/%s: %w", bucket, key, err)
	}
	return s.putBytes(bucket, key, data, compareImage(value, data))
}

// putBytes writes one already-marshalled record and bumps the version, in one
// transaction, and remembers image as what the file now holds for the key.
func (s *Store) putBytes(bucket []byte, key string, data, image []byte) error {
	err := s.boltUpdate(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucket).Put([]byte(key), data); err != nil {
			return fmt.Errorf("put %s/%s: %w", bucket, key, err)
		}
		return bumpVersion(tx)
	})
	if err != nil {
		return err
	}
	s.rememberPersisted(bucket, key, image)
	return nil
}

// persistedKey names a record in the last-written map.
func persistedKey(bucket []byte, key string) string { return string(bucket) + "/" + key }

// rememberPersisted records the bytes last written to the file for a record.
// Callers hold the Store's write lock.
func (s *Store) rememberPersisted(bucket []byte, key string, data []byte) {
	if s.persisted == nil {
		s.persisted = map[string][]byte{}
	}
	s.persisted[persistedKey(bucket, key)] = data
}

// persistPutIfChanged is persistPut that skips the transaction, and with it the
// sync and the version bump, when the record's bytes equal the bytes last
// written for that key. It compares with what the FILE holds, not with the
// record before the update: UpdateSessionContext, UpdateSessionSpend and the
// like change memory only and rely on the next persist to carry them, so a
// no-op UpdateSession after one of them still has bytes to write. A key not
// yet written in this process always writes. marvel#1214 measured one
// unchanged rewrite per running session per reconcile pass and per limits tick.
func (s *Store) persistPutIfChanged(bucket []byte, key string, value any) error {
	if s.bolt == nil {
		return nil
	}
	last, seen := s.persisted[persistedKey(bucket, key)]
	data, image, changed, err := s.encodeIfChanged(value, last, seen)
	if err != nil {
		return fmt.Errorf("marshal %s/%s: %w", bucket, key, err)
	}
	if !changed {
		return nil
	}
	return s.putBytes(bucket, key, data, image)
}

// encodeIfChanged encodes a record for the skip-if-unchanged compare and
// reports whether it differs from last, the compare image written for it before
// (seen says whether there is one). The compare image is the record's marshalled
// bytes with the fields that change on every tick and carry nothing a restart
// needs cleared. Today that is a session's LastHealthCheck, the time
// evaluateHealth last ran a heartbeat check; nothing reads it back (marvel#1214),
// and a restart only needs the verdict, which HealthState and FailureCount hold.
// The file still gets the full record whenever anything else changes, so the
// field it holds is at most one change old.
//
// The image is encoded first and alone: a record with nothing to clear has an
// image equal to its data, and one with a LastHealthCheck gets its full encode
// only when the compare says it will be written. data is nil when changed is
// false.
func (s *Store) encodeIfChanged(value any, last []byte, seen bool) (data, image []byte, changed bool, err error) {
	value = stored(value)
	sess, isSession := value.(*Session)
	if isSession && !sess.LastHealthCheck.IsZero() {
		c := *sess
		c.LastHealthCheck = time.Time{}
		image, err = s.marshalCounted(&c)
		if err != nil {
			return nil, nil, false, err
		}
		if seen && bytes.Equal(last, image) {
			return nil, nil, false, nil
		}
		data, err = s.marshalCounted(value)
		if err != nil {
			return nil, nil, false, err
		}
		return data, image, true, nil
	}
	data, err = s.marshalCounted(value)
	if err != nil {
		return nil, nil, false, err
	}
	if seen && bytes.Equal(last, data) {
		return nil, nil, false, nil
	}
	return data, data, true, nil
}

// marshalCounted is json.Marshal for the compare, counted in s.encodes. The
// caller holds the Store's lock.
func (s *Store) marshalCounted(v any) ([]byte, error) {
	s.encodes++
	return json.Marshal(v)
}

// compareImage is the compare form of a record whose data is already encoded:
// data itself, or for a session with a LastHealthCheck the encode without it.
// persistPut, which always writes, uses it to remember what it wrote.
func compareImage(value any, data []byte) []byte {
	sess, ok := value.(*Session)
	if !ok || sess.LastHealthCheck.IsZero() {
		return data
	}
	c := *sess
	c.LastHealthCheck = time.Time{}
	img, err := json.Marshal(&c)
	if err != nil {
		return data
	}
	return img
}

// stored is the form of a record that is written: a session without its
// blocked record, which is not persisted (blocked.go).
func stored(value any) any {
	sess, ok := value.(*Session)
	if !ok || sess.Blocked == nil {
		return value
	}
	c := *sess
	c.Blocked = nil
	return &c
}

// persistDelete removes a single record from bbolt and bumps the
// resource-version counter atomically. Returns nil if bolt isn't open.
func (s *Store) persistDelete(bucket []byte, key string) error {
	if s.bolt == nil {
		return nil
	}
	err := s.boltUpdate(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucket).Delete([]byte(key)); err != nil {
			return fmt.Errorf("delete %s/%s: %w", bucket, key, err)
		}
		return bumpVersion(tx)
	})
	if err == nil {
		delete(s.persisted, persistedKey(bucket, key))
	}
	return err
}

// RoleHealthRecord is the durable form of a role's crash-loop state:
// restart count, last restart, and the deadline before which the
// reconciler refuses to spawn a replacement. Key is workspace/team/role,
// matching team.Controller's map key.
//
// Unlike every other persisted type, RoleHealth has no in-memory mirror
// inside the Store. The controller's map is the live copy and this
// bucket is what it writes through to. So the three methods below read
// and write bbolt directly instead of a Store map, and rehydrate()
// leaves this bucket alone: the controller pulls it in via
// RehydrateRoleHealth at daemon start.
//
// Without this, a role frozen at MaxRestarts saturation came back from
// a daemon restart with an empty counter and got a free respawn: the
// gap bolt.go's package doc used to list as the L2 leftover.
type RoleHealthRecord struct {
	Key           string    `json:"key"`
	RestartCount  int       `json:"restart_count"`
	LastRestartAt time.Time `json:"last_restart_at"`
	BackoffUntil  time.Time `json:"backoff_until"`
}

// PersistRoleHealth writes one role's crash-loop state. No-op when bolt
// is not open.
func (s *Store) PersistRoleHealth(rec RoleHealthRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistPut(bucketRoleHealth, rec.Key, rec)
}

// ListRoleHealth returns every persisted role-health record. Returns nil
// when bolt is not open, so a caller in in-memory-only mode starts with
// an empty map, the pre-L2 behavior.
func (s *Store) ListRoleHealth() ([]RoleHealthRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.bolt == nil {
		return nil, nil
	}
	var out []RoleHealthRecord
	if err := s.bolt.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketRoleHealth).ForEach(func(k, v []byte) error {
			var rec RoleHealthRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return fmt.Errorf("unmarshal role health %s: %w", string(k), err)
			}
			if rec.Key == "" {
				rec.Key = string(k)
			}
			out = append(out, rec)
			return nil
		})
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteRoleHealth removes one role's crash-loop state. The controller's
// cascade-clear paths call this so a re-applied manifest doesn't inherit
// a frozen backoff window from a prior generation of the same role name.
func (s *Store) DeleteRoleHealth(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistDelete(bucketRoleHealth, key)
}

// boltUpdate runs fn in one bbolt write transaction and counts it. Every
// runtime write path (persistPut, persistDelete, the exposure commit and the
// orphan-duty purge) goes through it, so BoltUpdates is the number of
// transactions, and so of syncs, the Store has started.
func (s *Store) boltUpdate(fn func(tx *bolt.Tx) error) error {
	if s.failWrite != nil {
		if err := s.failWrite(); err != nil {
			return err
		}
	}
	s.boltUpdates.Add(1)
	start := time.Now()
	err := s.bolt.Update(fn)
	// The duration is recorded once per transaction, whatever its outcome. An
	// overrun event goes through events.Emit, which reads TaskOf, a lookup that
	// takes no store lock, so recording here is safe under s.mu. Nil records
	// nothing.
	s.timing.Load().Record(timing.SiteStoreWrite, time.Since(start))
	return err
}

// SetTiming sets where each bbolt write transaction's duration is recorded
// (the store-write site, I-451). It may be set while the store is in use; nil
// records nothing.
func (s *Store) SetTiming(r *timing.Registry) { s.timing.Store(r) }

// BoltUpdates reports how many bbolt write transactions this Store has
// started since it was made. It is a measurement aid: the daemon never reads
// it.
func (s *Store) BoltUpdates() int64 { return s.boltUpdates.Load() }

// ResourceVersion returns the current monotonic version counter — the
// resourceVersion analog from kubernetes. Bumped on every persisted
// mutation. Returns 0 if bolt is not open.
func (s *Store) ResourceVersion() uint64 {
	if s.bolt == nil {
		return 0
	}
	var v uint64
	_ = s.bolt.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketMeta).Get(metaKeyResourceVersion)
		v = decodeUint64(raw)
		return nil
	})
	return v
}

// bumpVersion increments the monotonic resource-version counter inside
// the given bbolt transaction. Idempotent within a tx (writes once per
// commit). Single-host single-writer assumption — no need for compare-
// and-swap.
func bumpVersion(tx *bolt.Tx) error {
	meta := tx.Bucket(bucketMeta)
	cur := decodeUint64(meta.Get(metaKeyResourceVersion))
	return meta.Put(metaKeyResourceVersion, encodeUint64(cur+1))
}

// encodeUint64 / decodeUint64 are the on-disk representation for the
// version counter (and any future numeric meta keys). Big-endian so
// lexicographic byte order matches numeric order — useful if we ever
// want to range-scan version keys.
func encodeUint64(v uint64) []byte {
	out := make([]byte, 8)
	binary.BigEndian.PutUint64(out, v)
	return out
}

func decodeUint64(b []byte) uint64 {
	if len(b) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

// ensureParentDir creates the parent directory of `path` if it doesn't
// exist. bbolt requires the parent to exist before Open.
func ensureParentDir(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	return nil
}

// ErrBoltLocked is wrapped by an open that gave up waiting for the file lock,
// which another process holds.
var ErrBoltLocked = errors.New("state file lock is held by another process")

// BoltOptions are the inputs the v1 to v2 migration needs that the file does
// not hold.
type BoltOptions struct {
	// LockTimeout is how long an open waits for another process to release
	// the file lock. Zero means the 5s default.
	LockTimeout time.Duration
	// LegacyCwd is the directory a team with no resolvable root is stamped
	// with. Empty means the process's working directory at the time of the
	// migration.
	LegacyCwd string
}

// LegacyStamp records one team stamped by the migration.
type LegacyStamp struct {
	TeamKey string
	Dir     string
}

// LegacyStamps returns the teams that currently hold a legacy stamp, read from
// the persisted records rather than from what this open migrated. The daemon
// announces them at every start, so a crash between the migration's commit and
// the announcement loses nothing, and a restart repeats the reminder to declare
// a root until the operator does.
func (s *Store) LegacyStamps() []LegacyStamp {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []LegacyStamp
	for key, t := range s.teams {
		if t.WorkDirSource == WorkDirSourceLegacy {
			out = append(out, LegacyStamp{TeamKey: key, Dir: t.WorkDir})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TeamKey < out[j].TeamKey })
	return out
}

// boltMigrationFault, when set by a test, is called at named stages of the
// migration ("backup", "stamp") and its error aborts that stage.
var boltMigrationFault func(stage string) error

func migrationFault(stage string) error {
	if boltMigrationFault == nil {
		return nil
	}
	return boltMigrationFault(stage)
}

// onDiskSchemaVersion reads the version a file carries: zero for a file with
// no meta bucket or no version, which is a fresh store.
func onDiskSchemaVersion(db *bolt.DB) (uint64, error) {
	var v uint64
	err := db.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bucketMeta)
		if meta == nil {
			return nil
		}
		if raw := meta.Get(metaKeySchemaVersion); raw != nil {
			v = decodeUint64(raw)
		}
		return nil
	})
	return v, err
}

// migrateV1 upgrades a version-1 store in place. It writes `<store>.v1.bak`
// first, because the old binary refuses a newer store and nothing else keeps
// a way back; then, in one transaction, stamps every team that has no workdir
// of its own with the directory the daemon started in and writes version 2.
// The transaction commits whole or not at all. The backup is never
// overwritten: an existing one means an earlier migration was interrupted or
// the file is stale, and the daemon refuses to guess which.
//
// Every team with an empty workdir is stamped, whatever its workspace holds: a
// v1 store can carry a workspace root, but a team that resolves to the live
// root at spawn moves when another team's apply moves that root.
func migrateV1(db *bolt.DB, path string, opts BoltOptions) error {
	bak := path + ".v1.bak"
	if _, err := os.Lstat(bak); err == nil {
		return fmt.Errorf("%s exists beside a v1 store: a previous migration was interrupted, or the file is a stale backup. Move it aside and restart", bak)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check for backup %s: %w", bak, err)
	}

	cwd := opts.LegacyCwd
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("migrate v1 store: the daemon's working directory is unknown: %w", err)
		}
		cwd = wd
	}
	// Refuse before the backup, so a refusal leaves nothing that blocks the
	// next start. A daemon started from / (launchd without a WorkingDirectory)
	// would pin every such team there.
	if filepath.Clean(cwd) == string(filepath.Separator) {
		n, err := teamsWithoutAWorkDir(db)
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("migrate v1 store: the daemon's directory is /, which would place %d team(s) there. Restart the daemon from the seat directory (where the seats run today) and start again; nothing was changed", n)
		}
	}
	if err := writeV1Backup(db, bak); err != nil {
		return fmt.Errorf("back up the v1 store before migrating: %w", err)
	}

	if err := db.Update(func(tx *bolt.Tx) error {
		for _, name := range allBuckets {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return fmt.Errorf("create bucket %s: %w", string(name), err)
			}
		}
		teams := tx.Bucket(bucketTeams)
		type pending struct {
			key []byte
			val []byte
		}
		var writes []pending
		if err := teams.ForEach(func(k, v []byte) error {
			var t Team
			if err := json.Unmarshal(v, &t); err != nil {
				return fmt.Errorf("unmarshal team %s: %w", string(k), err)
			}
			if t.WorkDir != "" {
				return nil
			}
			t.WorkDir = cwd
			t.WorkDirSource = WorkDirSourceLegacy
			b, err := json.Marshal(t)
			if err != nil {
				return fmt.Errorf("marshal team %s: %w", string(k), err)
			}
			writes = append(writes, pending{key: append([]byte(nil), k...), val: b})
			return nil
		}); err != nil {
			return err
		}
		for _, w := range writes {
			if err := teams.Put(w.key, w.val); err != nil {
				return fmt.Errorf("stamp team %s: %w", string(w.key), err)
			}
		}
		if err := migrationFault("stamp"); err != nil {
			return err
		}
		return tx.Bucket(bucketMeta).Put(metaKeySchemaVersion, encodeUint64(2))
	}); err != nil {
		return fmt.Errorf("migrate v1 store (backup kept at %s): %w", bak, err)
	}
	return nil
}

// teamsWithoutAWorkDir counts the teams the migration would stamp.
func teamsWithoutAWorkDir(db *bolt.DB) (int, error) {
	n := 0
	err := db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTeams)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var t Team
			if err := json.Unmarshal(v, &t); err != nil {
				return fmt.Errorf("unmarshal team %s: %w", string(k), err)
			}
			if t.WorkDir == "" {
				n++
			}
			return nil
		})
	})
	return n, err
}

// WorkDirSourceLegacy marks a Team.WorkDir stamped by the v1 to v2 migration.
const WorkDirSourceLegacy = "legacy"

// writeV1Backup writes a consistent copy of the store to bak with mode 0600
// and fsyncs it. It goes through a temporary name and a rename, so a crash or
// a failed write never leaves a partial file under the name the next start
// would refuse on.
func writeV1Backup(db *bolt.DB, bak string) (err error) {
	if err := migrationFault("backup"); err != nil {
		return err
	}
	tmp := bak + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err = db.View(func(tx *bolt.Tx) error {
		_, werr := tx.WriteTo(f)
		return werr
	}); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, bak); err != nil {
		return err
	}
	// Make the rename itself durable, so a crash right after cannot lose the
	// backup the migration is about to rely on.
	if dir, derr := os.Open(filepath.Dir(bak)); derr == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// keepLegacyStamp reports whether a team's legacy stamp survives a re-apply
// whose manifest declares the given workspace root and team workdir.
func keepLegacyStamp(live *Team, root, teamDir string) bool {
	return live.WorkDirSource == WorkDirSourceLegacy && root == "" && teamDir == ""
}

// LegacyPlacementNotes returns one note per team of this manifest that holds a
// legacy stamp and still names no root, for the apply output.
func (m *Manifest) LegacyPlacementNotes(store *Store) []string {
	var notes []string
	for _, mt := range m.Teams {
		live, err := store.GetTeam(m.Workspace.Name + "/" + mt.Name)
		if err != nil || !keepLegacyStamp(&live, m.Workspace.Root, mt.WorkDir) {
			continue
		}
		notes = append(notes, fmt.Sprintf("team %s: placement: legacy daemon cwd %s; declare a root", mt.Name, live.WorkDir))
	}
	return notes
}
