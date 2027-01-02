package api

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arcavenae/marvel/internal/timing"
	bolt "go.etcd.io/bbolt"
)

// ErrNotFound is returned when a resource is not found in the store.
var ErrNotFound = fmt.Errorf("resource not found")

// ErrUnchanged is what an update callback returns to say it changed nothing.
// The update returns nil and neither encodes the record nor queues it for a
// write, so a tick that visits many records and changes few pays for the few.
// It is opt-in: a callback that returns nil is still compared with the file,
// because memory-only changes (UpdateSessionContext and the like) are carried
// to the file by the next update that does not say it changed nothing.
var ErrUnchanged = errors.New("record unchanged")

// ErrAlreadyExists is returned when a resource already exists in the store.
var ErrAlreadyExists = fmt.Errorf("resource already exists")

// Store holds all marvel resources in memory. The store is the
// synchronization boundary: all reads return value snapshots (decoupled
// from internal state), and all mutations go through Update* methods that
// take the write lock. Pointers to internal objects never escape the
// store. See orc finding-032.
type Store struct {
	mu         sync.RWMutex
	workspaces map[string]*Workspace
	sessions   map[string]*Session
	teams      map[string]*Team
	endpoints  map[string]*Endpoint
	policies   map[string]*Policy
	accounts   map[string]*Account
	failovers  map[string]*Failover
	// failoverOverrides and failoverHolds are the account override records and
	// the holds a person set (I-1104 FO5), kept across apply and restart.
	failoverOverrides map[string]*FailoverOverride
	failoverHolds     map[string]*FailoverHold
	failoverMoves     map[string]*FailoverMove
	codexHomes        map[string]*CodexHome
	libraryHolds      map[string]LibraryHold
	// LibraryHoldDeleteFault, set by a test, fails DeleteLibraryHold.
	LibraryHoldDeleteFault func() error
	// SessionUpdateFault, set by a test, fails UpdateSession.
	SessionUpdateFault func() error
	// SessionPersistFault, set by a test, fails UpdateSession's write after the
	// row in memory has changed, as a full disk does.
	SessionPersistFault func() error
	// SessionWritten, set by a test, is given the row as UpdateSession writes
	// it, under the store's lock.
	SessionWritten func(Session)
	// afterFailoverCheck is a test seam: called between the source check and the
	// policy writes of an apply, so a test can show what stands between them.
	afterFailoverCheck func()
	// tasks indexes Session.Task by session key for TaskOf, which reads it
	// without mu. Written under mu by CreateSession, rehydrate and DeleteSession.
	tasks sync.Map
	// rehydrateSkipped lists the stored rows daemon start left out for a name
	// outside the name class (bolt_rehydrate_names.go).
	rehydrateSkipped []string
	// credentials are transient (Credential.Persist is always false): they
	// live only in this map, are never written to bolt, and are dropped on a
	// daemon restart. See the credential CRUD below and brief 9 S1.
	credentials map[string]*Credential
	// scheduleStatus is each scheduled role's run history and freshness
	// state, keyed workspace/team/role. Status beside the role's spec, like
	// a team's ShiftState, so it has its own bucket rather than riding the
	// team record that apply replaces. See schedule_status.go.
	scheduleStatus map[string]*ScheduleStatus
	// cadenceStatus is each declared cadence's slot clock and slot records,
	// keyed workspace/team/role/name (cadence_slot.go).
	cadenceStatus map[string]*CadenceStatus
	// duties are the seat readiness records, keyed seat|cell name, and
	// dutySeq is the highest Seq the daemon has assigned. See readiness.go.
	duties      map[string]*DutyRecord
	dutySeq     uint64
	dutyOrphans []string // rows found at load with no session; see purgeOrphanDuties
	// exposures are the slot exposure records and exposureSeq the highest Seq
	// assigned. Nothing deletes from them. See exposure.go (marvel#945).
	exposures   map[string]*ExposureRecord
	exposureSeq uint64
	exposureRaw map[string][]byte // the stored bytes of each record, which the seal digests
	// exposureLost is set at load when the bucket is empty beside the in-use
	// marker: reads then fail instead of reporting nothing exposed.
	exposureLost bool

	// sessionRemoved is told each session DeleteSession removes (blocked.go).
	sessionRemoved func(Session)

	// bolt is the optional L2 persistence backend. Nil means in-memory
	// only (default for tests + the legacy daemon path). Populated by
	// OpenBolt; cleared by CloseBolt. See bolt.go for the WAL discipline.
	bolt     *bolt.DB
	boltPath string
	// spend tracks when each session's stream spend was last written, so a write
	// happens at most every SpendPersistInterval (spend_persist.go, marvel#777).
	spend spendPersist
	// resumeHook is called after each resume journal entry is written
	// (resume_journal.go). Set by the daemon; nil in tests that do not mirror.
	resumeHook func()
	// boltUpdates counts the runtime bolt.Update transactions this Store has
	// started (see boltUpdate). It exists so a test or a scratch daemon can
	// measure the write rate without root; nothing in the daemon reads it.
	boltUpdates atomic.Int64
	// failWrite, set only by tests, fails a write before it starts.
	failWrite func() error
	// timing records each bolt.Update transaction's duration (SetTiming).
	timing atomic.Pointer[timing.Registry]
	// persisted holds the bytes last written to bolt for each record, by
	// bucket/key, so an update that changes nothing the file lacks can skip its
	// transaction (persistPutIfChanged). Guarded by mu.
	persisted map[string][]byte
	// encodes counts the record encodes the skip-if-unchanged compare has done,
	// so a test can assert that an unchanged record is encoded once. Guarded by mu.
	encodes uint64

	// contextResolver walks the context-window ladder for the heartbeat
	// path. Nil means no resolution: a heartbeat carrying a window is
	// recorded as a percentage-only reading, exactly as before this field
	// existed. It is injected rather than owned because the ladder lives in
	// internal/usage, which imports this package; the daemon shares its one
	// resolver with the accountant so a window learned on either path is
	// visible to the other. See SetContextLimitResolver and aae-orc-38yr.
	contextResolver ContextLimitResolveFunc
}

// ContextLimitResolveFunc resolves a context-window denominator from a
// feed-declared window and the session's manifest override, returning the
// window and the ladder rung that produced it (a usage.LimitSource,
// stringified). A zero window means unresolved; the caller records absence
// rather than a guess.
//
// The signature is deliberately usage-free — workspace, harness, model, args, two ints,
// and the session's backend verdict (an api type, not a usage one) — so
// internal/api need not import internal/usage (which imports internal/api).
// The verdict lets the heartbeat path refuse a redirected or unobserved table
// window exactly as the accountant path does (finding-031 / aae-orc-bv7m).
// The daemon adapts its usage.Resolver to this shape in
// SetContextLimitResolver's call site.
type ContextLimitResolveFunc func(workspace, harness, model string, args []string, manifestLimit, feedLimit int, redirection BackendRedirection) (limit int, source string)

// SetContextLimitResolver injects the ladder the heartbeat path consults.
// Called once at daemon construction with a closure over the same
// usage.Resolver the accountant holds. A store with none (every store
// outside the daemon) resolves no windows and keeps the pre-aae-orc-38yr
// percentage-only behavior.
//
// The func is invoked by UpdateSessionHeartbeat while the store's write
// lock is held, so it MUST NOT call back into the store (GetSession,
// any Update*): the store mutex is not reentrant and would self-deadlock.
// The daemon's closure only calls usage.Resolver, which takes its own
// lock and never reaches back here.
func (s *Store) SetContextLimitResolver(fn ContextLimitResolveFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.contextResolver = fn
}

// NewStore creates an empty in-memory store.
func NewStore() *Store {
	return &Store{
		workspaces: make(map[string]*Workspace),
		sessions:   make(map[string]*Session),
		teams:      make(map[string]*Team),
		endpoints:  make(map[string]*Endpoint),
		policies:   make(map[string]*Policy),
		accounts:   make(map[string]*Account),
		failovers:  make(map[string]*Failover),

		failoverOverrides: make(map[string]*FailoverOverride),
		failoverMoves:     make(map[string]*FailoverMove),
		failoverHolds:     make(map[string]*FailoverHold),
		codexHomes:        make(map[string]*CodexHome),
		libraryHolds:      make(map[string]LibraryHold),
		credentials:       make(map[string]*Credential),

		scheduleStatus: make(map[string]*ScheduleStatus),
		cadenceStatus:  make(map[string]*CadenceStatus),
		duties:         make(map[string]*DutyRecord),
		exposures:      make(map[string]*ExposureRecord),
		exposureRaw:    make(map[string][]byte),
	}
}

// --- clone helpers ---

// Session/Workspace/Endpoint are either flat or contain a Runtime whose
// only aliasable field is Args. Team contains Roles (each with a
// HealthCheck pointer) and a Shift (with a Roles []string). Clone deeply
// enough that a snapshot is safe to mutate or marshal while the store
// continues to update the live objects.

func cloneRuntime(r Runtime) Runtime {
	out := r
	if len(r.Args) > 0 {
		out.Args = slices.Clone(r.Args)
	}
	out.Goose = r.Goose.clone()
	out.Freehand = r.Freehand.clone()
	return out
}

func cloneSession(s *Session) Session {
	out := *s
	out.Runtime = cloneRuntime(s.Runtime)
	if s.Limit != nil {
		l := *s.Limit
		out.Limit = &l
	}
	if s.Library != nil {
		lib := *s.Library
		out.Library = &lib
	}
	out.SpendOut = copyInt(s.SpendOut)
	if s.SpendTail != nil {
		t := *s.SpendTail
		out.SpendTail = &t
	}
	out.SpendPromptTokens = copyInt(s.SpendPromptTokens)
	out.SpendFresh = copyInt(s.SpendFresh)
	out.SpendCacheRead = copyInt(s.SpendCacheRead)
	out.SpendCacheWrite = copyInt(s.SpendCacheWrite)
	out.CostSamples = slices.Clone(s.CostSamples)
	out.APISamples = slices.Clone(s.APISamples)
	out.HeartbeatRevoked = slices.Clone(s.HeartbeatRevoked)
	if s.RingClaim != nil {
		rc := *s.RingClaim
		out.RingClaim = &rc
	}
	if s.HarnessState != nil {
		hs := *s.HarnessState
		hs.Evidence = append([]string(nil), s.HarnessState.Evidence...)
		hs.Covered = append([]string(nil), s.HarnessState.Covered...)
		out.HarnessState = &hs
	}
	out.Blocked = cloneBlocked(s.Blocked)
	if s.Bootstrap != nil {
		b := *s.Bootstrap
		b.Steps = slices.Clone(s.Bootstrap.Steps)
		b.Lost = slices.Clone(s.Bootstrap.Lost)
		out.Bootstrap = &b
	}
	return out
}

func cloneRole(r Role) Role {
	out := r
	out.Runtime = cloneRuntime(r.Runtime)
	if r.HealthCheck != nil {
		hc := *r.HealthCheck
		out.HealthCheck = &hc
	}
	if r.Shift != nil {
		sp := *r.Shift
		sp.Any = slices.Clone(r.Shift.Any)
		out.Shift = &sp
	}
	out.Params = maps.Clone(r.Params)
	out.Views = slices.Clone(r.Views)
	out.Cadence = slices.Clone(r.Cadence)
	if r.Schedule != nil {
		sc := *r.Schedule
		if r.Schedule.History != nil {
			h := *r.Schedule.History
			sc.History = &h
		}
		out.Schedule = &sc
	}
	return out
}

func cloneTeam(t *Team) Team {
	out := *t
	if len(t.Roles) > 0 {
		out.Roles = make([]Role, len(t.Roles))
		for i, r := range t.Roles {
			out.Roles[i] = cloneRole(r)
		}
	}
	out.BootWithheld = slices.Clone(t.BootWithheld)
	if len(t.Shift.Roles) > 0 {
		out.Shift.Roles = slices.Clone(t.Shift.Roles)
	}
	if len(t.Shift.Drained) > 0 {
		out.Shift.Drained = maps.Clone(t.Shift.Drained)
	}
	if len(t.Shift.HandoffRequests) > 0 {
		out.Shift.HandoffRequests = maps.Clone(t.Shift.HandoffRequests)
	}
	if len(t.ShiftRequests) > 0 {
		out.ShiftRequests = maps.Clone(t.ShiftRequests)
	}
	if len(t.Replacements) > 0 {
		out.Replacements = maps.Clone(t.Replacements)
	}
	if len(t.BusRefusals) > 0 {
		out.BusRefusals = maps.Clone(t.BusRefusals)
	}
	if len(t.ViewNotices) > 0 {
		out.ViewNotices = maps.Clone(t.ViewNotices)
		for k, n := range out.ViewNotices {
			n.Superseded, n.Sealed = slices.Clone(n.Superseded), slices.Clone(n.Sealed)
			out.ViewNotices[k] = n
		}
	}
	if t.Claims != nil {
		c := *t.Claims
		c.Sources = maps.Clone(t.Claims.Sources)
		out.Claims = &c
	}
	if t.Pruning != nil {
		pr := *t.Pruning
		out.Pruning = &pr
	}
	if len(t.Retiring) > 0 {
		out.Retiring = maps.Clone(t.Retiring)
	}
	out.Hibernate = t.Hibernate.Clone()
	if len(t.HibernateRequests) > 0 {
		out.HibernateRequests = maps.Clone(t.HibernateRequests)
	}
	return out
}

func clonePolicy(p *Policy) Policy {
	out := *p
	out.Settings = cloneSettings(p.Settings)
	return out
}

// cloneCredential copies a credential, deep-copying the Value bytes so a
// snapshot never aliases the store's live secret.
func cloneCredential(c *Credential) Credential {
	out := *c
	if c.Value != nil {
		out.Value = slices.Clone(c.Value)
	}
	return out
}

// cloneCredentialMeta copies a credential without its Value. It is the
// snapshot the read surface returns, so a credential value never leaves the
// store through get, describe, or list; reveal is a separate local-socket-only
// path (brief 9 S3).
func cloneCredentialMeta(c *Credential) Credential {
	out := *c
	// Named by the kind that is shown, so a new kind shows no count until
	// someone decides it may.
	if c.Kind == CredentialNATSNKeySeed {
		out.Bytes = len(c.Value)
	}
	out.Value = nil
	return out
}

// cloneSettings deep-copies a JSON-shaped settings tree so a snapshot is
// safe to mutate or marshal while the store keeps updating the live one.
// Settings only ever holds JSON-decoded values (map[string]any, []any,
// and scalars), so a structural walk is enough; scalars copy by value.
func cloneSettings(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneSettingsValue(v)
	}
	return out
}

func cloneSettingsValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return cloneSettings(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = cloneSettingsValue(e)
		}
		return out
	default:
		return t
	}
}

// Workspace operations

// CreateWorkspace clones the input into the store. The caller's pointer
// is not aliased with store state. When bolt is open, persistence is
// written before the in-memory map is updated — if the disk write fails,
// in-memory state is unchanged.
func (s *Store) CreateWorkspace(w *Workspace) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[w.Key()]; ok {
		return fmt.Errorf("workspace %s: %w", w.Key(), ErrAlreadyExists)
	}
	c := *w
	if err := s.persistPut(bucketWorkspaces, c.Key(), c); err != nil {
		return err
	}
	s.workspaces[w.Key()] = &c
	return nil
}

// UpdateWorkspace applies fn to the named workspace under the store lock and
// persists the result. A re-applied manifest moves the workspace root this way.
func (s *Store) UpdateWorkspace(name string, fn func(*Workspace) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[name]
	if !ok {
		return fmt.Errorf("workspace %s: %w", name, ErrNotFound)
	}
	if err := fn(w); err != nil {
		return err
	}
	return s.persistPut(bucketWorkspaces, w.Key(), *w)
}

// GetWorkspace returns a snapshot of the named workspace.
func (s *Store) GetWorkspace(name string) (Workspace, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	w, ok := s.workspaces[name]
	if !ok {
		return Workspace{}, fmt.Errorf("workspace %s: %w", name, ErrNotFound)
	}
	return *w, nil
}

// ListWorkspaces returns snapshots of all workspaces.
func (s *Store) ListWorkspaces() []Workspace {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Workspace, 0, len(s.workspaces))
	for _, w := range s.workspaces {
		result = append(result, *w)
	}
	return result
}

func (s *Store) DeleteWorkspace(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[name]; !ok {
		return fmt.Errorf("workspace %s: %w", name, ErrNotFound)
	}
	if err := s.persistDelete(bucketWorkspaces, name); err != nil {
		return err
	}
	delete(s.workspaces, name)
	return nil
}

// Session operations

// CreateSession clones the input into the store. The caller's pointer
// is not aliased with store state; further mutation of sess does not
// affect the store. Use UpdateSession to commit subsequent changes.
func (s *Store) CreateSession(sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sess.Key()]; ok {
		return fmt.Errorf("session %s: %w", sess.Key(), ErrAlreadyExists)
	}
	// Every start creates a row, so this is the one gate no start path skips.
	if t, ok := s.teams[sess.Workspace+"/"+sess.Team]; ok {
		for _, r := range t.Roles {
			if r.Name == sess.Role && len(r.UnknownKeys) > 0 {
				return fmt.Errorf("session %s: role %s of %s is held: %s", sess.Key(), r.Name, t.Key(), r.Held)
			}
		}
	}
	c := cloneSession(sess)
	if err := s.persistPut(bucketSessions, c.Key(), c); err != nil {
		return err
	}
	s.sessions[sess.Key()] = &c
	s.noteTask(c.Key(), c.Task)
	return nil
}

// GetSession returns a snapshot of the named session.
func (s *Store) GetSession(key string) (Session, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[key]
	if !ok {
		return Session{}, fmt.Errorf("session %s: %w", key, ErrNotFound)
	}
	return cloneSession(sess), nil
}

// SessionByHeartbeatToken returns the session a bound heartbeat token was
// minted for. It is the authority for a call that names no session of its own
// (handoff.put): the token is the identity, so a caller cannot write for
// another seat. Only a record with a token hash can be found, and the empty
// token matches nothing, so the heartbeat path's admission of unbound records
// does not carry over to a write. Every bound record is compared, with no
// early exit.
func (s *Store) SessionByHeartbeatToken(token string) (Session, error) {
	presented := HashHeartbeatToken(token)
	if presented == "" {
		return Session{}, ErrHeartbeatUnauthorized
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var found *Session
	for _, sess := range s.sessions {
		if sess.HeartbeatTokenHash == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(presented), []byte(sess.HeartbeatTokenHash)) == 1 {
			found = sess
		}
	}
	if found == nil {
		return Session{}, ErrHeartbeatUnauthorized
	}
	return cloneSession(found), nil
}

// ListSessions returns snapshots of all sessions.
func (s *Store) ListSessions() []Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		result = append(result, cloneSession(sess))
	}
	return result
}

// ListSessionsByTeam returns snapshots of sessions in the given team.
func (s *Store) ListSessionsByTeam(workspace, team string) []Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var result []Session
	for _, sess := range s.sessions {
		if sess.Workspace == workspace && sess.Team == team {
			result = append(result, cloneSession(sess))
		}
	}
	return result
}

// ListSessionsByTeamRole returns snapshots of sessions in the given team and role.
func (s *Store) ListSessionsByTeamRole(workspace, team, role string) []Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var result []Session
	for _, sess := range s.sessions {
		if sess.Workspace == workspace && sess.Team == team && sess.Role == role {
			result = append(result, cloneSession(sess))
		}
	}
	return result
}

// ListSessionsByTeamRoleGeneration returns snapshots of sessions in the
// given team, role, and generation.
func (s *Store) ListSessionsByTeamRoleGeneration(workspace, team, role string, generation int64) []Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var result []Session
	for _, sess := range s.sessions {
		if sess.Workspace == workspace && sess.Team == team && sess.Role == role && sess.Generation == generation {
			result = append(result, cloneSession(sess))
		}
	}
	return result
}

func (s *Store) DeleteSession(key string) error {
	gone, told, err := s.deleteSession(key)
	if gone != nil && told != nil {
		told(*gone)
	}
	return err
}

// deleteSession removes the session and returns it, with the hook to tell.
func (s *Store) deleteSession(key string) (*Session, func(Session), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return nil, nil, fmt.Errorf("session %s: %w", key, ErrNotFound)
	}
	if err := s.persistDelete(bucketSessions, key); err != nil {
		return nil, nil, err
	}
	gone := cloneSession(sess)
	delete(s.sessions, key)
	s.tasks.Delete(key)
	s.forgetSpendLocked(key)
	// A deleted seat's readiness goes with it: nothing is left to route to.
	return &gone, s.sessionRemoved, s.deleteSeatDutiesLocked(key)
}

// UpdateSession applies fn to the live session under the write lock.
// The pointer passed to fn is valid only for fn's execution — do not
// stash it. Returning an error from fn aborts the update (no state is
// rolled back; the caller is responsible for not making partial writes
// that don't make sense together).
//
// When bolt is open, persistence happens after fn returns successfully, and
// only if the record's stored form differs from the bytes last written for it:
// an update that leaves the file's copy as it is starts no transaction and does
// not advance the resource version (marvel#1214). If persist fails the
// in-memory state is already updated; the post-fn pre-persist window is a known
// spike limitation (see orc question-marvel-transaction-log). The reconciler's
// next successful update will re-converge state.
func (s *Store) UpdateSession(key string, fn func(*Session) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return fmt.Errorf("session %s: %w", key, ErrNotFound)
	}
	if s.SessionUpdateFault != nil {
		if err := s.SessionUpdateFault(); err != nil {
			return fmt.Errorf("session %s: %w", key, err)
		}
	}
	if err := fn(sess); err != nil {
		if errors.Is(err, ErrUnchanged) {
			return nil
		}
		return err
	}
	if s.SessionWritten != nil {
		s.SessionWritten(cloneSession(sess))
	}
	if s.SessionPersistFault != nil {
		if err := s.SessionPersistFault(); err != nil {
			return fmt.Errorf("session %s: %w", key, err)
		}
	}
	return s.persistPutIfChanged(bucketSessions, sess.Key(), sess)
}

// Team operations

// CreateTeam clones the input into the store. The caller's pointer is
// not aliased with store state.
func (s *Store) CreateTeam(t *Team) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.teams[t.Key()]; ok {
		return fmt.Errorf("team %s: %w", t.Key(), ErrAlreadyExists)
	}
	c := cloneTeam(t)
	if err := s.persistPut(bucketTeams, c.Key(), c); err != nil {
		return err
	}
	s.teams[t.Key()] = &c
	return nil
}

// GetTeam returns a snapshot of the named team.
func (s *Store) GetTeam(key string) (Team, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.teams[key]
	if !ok {
		return Team{}, fmt.Errorf("team %s: %w", key, ErrNotFound)
	}
	return cloneTeam(t), nil
}

// ListTeams returns snapshots of all teams.
func (s *Store) ListTeams() []Team {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Team, 0, len(s.teams))
	for _, t := range s.teams {
		result = append(result, cloneTeam(t))
	}
	return result
}

func (s *Store) DeleteTeam(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.teams[key]; !ok {
		return fmt.Errorf("team %s: %w", key, ErrNotFound)
	}
	if err := s.persistDelete(bucketTeams, key); err != nil {
		return err
	}
	delete(s.teams, key)
	return nil
}

// UpdateTeam applies fn to the live team under the write lock. Same
// pointer-lifetime rules as UpdateSession. Persist semantics match
// UpdateSession — see that comment for the post-fn pre-persist window.
func (s *Store) UpdateTeam(key string, fn func(*Team) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.teams[key]
	if !ok {
		return fmt.Errorf("team %s: %w", key, ErrNotFound)
	}
	if err := fn(t); err != nil {
		if errors.Is(err, ErrUnchanged) {
			return nil
		}
		return err
	}
	return s.persistPutIfChanged(bucketTeams, t.Key(), t)
}

// ReleaseClaims removes source's claim from every team, in any workspace, whose
// key is not in named, under one hold of the store's lock (rule 2 of
// docs/design/work-prune.md section 3.2). A team whose Sources empties this way
// records source as ReleasedBy and at as ReleasedAt. A team with nil claims, or
// one source does not claim, is left alone. Nothing is deleted.
func (s *Store) ReleaseClaims(source string, named map[string]bool, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, t := range s.teams {
		if named[key] || t.Claims == nil {
			continue
		}
		if _, ok := t.Claims.Sources[source]; !ok {
			continue
		}
		delete(t.Claims.Sources, source)
		if len(t.Claims.Sources) == 0 {
			t.Claims.ReleasedBy, t.Claims.ReleasedAt = source, at
		}
		if err := s.persistPut(bucketTeams, key, t); err != nil {
			return fmt.Errorf("release claim of %s on %s: %w", source, key, err)
		}
	}
	return nil
}

// MarkPruning sets p as the Pruning of the team at key when check, run on the
// team and its sessions in the same hold of the store's lock, returns "". When
// check returns a reason the team is left as it is and the reason is returned,
// so a team whose claims or seats changed since the plan is never marked
// (docs/design/work-prune.md section 5).
func (s *Store) MarkPruning(key string, p TeamPruning, check func(*Team, []Session) string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.teams[key]
	if !ok {
		return "", fmt.Errorf("team %s: %w", key, ErrNotFound)
	}
	var sessions []Session
	for _, sess := range s.sessions {
		if sess.Workspace == t.Workspace && sess.Team == t.Name {
			sessions = append(sessions, cloneSession(sess))
		}
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Key() < sessions[j].Key() })
	view := cloneTeam(t)
	if reason := check(&view, sessions); reason != "" {
		return reason, nil
	}
	prev := t.Pruning
	t.Pruning = &p
	if err := s.persistPut(bucketTeams, key, t); err != nil {
		t.Pruning = prev
		return "", fmt.Errorf("mark %s pruning: %w", key, err)
	}
	return "", nil
}

// DeleteTeamIf deletes the record of the team at key when it is still marked
// Pruning and check, run on the team and its sessions in the same hold of the
// store's lock, returns "". It returns the keys of the sessions check saw, so
// the caller deletes exactly those and never a session that lands after the
// record is gone. When the team is no longer marked, or check returns a
// reason, nothing is deleted and the reason is returned: an apply that claims
// the team before this hold keeps it (docs/design/work-prune.md section 5).
func (s *Store) DeleteTeamIf(key string, check func(*Team, []Session) string) (reason string, sessions []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.teams[key]
	if !ok {
		return "", nil, fmt.Errorf("team %s: %w", key, ErrNotFound)
	}
	if t.Pruning == nil {
		return "kept: named again by an apply", nil, nil
	}
	var seen []Session
	for _, sess := range s.sessions {
		if sess.Workspace == t.Workspace && sess.Team == t.Name {
			seen = append(seen, cloneSession(sess))
		}
	}
	sort.Slice(seen, func(i, j int) bool { return seen[i].Key() < seen[j].Key() })
	view := cloneTeam(t)
	if reason := check(&view, seen); reason != "" {
		return reason, nil, nil
	}
	if err := s.persistDelete(bucketTeams, key); err != nil {
		return "", nil, err
	}
	delete(s.teams, key)
	for i := range seen {
		sessions = append(sessions, seen[i].Key())
	}
	return "", sessions, nil
}

// Endpoint operations

// CreateEndpoint clones the input into the store.
func (s *Store) CreateEndpoint(e *Endpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.endpoints[e.Key()]; ok {
		return fmt.Errorf("endpoint %s: %w", e.Key(), ErrAlreadyExists)
	}
	c := *e
	if err := s.persistPut(bucketEndpoints, c.Key(), c); err != nil {
		return err
	}
	s.endpoints[e.Key()] = &c
	return nil
}

// GetEndpoint returns a snapshot of the named endpoint.
func (s *Store) GetEndpoint(key string) (Endpoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.endpoints[key]
	if !ok {
		return Endpoint{}, fmt.Errorf("endpoint %s: %w", key, ErrNotFound)
	}
	return *e, nil
}

// ListEndpoints returns snapshots of all endpoints.
func (s *Store) ListEndpoints() []Endpoint {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Endpoint, 0, len(s.endpoints))
	for _, e := range s.endpoints {
		result = append(result, *e)
	}
	return result
}

func (s *Store) DeleteEndpoint(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.endpoints[key]; !ok {
		return fmt.Errorf("endpoint %s: %w", key, ErrNotFound)
	}
	if err := s.persistDelete(bucketEndpoints, key); err != nil {
		return err
	}
	delete(s.endpoints, key)
	return nil
}

// Policy operations

// CreatePolicy clones the input into the store. The caller's pointer is
// not aliased with store state; Settings is deep-copied.
func (s *Store) CreatePolicy(p *Policy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.policies[p.Key()]; ok {
		return fmt.Errorf("policy %s: %w", p.Key(), ErrAlreadyExists)
	}
	c := clonePolicy(p)
	if err := s.persistPut(bucketPolicies, c.Key(), c); err != nil {
		return err
	}
	s.policies[p.Key()] = &c
	return nil
}

// GetPolicy returns a snapshot of the named policy.
func (s *Store) GetPolicy(key string) (Policy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.policies[key]
	if !ok {
		return Policy{}, fmt.Errorf("policy %s: %w", key, ErrNotFound)
	}
	return clonePolicy(p), nil
}

// ListPolicies returns snapshots of all policies.
func (s *Store) ListPolicies() []Policy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Policy, 0, len(s.policies))
	for _, p := range s.policies {
		result = append(result, clonePolicy(p))
	}
	return result
}

// HasFileBackedPolicy reports whether any policy reads its settings from a
// file, without copying a policy. The reconcile pass asks it every tick to know
// whether there is anything to re-project.
func (s *Store) HasFileBackedPolicy() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.policies {
		if p.SettingsFile != "" {
			return true
		}
	}
	return false
}

func (s *Store) DeletePolicy(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.policies[key]; !ok {
		return fmt.Errorf("policy %s: %w", key, ErrNotFound)
	}
	if err := s.persistDelete(bucketPolicies, key); err != nil {
		return err
	}
	delete(s.policies, key)
	return nil
}

// UpdatePolicy applies fn to the live policy under the write lock. Same
// pointer-lifetime and persist semantics as UpdateTeam.
func (s *Store) UpdatePolicy(key string, fn func(*Policy) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.policies[key]
	if !ok {
		return fmt.Errorf("policy %s: %w", key, ErrNotFound)
	}
	if err := fn(p); err != nil {
		return err
	}
	return s.persistPut(bucketPolicies, p.Key(), p)
}

// Credential operations
//
// Credentials are transient: these methods never call persistPut or
// persistDelete, and bolt has no credential bucket, so Credential.Persist stays
// false. The read surface (Get, List) strips the Value, so a value never leaves
// the store through get, describe, or list; the store holds it only until a
// delete or a daemon restart.

// CreateCredential clones the input into the store, Value included. It fails if
// a credential with the same name already exists or the kind is unknown.
func (s *Store) CreateCredential(c *Credential) error {
	if !ValidCredentialKind(c.Kind) {
		return fmt.Errorf("credential %s: unknown kind %q", c.Name, c.Kind)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.credentials[c.Key()]; ok {
		return fmt.Errorf("credential %s: %w", c.Key(), ErrAlreadyExists)
	}
	stored := cloneCredential(c)
	stored.Persist = false // invariant: credentials are never persisted
	s.credentials[c.Key()] = &stored
	return nil
}

// GetCredential returns a metadata snapshot of the named credential, without
// its Value. The value is never returned through this path (brief 9 S3).
func (s *Store) GetCredential(key string) (Credential, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.credentials[key]
	if !ok {
		return Credential{}, fmt.Errorf("credential %s: %w", key, ErrNotFound)
	}
	return cloneCredentialMeta(c), nil
}

// RevealCredentialValue returns a clone of the named credential's secret Value.
// It is the one read path that returns the value, and it exists only for the
// local-socket reveal seam (brief 9 S3); the daemon gates it to the local unix
// socket. The returned bytes are a copy, so the caller never holds a pointer
// into the store's live secret.
func (s *Store) RevealCredentialValue(key string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.credentials[key]
	if !ok {
		return nil, fmt.Errorf("credential %s: %w", key, ErrNotFound)
	}
	return slices.Clone(c.Value), nil
}

// ListCredentials returns metadata snapshots of all credentials, without their
// values.
func (s *Store) ListCredentials() []Credential {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Credential, 0, len(s.credentials))
	for _, c := range s.credentials {
		result = append(result, cloneCredentialMeta(c))
	}
	return result
}

// DeleteCredential zeroes the stored Value before removing the credential, so
// the secret does not linger in freed memory.
func (s *Store) DeleteCredential(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.credentials[key]
	if !ok {
		return fmt.Errorf("credential %s: %w", key, ErrNotFound)
	}
	for i := range c.Value {
		c.Value[i] = 0
	}
	delete(s.credentials, key)
	return nil
}

// UpdateSessionHeartbeat authenticates a heartbeat and, if it holds,
// updates the session's context pressure and heartbeat timestamp. It
// returns how the heartbeat was admitted, or ErrHeartbeatUnauthorized
// when the presented token does not match the session it claims.
//
// The token is a parameter of the write rather than a separate check the
// caller may forget, and the check happens under the same lock as the
// write. Any future caller of this method has to hold a token to reach
// the assignment below, which is the point: LastHeartbeat feeds the
// heartbeat healthcheck, the restart policy, and shift readiness, and
// ContextPercent is one of the CTX% column's two producers.
//
// Note: heartbeat fields are classified ephemeral in finding-050's
// data-model walk — they're persisted alongside the rest of the
// session record on each heartbeat, but treated as may-be-stale on
// rehydrate. The next heartbeat after restart refreshes them. The
// frequency of heartbeat writes (one per heartbeat per session) is the
// dominant write rate for marvel's bbolt usage; if it surfaces as a
// performance issue, batch by waiting N heartbeats before persisting
// (or move heartbeat state into a separate in-memory-only path).
func (s *Store) UpdateSessionHeartbeat(r HeartbeatRequest) (HeartbeatAuth, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[r.SessionKey]
	if !ok {
		return "", fmt.Errorf("session %s: %w", r.SessionKey, ErrNotFound)
	}
	auth, err := authenticateHeartbeat(sess, r.SessionToken)
	if err != nil {
		return "", fmt.Errorf("session %s: %w", r.SessionKey, err)
	}
	// A beat with no tokens and 0 percent is no reading when the context is in
	// doubt, on this beat or the last: it must not be stored as an empty
	// context. Everything else the beat carries stands.
	if r.ContextTokens == 0 && r.ContextPercent == 0 && (r.ContextRefused || sess.ContextInDoubt) {
		// The mark goes on this feed's reading, or on none. One the usage
		// accountant wrote is not the figure in doubt.
		if sess.ContextSource != ContextSourceAccountant {
			sess.ContextInDoubt = true
		}
		prevTotals := sess.TotalsChangedAt
		sess.LastHeartbeat = time.Now().UTC()
		sess.HeartbeatArrivedAt = sess.LastHeartbeat
		sess.ArrivalUptime = arrivalNow()
		recordTotals(sess, r, false)
		recordHarnessVersion(sess, r)
		// The totals and version are the seat's and follow the beat. The
		// model belongs to the reading: one already held keeps the model its
		// tokens were measured for.
		if r.Model != "" && sess.ContextAt.IsZero() {
			sess.ContextModel = r.Model
		}
		if sess.ReadingChangedAt.IsZero() || !sess.TotalsChangedAt.Equal(prevTotals) {
			sess.ReadingChangedAt = sess.LastHeartbeat
		}
		if err := s.persistPut(bucketSessions, sess.Key(), sess); err != nil {
			return "", err
		}
		return auth, nil
	}
	// A heartbeat is a COMPLETE reading of its own shape, not a partial
	// update layered over whatever the accountant left behind. Writing
	// only the percentage used to leave the accountant's ContextRequests
	// and ContextLimit standing, and three downstream sites read those
	// leftovers as provenance: a heartbeat landing after an
	// unresolved-window accountant reading was rendered "?" even though a
	// real percentage had arrived. Replace the record, then declare who
	// wrote it. See aae-orc-ibu9.
	// ContextPeak is deliberately NOT carried across: an accountant peak
	// is a high-water mark against a resolved window, and a heartbeat
	// percentage is the agent's own figure against its own denominator.
	// Carrying it would reintroduce the cross-producer mixing this fixes.
	reading := SessionContext{
		ContextSource:  ContextSourceHeartbeat,
		ContextPercent: r.ContextPercent,
		ContextModel:   sess.ContextModel,
		ContextInDoubt: r.ContextRefused,
	}
	// Seat-reported, so only the two known names are kept.
	if m := r.ContextWindowMatched; m == ContextWindowModel || m == ContextWindowAutoCompact {
		reading.ContextWindowMatched = m
	}
	// The heartbeat used to produce a bare percentage and nothing else,
	// and that shape WAS the discriminator telling the two CTX% producers
	// apart. It no longer has to be: marvel#153 made ContextSource a
	// DECLARED field, so bolt rehydrate and the renderer key on the
	// producer, not on which fields happen to be populated (see the
	// comments there). That is what makes it safe for this path to carry a
	// window for the first time (aae-orc-38yr).
	//
	// A cooperative feed that ships the numerator AND a denominator gets a
	// GRADED reading: the window is resolved through the SAME ladder the
	// accountant uses, so an operator's runtime.context_window override
	// outranks the feed's own window (usage.LimitFromManifest above
	// LimitFromFeed). Routing BOTH the feed window and the manifest limit
	// through Resolve is the whole point — stamping "feed" without the
	// manifest in hand would label a rung without climbing the ladder.
	//
	// The percentage is then DERIVED from occupancy over the resolved
	// window, not taken from the wire: a harness percentage is against the
	// harness's own denominator, and once marvel has resolved its own, its
	// own division is the reading it can explain. The wire's percentage
	// stands only as the fallback when there is nothing to derive from (an
	// unresolved window, or a producer that ships no numerator — the
	// simulator, an older harness).
	if r.ContextTokens > 0 {
		reading.ContextTokens = r.ContextTokens
		if s.contextResolver != nil {
			limit, src := s.contextResolver(
				sess.Workspace, sess.Runtime.Name, r.Model, sess.Runtime.Args,
				sess.Runtime.ContextWindow, r.ContextWindow,
				sess.BackendRedirection,
			)
			if limit > 0 {
				reading.ContextLimit = limit
				reading.ContextLimitSource = src
				// Deliberately NOT clamped to 100, to match the accountant's
				// own derive (see accountant.go's reading()). ContextPercent
				// is a >100-capable figure system-wide, and a graded
				// heartbeat that exceeds it is a real signal, not an error:
				// an operator whose runtime.context_window is smaller than
				// the window the harness measured against will see occupancy
				// run past the budget they set, and "40% over" must not
				// render as "at the limit". Capping here would also make the
				// renderer treat a cooperative reading differently from an
				// accountant one, which is the exact symmetry this ticket
				// exists to establish (aae-orc-38yr).
				reading.ContextPercent = 100 * float64(r.ContextTokens) / float64(limit)
			}
		}
	}
	// A heartbeat replaces the reading, so the count of compactions this
	// producer has seen is carried forward by hand, and a drop from the
	// previous heartbeat reading on this record is one more. A reading from
	// another producer is not a prior occupancy to drop from (marvel#630).
	if sess.ContextSource == ContextSourceHeartbeat {
		reading.ContextCompactions = sess.ContextCompactions
		if CompactionDropped(sess.ContextTokens, reading.ContextTokens) {
			reading.ContextCompactions++
		}
	}
	// The totals stamp has its own drop test, which does not depend on who wrote
	// the prior reading: a mixed seat's last writer can be the accountant, and a
	// compaction on the next beat is still an API call and not the seat working.
	// That is a different question from the count above, which stays one
	// producer's own drops (marvel#630). A beat with no numerator cannot show a
	// drop.
	dropped := reading.ContextTokens > 0 && CompactionDropped(sess.ContextTokens, reading.ContextTokens)
	// The spend slice belongs to the usage accountant, and a heartbeat reading
	// carries none of it (a hook's output total is applied below), so the replace
	// must not take it along: a seat with a token stream and a statusline feed
	// would flip between its total and "-" on every beat (marvel#779). A
	// heartbeat-only seat stays nil.
	spendOut, spendPrompt, outRate, spendPartial, spendTail := sess.SpendOut, sess.SpendPromptTokens, sess.OutRate, sess.SpendPartial, sess.SpendTail
	spendFresh, spendRead, spendWrite := sess.SpendFresh, sess.SpendCacheRead, sess.SpendCacheWrite
	// ReadingChangedAt is carried across the replace, and moves only when the
	// beat's reading differs from the one it replaces (marvel#801).
	prevTokens, prevPercent, prevChanged := sess.ContextTokens, sess.ContextPercent, sess.ReadingChangedAt
	prevTotals := sess.TotalsChangedAt
	sess.SessionContext = reading
	sess.ReadingChangedAt = prevChanged
	sess.SpendOut, sess.SpendPromptTokens, sess.OutRate, sess.SpendPartial, sess.SpendTail = spendOut, spendPrompt, outRate, spendPartial, spendTail
	sess.SpendFresh, sess.SpendCacheRead, sess.SpendCacheWrite = spendFresh, spendRead, spendWrite
	// A producer that reads the harness's own output total (the codex hook)
	// supplies it here, and the TOUT cell reads the one field. The accountant
	// owns the slice once it has metered a request: it writes SpendOut and
	// SpendPromptTokens together, and a hook beat writes only SpendOut. So the
	// beat writes it only while SpendPromptTokens is nil, and a metered seat
	// keeps the accountant's total and the rate computed over it. A beat that
	// carries none leaves the held value, and a seat that never had one stays nil.
	if r.OutputTokens != nil && sess.SpendPromptTokens == nil {
		sess.SpendOut = copyInt(r.OutputTokens)
	}
	sess.LastHeartbeat = time.Now().UTC()
	sess.HeartbeatArrivedAt = sess.LastHeartbeat
	sess.ArrivalUptime = arrivalNow()
	recordTotals(sess, r, dropped)
	recordHarnessVersion(sess, r)
	// A cooperative reporter that knows its model names it (the
	// statusline feed does); one that doesn't sends "" and any
	// prior reading stands. ContextModel is promoted from the embedded
	// SessionContext, so this updates the reading just written above.
	if r.Model != "" {
		sess.ContextModel = r.Model
	}
	// ContextAt is the single "measured" sentinel for the context column,
	// shared with the usage accountant's path below. A cooperative
	// heartbeat is a measurement too, so it stamps it.
	sess.ContextAt = sess.LastHeartbeat
	// ContextAt moves on every beat, so it cannot say whether the seat worked.
	// The work stamp moves when the occupancy or the percentage differs from the
	// reading this beat replaced, when a cost or API-time total moved, or when
	// no stamp exists yet. A percent-only change counts. An unchanged idle beat
	// leaves it.
	if sess.ReadingChangedAt.IsZero() ||
		reading.ContextTokens != prevTokens || reading.ContextPercent != prevPercent ||
		!sess.TotalsChangedAt.Equal(prevTotals) {
		sess.ReadingChangedAt = sess.LastHeartbeat
	}
	if err := s.persistPut(bucketSessions, sess.Key(), sess); err != nil {
		return "", err
	}
	return auth, nil
}

// UpdateSessionBusBeat authenticates a bus beat and, if it holds, stamps
// LastBusBeat and nothing else. It checks the token with the heartbeat's own
// rule, so a refusal reads the same on both RPCs. It never touches the CTX
// reading, ContextAt or LastHeartbeat: those belong to the statusline feed,
// and a bus beat that moved them would let one producer vouch for the other
// (finding-166).
//
// A final beat marked refused (director#837) names one of two fixed causes. It
// records BusRefusedAt and BusRefusedCause and does not stamp LastBusBeat, so a
// leaving shim cannot vouch for the bus it just left. Any other cause, an empty
// one on a refused beat, and any cause on a plain beat is refused with
// ErrBusBeatCause before anything is stored, so server text or a credential
// cannot ride in the field. BusRefusedAt is the arrival time on the store's
// wall clock and only marks the record as unread; the controller reads every
// time it acts on from its own clock.
func (s *Store) UpdateSessionBusBeat(r BusBeatRequest) (HeartbeatAuth, error) {
	if err := checkBusBeatCause(r); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[r.SessionKey]
	if !ok {
		return "", fmt.Errorf("session %s: %w", r.SessionKey, ErrNotFound)
	}
	auth, err := authenticateHeartbeat(sess, r.SessionToken)
	if err != nil {
		return "", fmt.Errorf("session %s: %w", r.SessionKey, err)
	}
	if r.Refused {
		sess.BusRefusedAt = time.Now().UTC()
		sess.BusRefusedCause = r.Cause
		sess.BusRefusedHeld = false
	} else {
		sess.LastBusBeat = time.Now().UTC()
	}
	if err := s.persistPut(bucketSessions, sess.Key(), sess); err != nil {
		return "", err
	}
	return auth, nil
}

// checkBusBeatCause enforces the closed set of causes on a bus beat.
func checkBusBeatCause(r BusBeatRequest) error {
	if !r.Refused {
		if r.Cause != "" {
			return ErrBusBeatCause
		}
		return nil
	}
	switch r.Cause {
	case BusBeatCauseRepaired, BusBeatCauseRefused:
		return nil
	}
	return ErrBusBeatCause
}

// recordTotals stores the statusline's running cost and API-time totals and
// stamps TotalsChangedAt when either moves. A total the beat did not carry
// stays as it was, and one never carried stays nil, so a feed that omits them
// reads as never reported and not as zero. A total appearing for the first time
// counts as a move, and so does a total that goes down (a fresh harness session
// under the same seat): it stamps and the lower value replaces the old one.
// dropped says context fell on this beat against whatever reading came before,
// from any producer. That is a compaction, which is an API call but not the seat
// working, so the beat stores the new totals and leaves the stamp alone. The
// compaction count is a separate rule and is not decided here. CTX%, ContextAt
// and LastHeartbeat are not touched (marvel#801).
func recordTotals(sess *Session, r HeartbeatRequest, dropped bool) {
	moved := false
	if r.CostTotalUSD != nil {
		moved = moved || sess.CostTotalUSD == nil || *sess.CostTotalUSD != *r.CostTotalUSD
		recordCostSample(sess, *r.CostTotalUSD, sess.LastHeartbeat)
		v := *r.CostTotalUSD
		sess.CostTotalUSD = &v
	}
	if r.APIDurationMS != nil {
		moved = moved || sess.APIDurationMS == nil || *sess.APIDurationMS != *r.APIDurationMS
		recordAPISample(sess, *r.APIDurationMS, sess.LastHeartbeat)
		v := *r.APIDurationMS
		sess.APIDurationMS = &v
	}
	if moved && !dropped {
		sess.TotalsChangedAt = sess.LastHeartbeat
	}
}

// recordHarnessVersion stores the harness version a beat carried, with its own
// observed_at: the beat that carried it, which is when marvel saw the claim.
// A beat with no version, or one outside HarnessVersionPattern, changes neither
// the value nor the stamp, so an old reading is never refreshed by a beat that
// said nothing about it (register row R7).
func recordHarnessVersion(sess *Session, r HeartbeatRequest) {
	if r.HarnessVersion == nil || !ValidHarnessVersion(*r.HarnessVersion) {
		return
	}
	sess.HarnessVersion = *r.HarnessVersion
	sess.HarnessVersionAt = sess.LastHeartbeat
}

// UpdateSessionContext records one context-window reading.
//
// Like UpdateSessionMetrics and unlike UpdateSessionHeartbeat this does
// not persist, and a missing session is ignored rather than reported: a
// reading is meaningless once the harness process is gone, and the
// accountant works from a live stream that can outlive a delete by one
// event.
//
// It deliberately does NOT touch LastHeartbeat. LastHeartbeat is a
// liveness contract consumed by the team controller's heartbeat health
// check and by shift readiness. Stamping it from stream activity would
// silently redefine "the agent reported in" as "the harness emitted
// bytes", marking a hung-but-still-streaming session healthy and
// declaring a shifting generation ready. That may eventually be wanted;
// it has to be a ruled decision, not a side effect of picking the
// convenient setter.
func (s *Store) UpdateSessionContext(key string, c SessionContext) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return
	}
	c.ContextAt = time.Now().UTC()
	c.ReadingChangedAt = c.ContextAt
	sess.SessionContext = c
}

// UpdateSessionSpend records the spend-only slice of a session's context
// reading. It writes SpendOut, SpendPromptTokens and OutRate and nothing else:
// not the occupancy fields, not ContextSource and not ContextAt, which is the
// activity signal the watchdog reads, so whether a running-total turn counts as
// activity stays a separate decision. A missing session is ignored and nothing
// is persisted for it. For a present session the spend is written to the bolt
// file the first time it is updated in this process and then at most every
// SpendPersistInterval; the spend held between writes goes out at Checkpoint
// (marvel#777). UpdateSessionContext still does not persist.
func (s *Store) UpdateSessionSpend(key string, sp SessionSpend) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return
	}
	sess.SpendOut, sess.SpendPromptTokens = copyInt(sp.Out), copyInt(sp.PromptTokens)
	sess.SpendFresh, sess.SpendCacheRead, sess.SpendCacheWrite = copyInt(sp.Fresh), copyInt(sp.CacheRead), copyInt(sp.CacheWrite)
	sess.OutRate = sp.OutRate
	sess.SpendPartial = sp.Partial
	sess.SpendTail = nil
	if sp.Tail != nil {
		t := *sp.Tail
		sess.SpendTail = &t
	}
	s.persistSpendLocked(key, sess)
}

// copyInt returns a pointer to a copy of *p, or nil.
func copyInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// SetHarnessState records the watchdog's verdict on a session, nil to clear
// it. It writes that one field and does not persist: a verdict is stale the
// moment the daemon stops, and the watchdog re-derives it. A missing session is
// ignored, since the watchdog works from a snapshot.
func (s *Store) SetHarnessState(key string, hs *HarnessState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return
	}
	if hs == nil {
		sess.HarnessState = nil
		return
	}
	c := *hs
	c.Evidence = append([]string(nil), hs.Evidence...)
	c.Covered = append([]string(nil), hs.Covered...)
	sess.HarnessState = &c
}

// SetTranscriptGap records why the transcript reader has no reading for a
// session, "" when it has one. Like SetHarnessState it is status only and does
// not persist.
func (s *Store) SetTranscriptGap(key, gap string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[key]; ok {
		sess.TranscriptGap = gap
	}
}

// UpdateSessionMetrics records one process-sampler reading. m.MetricsAt
// is set here so every stored reading carries the store's clock.
//
// Unlike UpdateSessionHeartbeat this does not persist. A reading is
// stale the moment the daemon stops, and the sampler refreshes every
// session within one interval of startup, so a bolt write per session
// per interval would buy a number nobody can use. Sessions missing from
// the store are ignored rather than reported: the sampler works from a
// snapshot and a session can be deleted between the snapshot and the
// write.
func (s *Store) UpdateSessionMetrics(key string, m SessionMetrics) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[key]
	if !ok {
		return
	}
	m.MetricsAt = time.Now().UTC()
	sess.SessionMetrics = m
}

// AuthenticateLiveSession checks a heartbeat token against a running session
// and returns a snapshot of it.
//
// It differs from the heartbeat check in two ways. A record with no token
// hash is refused, not admitted, because that exemption exists so a live
// fleet survives an upgrade and a credential broker has no such fleet to
// protect. And a session that is not running is refused, so a crashed or
// failed record cannot be used to mint a credential. A session marked Ending
// is refused too: its end has been reported and its row has not left yet.
func (s *Store) AuthenticateLiveSession(key, token string) (Session, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[key]
	if !ok {
		return Session{}, fmt.Errorf("session %s: %w", key, ErrNotFound)
	}
	if sess.State != SessionRunning || sess.Ending || sess.HeartbeatTokenHash == "" {
		return Session{}, fmt.Errorf("session %s: %w", key, ErrHeartbeatUnauthorized)
	}
	if _, err := authenticateHeartbeat(sess, token); err != nil {
		return Session{}, fmt.Errorf("session %s: %w", key, err)
	}
	return cloneSession(sess), nil
}
