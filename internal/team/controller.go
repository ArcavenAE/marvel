// Package team implements the team controller — a reconciliation loop
// that maintains desired replica count for each role within each team,
// and orchestrates shift operations (rolling session replacement).
package team

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/backoff"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/timing"
)

// Controller reconciles desired team state with actual running sessions.
type Controller struct {
	// Timing records the reconcile pass and missed ticks. Nil records nothing.
	Timing *timing.Registry
	// hibernateSaid is the Since of the hibernate mark team.hibernated was last
	// emitted for, per team, so it is said once. In memory: a restart says it again.
	hibernateSaid map[string]time.Time
	// aliveWritten is when noteAlive last wrote the alive stamp, under aliveMu.
	// In memory: a restart starts it empty and writes on its first tick.
	aliveMu      sync.Mutex
	aliveWritten time.Time
	store        *api.Store
	sessMgr      *session.Manager
	// seats overrides the session-manager calls a replacement makes; zero in
	// production (replace.go).
	seats      seatOps
	SocketPath string
	// Events receives structured state-transition events. Nil is safe.
	Events events.Emitter
	// Suspended reports whether the cluster is suspended. While it is true
	// the reconcile tick returns before it reaps, judges health or spawns:
	// tmux is stopped, so every pane would read dead. Nil means never.
	Suspended func() bool
	mu        sync.Mutex

	// rings holds each running session's evaluation tick ring, guarded by
	// ringMu (not mu: the readers must not wait for a reconcile pass).
	ringMu sync.Mutex
	rings  map[string]*TickRing
	// load is the per-team load rows the last evaluation tick computed, under
	// loadMu.
	loadMu sync.Mutex
	load   []api.TeamLoad
	// clusterWindow is the operator's watchdog.window, under ringMu.
	clusterWindow time.Duration

	// autoShiftsThisTick counts automatic shifts initiated during the current
	// ReconcileOnce pass, reset at the top of each pass. It caps automatic
	// initiations to maxAutoShiftsPerTick fleet-wide per tick so correlated
	// context pressure across roles or teams does not fire a burst of shifts
	// into the shared per-account rate limit at once (the aggregation hazard,
	// aae-orc-hfc0). Excess triggers wait for a later tick; with pre-emptive
	// headroom the couple-second stagger is immaterial. Guarded by mu.
	autoShiftsThisTick int

	// suspended is the last fleet suspend a resume applied, so the schedule clock
	// can say a firing was missed during it (pause.go). In memory only.
	suspended suspendWindow

	// handoffProbes runs the max-age handoff marker reads (shift_handoff.go).
	handoffProbes handoffProbes

	// replaceStuck is what has been said about each stuck replacement, by
	// predecessor key: whether the event was emitted, which recipients took the
	// envelope or refused it, and its place in line. stuckDue is the pairs this
	// pass queued to publish for, and stuckSeq hands out places in line
	// (replace_stuck.go). In memory: a restart says it again. Guarded by mu.
	replaceStuck map[string]*stuckNotice
	stuckDue     []stuckDue
	stuckSeq     uint64

	// handoffDirs is the handoff directory held open for each pending request
	// (handoff_dirs.go). Guarded by mu.
	handoffDirs handoffDirs

	// afterHandoffWrite, when set, runs between a handoff.put's write and its
	// re-check. A test uses it to change the request mid-put; nil in production.
	afterHandoffWrite func()

	// missingEmitted is when each escalated session's handoff-missing event
	// was last emitted, so it repeats once per window (shift_handoff.go).
	// In memory, deliberately: a restart repeats it at once. Guarded by mu.
	missingEmitted map[string]time.Time
	// stuckEmitted is the RequestedAt of the request whose stuck event was
	// emitted, per session key, so each request is reported once. It is in
	// memory like missingEmitted: a restart may report a still-stuck request
	// once more, which is the point of a report that can be missed. Guarded
	// by mu.
	stuckEmitted map[string]time.Time
	// stuckAt is when the stuck event was last emitted for a session's request,
	// so the director's one repeat goes only after a stuck event that follows its
	// first notice. In memory: a restart can re-emit the event, and the cap is
	// on the request, so the director still gets two at most.
	stuckAt map[string]time.Time
	// publishRecords is what the controller remembers, in memory, about
	// publishing each escalated session's request to the supervisor
	// (shift_handoff_deliver.go). The count and time are durable on the request.
	publishRecords map[string]*publishRecord
	// busReports is what the controller keeps, in memory, about delivering each
	// bus-credential report (bus_refusal.go), the way publishRecords does for
	// handoff-missing: a report whose publish failed waits here for its retry.
	busReports map[string]*busReport

	// checkReported is, for each team and cause already told, the roles that
	// were named and still stand refused.
	checkReported map[string]map[string]bool

	// roleHealth tracks per-role crash-loop state: restart count and
	// next-allowed-restart deadline. Keyed by workspace/team/role so
	// state survives session delete+recreate across restarts — the
	// pre-fix implementation reset the counter on every rebuild, which
	// made the backoff and max-restart caps impossible to enforce.
	// See ArcavenAE/marvel#11.
	//
	// This map is the live copy; the store's role_health bucket is its
	// durable mirror, written through on every change and read back by
	// RehydrateRoleHealth at daemon start. See aae-orc-qdew.
	roleHealth map[string]*RoleHealth

	// admissionHolds latches the last emitted admission Verdict.Key() per
	// role so a standing refusal emits one event per transition rather than
	// one per reconcile tick. Keyed like roleHealth ("workspace/team/role").
	//
	// In-memory only, deliberately. RoleHealth persists because a restart
	// count is history a restart must not erase; an admission hold is
	// derived from live state and recomputed within one tick of daemon
	// start, so a durable copy could only outlive its cause. Re-emitting
	// once after a restart is correct: the operator restarted the daemon and
	// the condition is still true. See aae-orc-qiay.
	admissionHolds map[string]string
	// Publisher delivers a handoff-missing escalation to the team's
	// supervisor role over the bus. Nil means event-only (handoff-missing-delivery.md).
	Publisher HandoffPublisher
	// BusGate reports whether the cluster bus can take new sessions and, when
	// it cannot, why. Nil means no managed bus, so no gate. A spawn withheld
	// by the gate is RoleHold with HoldBus and one bus.unavailable per role
	// per transition, the admission-latch shape (aae-orc-xy1dh).
	BusGate func() (ready bool, reason string)
	// LeafUp reports whether the cluster's leaf connection to the hub is up. The
	// director leg of an escalation is on only while it is. Nil means no leg.
	LeafUp func() bool
	// busHolds latches the roles currently held for the bus, so a standing
	// outage announces itself once per role rather than once per tick.
	busHolds map[string]bool
	// exposureHolds latches the roles held for an exposure, once per transition.
	exposureHolds map[string]bool
	// crashMu guards crashPending: the keys of the crashed seats a role's
	// replacements have not yet taken, per role and generation. Memory only: a
	// daemon restart between the clear and the spawn drops them.
	crashMu      sync.Mutex
	crashPending map[crashPendingKey][]string

	// Exposures is where the exposure gate reads what a slot has read. Nil
	// means the store. A role with no Writes never reads it (marvel#945).
	Exposures ExposureSource

	// ShiftTimeout bounds how long a single shift may run before the
	// reconciler declares it stuck and aborts it. Zero uses
	// defaultShiftTimeout. See aae-orc-qkfl.
	ShiftTimeout time.Duration

	// Snapshots supplies the measured state a full admission check needs.
	// Nil is safe and means count-shaped clauses only, which is all the
	// reconciler ever evaluates anyway (R2 in internal/admission: gating
	// repair on a monotonic meter would be an outage). It exists for
	// InitiateShift, whose cumulative clause needs the daemon's meter, and
	// keeps this package free of any usage import.
	Snapshots Snapshotter

	// Notify delivers a line of text to a session's pane, as `marvel inject`
	// does. The max-age trigger uses it to ask a seat for its handoff
	// (design D5 step 1), and the view notice uses it to say a view moved. The
	// origin names which, so the inject record and any refusal carry the right
	// injector. Nil means no delivery: the request is still recorded, and its
	// event says the notice did not reach the pane.
	Notify func(sess api.Session, text, origin string) error

	// SealViewTrees hollows and seals the named superseded trees of a seat's
	// view. Nil means nothing is sealed and the trees stay readable until
	// teardown (docs/design/readonly-view.md section 6).
	SealViewTrees func(sess api.Session, view string, commits []string) error

	// now is an injection point for tests; nil means time.Now().UTC().
	now func() time.Time
	// pruneHook, when set, runs inside Prune at the named step for a team:
	// "delete" just before the step that deletes the team's record, and
	// "sessions" just before its sessions are deleted. Tests use it to change
	// the store in those windows; it is nil in the daemon.
	pruneHook func(key, step string)

	// CaptureScreen reads a session's pane history, and RetiredDir is where a
	// retired seat's last screen is saved (<marvel home>/retired). The daemon
	// sets both; with either unset a retirement saves no screen and says so.
	CaptureScreen func(sess api.Session) (string, error)
	RetiredDir    string
	// OnPruned, when set, is told the teams a reconcile pass deleted as the
	// end of a prune, after c.mu is released, so the daemon can revoke their
	// broker users as marvel delete team does.
	OnPruned func(teams []string)

	// retireSeen marks the retirements this controller has looked at since it
	// started, so a seat found dead on the first look is a pane that did not
	// survive a restart. retireEnded records when a retiring seat was first
	// seen no longer alive, so its outcome waits for a marker read begun at
	// or after that moment. retireDirs holds each retirement's handoff
	// directory open, as handoffDirs does for a shift request. roleDrained
	// counts, per dropped role, the seats asked to leave, for role.removed.
	// prunedThisTick collects the teams a pass deleted for OnPruned. All under
	// c.mu.
	retireSeen     map[string]bool
	retireEnded    map[string]time.Time
	retireDirs     map[string]heldDir
	roleDrained    map[string]int
	prunedThisTick []string
	// jitter draws a firing's random delay up to its schedule's jitter;
	// nil means a uniform draw. Tests set it to return zero.
	jitter func(max time.Duration) time.Duration

	// heldNoted holds the roles whose hold has been reported. Guarded by mu.
	heldNoted map[string]bool
}

// Snapshotter supplies the measured state one admission check evaluates.
// The daemon implements it over its usage accountant.
type Snapshotter interface {
	AdmissionSnapshot(t api.Team) admission.Snapshot
}

// RoleHealth is the per-role crash-loop tracking state.
type RoleHealth struct {
	RestartCount  int
	LastRestartAt time.Time
	// BackoffUntil is the wall-clock after which the next restart is
	// allowed. Sessions whose role is inside the backoff window are
	// marked SessionCrashLoopBackOff and left alive (not deleted) so
	// operators see the condition and the reconciler doesn't respawn.
	BackoffUntil time.Time
	// HealthySince stamps when the role began an unbroken healthy streak
	// after its most recent charge; the zero value means no active streak
	// (never healthy, or a crash/flap cleared it). Once the streak reaches
	// restartCountDecayWindow, evaluateHealth resets RestartCount so a role
	// that has run clean for a while does not carry a lifetime-sized backoff
	// into its next crash. In-memory only (not persisted): a daemon restart
	// conservatively restarts the streak rather than granting decay early.
	// See decayHealthyRoles and aae-orc-fv3h.
	HealthySince time.Time
}

// Restart backoff is backoff.Restart: exponential with a 5-minute cap, the
// defaults Skippy suggested in ArcavenAE/marvel#11.
const (
	// restartCountDecayWindow is how long a role must run continuously
	// healthy before its accumulated RestartCount decays back to zero
	// (success-based decay, kubelet's model — a container that has run
	// successfully for a stability period resets its crash-loop backoff).
	// Ten minutes is long enough that a genuinely flapping role never
	// reaches it (its next crash resets the streak) yet short enough that a
	// role which recovered does not carry old restarts for hours. See
	// decayHealthyRoles and aae-orc-fv3h.
	restartCountDecayWindow = 10 * time.Minute
	// defaultShiftTimeout bounds how long a shift may run before the
	// reconciler treats it as stuck. A launch whose new generation never
	// reaches readiness (e.g. a heartbeat-checked role that never beats)
	// would otherwise hold the team in phase=launching forever, both
	// generations running and scale refused. Ten minutes is generous for
	// agent warm-up while still bounded. Override per Controller via
	// ShiftTimeout. See aae-orc-qkfl.
	defaultShiftTimeout = 10 * time.Minute
)

// NewController creates a team controller.
func NewController(store *api.Store, sessMgr *session.Manager) *Controller {
	return &Controller{
		store:          store,
		sessMgr:        sessMgr,
		roleHealth:     make(map[string]*RoleHealth),
		admissionHolds: make(map[string]string),
		busHolds:       make(map[string]bool),
		exposureHolds:  make(map[string]bool),
	}
}

// aliveStampEvery is the least time between two writes of the daemon's alive
// stamp. A tick inside it leaves the stamp alone, so the stamp costs one bolt
// write a minute and not one per tick.
const aliveStampEvery = time.Minute

// noteAlive writes the daemon's alive stamp (docs/design/resume-on-boot.md,
// RB3), at most once an aliveStampEvery. The throttle lives in memory and
// starts empty, so the first tick after a restart overwrites whatever stamp the
// last run left. A store with no bolt file has nothing to stamp and says
// nothing; any other failure is logged and retried on the next tick.
func (c *Controller) noteAlive() {
	now := c.nowUTC()
	c.aliveMu.Lock()
	defer c.aliveMu.Unlock()
	if !c.aliveWritten.IsZero() && now.Sub(c.aliveWritten) < aliveStampEvery {
		return
	}
	if err := c.store.PersistAliveStamp(now); err != nil {
		if !errors.Is(err, api.ErrBoltNotOpen) {
			log.Printf("alive stamp: %v", err)
		}
		return
	}
	c.aliveWritten = now
}

func (c *Controller) nowUTC() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now().UTC()
}

func (c *Controller) shiftTimeout() time.Duration {
	if c.ShiftTimeout > 0 {
		return c.ShiftTimeout
	}
	return defaultShiftTimeout
}

func (c *Controller) getRoleHealth(key string) *RoleHealth {
	rh, ok := c.roleHealth[key]
	if !ok {
		rh = &RoleHealth{}
		c.roleHealth[key] = rh
	}
	return rh
}

// RehydrateRoleHealth loads persisted crash-loop state into the
// controller's map. Called at daemon start after Store.OpenBolt has
// rehydrated the rest of L2, so a role sitting in a backoff window (or
// frozen at MaxRestarts saturation) stays held back across a daemon
// restart instead of getting a free respawn on the first reconcile tick.
// No-op when persistence is disabled. See aae-orc-qdew.
func (c *Controller) RehydrateRoleHealth() error {
	recs, err := c.store.ListRoleHealth()
	if err != nil {
		return fmt.Errorf("load role health: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rec := range recs {
		c.roleHealth[rec.Key] = &RoleHealth{
			RestartCount:  rec.RestartCount,
			LastRestartAt: rec.LastRestartAt,
			BackoffUntil:  rec.BackoffUntil,
		}
	}
	if len(recs) > 0 {
		log.Printf("role health: rehydrated %d role(s) from durable state", len(recs))
	}
	return nil
}

// persistRoleHealth mirrors one role's state into the store. A failed
// write costs the backoff window across the next restart, not
// correctness now, so it logs rather than propagating. Caller holds
// c.mu.
func (c *Controller) persistRoleHealth(key string, rh *RoleHealth) {
	if err := c.store.PersistRoleHealth(api.RoleHealthRecord{
		Key:           key,
		RestartCount:  rh.RestartCount,
		LastRestartAt: rh.LastRestartAt,
		BackoffUntil:  rh.BackoffUntil,
	}); err != nil {
		log.Printf("persist role health %s: %v", key, err)
	}
}

// forgetRoleHealth drops one role's durable state, paired with the
// in-memory delete in the cascade-clear helpers. Caller holds c.mu.
func (c *Controller) forgetRoleHealth(key string) {
	if err := c.store.DeleteRoleHealth(key); err != nil {
		log.Printf("delete role health %s: %v", key, err)
	}
}

// RoleHealthSnapshot returns the current restart state for a role,
// useful for tests and for `marvel describe team` observability.
// Returns (nil, false) if the role has no recorded crash-loop history.
// The result is a full value copy of RoleHealth (flat ints and timestamps,
// so a struct copy is a deep copy — go.md rule 12), including HealthySince:
// an operator needs it to tell a role about to decay from one that just
// started its window, and copying the whole struct means a future field
// cannot be silently dropped here the way HealthySince once was.
func (c *Controller) RoleHealthSnapshot(workspace, team, role string) (*RoleHealth, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := workspace + "/" + team + "/" + role
	rh, ok := c.roleHealth[key]
	if !ok {
		return nil, false
	}
	rhCopy := *rh
	return &rhCopy, true
}

// SnapshotRoleHealth returns a value copy of every role's crash-loop state,
// keyed workspace/team/role. RoleHealth is flat (ints and timestamps), so a
// struct copy is a full deep copy; the result is decoupled from the live map
// and safe to read without holding c.mu (go.md rule 12).
func (c *Controller) SnapshotRoleHealth() map[string]RoleHealth {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]RoleHealth, len(c.roleHealth))
	for k, rh := range c.roleHealth {
		out[k] = *rh
	}
	return out
}

// ProjectHeldRoleRows joins the two truths marvel keeps about a role — its
// live session rows (store.sessions) and its crash-loop state (RoleHealth) —
// into the synthetic rows `get sessions` needs so a held-down role reads as
// held rather than absent. restartSession deletes a crash-looping session's
// row before setting the backoff, so a single-replica restart_policy=always
// role is missing from the session table for the whole (growing) backoff
// window; the absence is indistinguishable from "never declared" or
// "deleted".
//
// For each declared role whose live row count is below its replica count AND
// whose gap RoleHealth explains, it returns Replicas-rowCount synthetic rows
// carrying the derived crash-loop state. Roles at or above their replica
// count get nothing — a saturated or restart_policy=never role keeps its
// terminal SessionFailed row, which is why aae-orc-83m9's "saturated role is
// absent" premise is refuted here: that row never left. A gap with no
// RoleHealth also gets nothing — that is a mid-flight spawn the reconciler
// is about to fill, and inventing a row there would be noise.
//
// This is read-model composition only: the reconciler, its counting, its
// tests, and RoleHealth persistence are untouched. SnapshotRoleHealth is
// taken under c.mu and released before the store reads, so c.mu and the
// store lock are never held together. See aae-orc-prhx, aae-orc-83m9.
func (c *Controller) ProjectHeldRoleRows(store *api.Store) ([]api.Session, map[string]string) {
	health := c.SnapshotRoleHealth()
	now := c.nowUTC()
	var out []api.Session
	reasons := map[string]string{}
	for _, t := range store.ListTeams() {
		for i := range t.Roles {
			role := &t.Roles[i]
			rh, ok := health[t.Workspace+"/"+t.Name+"/"+role.Name]
			if !ok {
				continue
			}
			// Only a role still inside its backoff window is genuinely held
			// down. Success-based decay (fv3h) eventually clears a recovered
			// role's RoleHealth, but only after restartCountDecayWindow of
			// health; in the interval between recovery and decay a role can
			// still carry RoleHealth with an elapsed backoff, so a benign dip
			// below replicas (mid-spawn, scale-up) must not synthesize a
			// crashloop-backoff row with a past deadline. The saturation
			// sentinel is far in the future, so a frozen role that somehow
			// presented a gap still reads as held. During real backoff the row
			// is deleted and BackoffUntil is in the future, so nothing
			// legitimate is hidden.
			if !rh.BackoffUntil.After(now) {
				continue
			}
			// Row count across any state and any generation: a Failed or
			// Crashed row IS representation the operator sees, so a role
			// that kept one is not synthesized.
			rows := store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name)
			gap := t.DesiredReplicas(role) - len(rows)
			if gap <= 0 {
				// The role kept its terminal rows, so there is nothing to
				// synthesize — but a frozen or saturated role's row reads
				// state=failed with Reason="", which is exactly what an
				// ordinary failure about to be replaced looks like. The
				// operator cannot tell "done trying" from "coming back".
				//
				// Annotate rather than synthesize. Only the sentinel means
				// terminal; a real backoff window is a different condition
				// and its rows are already gone. See aae-orc-kj5bq and
				// finding-032 §5, whose "Reason empty for real rows" is a
				// STORE invariant — the projection may set it on the copies
				// it returns; the stored row keeps it empty forever.
				if rh.BackoffUntil.Equal(saturationFreezeUntil) {
					reason := terminalRoleReason(role, rh)
					for i := range rows {
						// A completed headless run is not alive either, but
						// it is not what the freeze is about: it holds its
						// slot on its own merit (ADR-010) and reads
						// succeeded, never failed.
						if rows[i].State.CountsAsAlive() || rows[i].State == api.SessionSucceeded {
							continue
						}
						reasons[rows[i].Key()] = reason
					}
				}
				continue
			}
			reason := fmt.Sprintf("restart #%d, backoff until %s", rh.RestartCount, rh.BackoffUntil.Format(time.RFC3339))
			for n := 0; n < gap; n++ {
				out = append(out, api.Session{
					Name:       fmt.Sprintf("%s-%s-g%d-held-%d", t.Name, role.Name, t.Generation, n),
					Workspace:  t.Workspace,
					Team:       t.Name,
					Role:       role.Name,
					Generation: t.Generation,
					// Only case that fires: a role cooling down inside its
					// backoff window. Saturated / restart_policy=never roles
					// keep their real SessionFailed row (rowCount==Replicas)
					// and are never synthesized. Any gap that reaches here is
					// rendered crashloop-backoff rather than a new
					// SessionState the reconciler's CountsAsAlive does not
					// know; frozen/saturated enrichment rides Reason, not the
					// enum. See §2.2 of the listing-join design.
					State:        api.SessionCrashLoopBackOff,
					RestartCount: rh.RestartCount,
					Reason:       reason,
				})
			}
		}
	}
	return out, reasons
}

// terminalRoleReason renders why a role will spawn no replacement. Two
// distinct conditions share the saturation sentinel and an operator needs
// them apart: restart_policy=never never intended to restart, while
// saturation means it tried and gave up after max_restarts.
func terminalRoleReason(role *api.Role, rh RoleHealth) string {
	if role.RestartPolicy == api.RestartNever {
		return "frozen: restart_policy=never, no replacement will be spawned"
	}
	return fmt.Sprintf("saturated: max_restarts=%d reached after %d restart(s), no replacement will be spawned; clear with `marvel reset-health`",
		role.MaxRestarts, rh.RestartCount)
}

// ClearRoleHealthForTeam deletes crash-loop state for every role under
// the given (workspace, team). Called from the cascade delete path in
// daemon.handleDelete so that a subsequent re-apply of the same manifest
// starts with a fresh RestartCount and BackoffUntil — without this,
// accumulated state survives workspace/team delete (the map is keyed
// by name, which the operator is free to reuse) and the reconciler
// refuses spawns until the prior generation's backoff window elapses.
// If the prior generation hit MaxRestarts saturation, BackoffUntil
// would be frozen far in the future and the role would never recover.
// See ArcavenAE/marvel#29.
func (c *Controller) ClearRoleHealthForTeam(workspace, team string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearRoleHealthForTeamLocked(workspace, team)
}

// clearRoleHealthForTeamLocked is ClearRoleHealthForTeam for a caller that
// holds c.mu.
func (c *Controller) clearRoleHealthForTeamLocked(workspace, team string) {
	prefix := workspace + "/" + team + "/"
	for k := range c.roleHealth {
		if strings.HasPrefix(k, prefix) {
			delete(c.roleHealth, k)
			c.forgetRoleHealth(k)
		}
	}
	c.dropAdmissionHolds(prefix)
}

// ClearRoleHealthForWorkspace deletes crash-loop state for every role
// under every team in the given workspace. Called from the workspace-
// delete cascade. See ClearRoleHealthForTeam for the rationale.
func (c *Controller) ClearRoleHealthForWorkspace(workspace string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := workspace + "/"
	for k := range c.roleHealth {
		if strings.HasPrefix(k, prefix) {
			delete(c.roleHealth, k)
			c.forgetRoleHealth(k)
		}
	}
	c.dropAdmissionHolds(prefix)
}

// ClearRoleHealthForRole deletes crash-loop state for a single role — the
// operator's "this role is fine now" verb, exposed as `marvel reset-health`.
// It is the single-role sibling of ClearRoleHealthForTeam: it removes one
// role's accumulated RestartCount and backoff (including a saturation or
// restart_policy=never freeze) without deleting the whole team, which was the
// only prior route to clearing a role's restart history. Returns whether a
// record existed, so the caller can distinguish a reset from a no-op. Success-
// based decay (see decayHealthyRoles) is the automatic counterpart; this verb
// is the manual override, and the only sanctioned way to thaw a frozen role
// short of a team delete. See aae-orc-fv3h.
func (c *Controller) ClearRoleHealthForRole(workspace, team, role string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := workspace + "/" + team + "/" + role
	// reset-health also clears a schedule frozen by on_failure (design
	// section 2). The next firing then runs as declared.
	thawed := false
	if st, ok := c.store.GetScheduleStatus(key); ok && st.Frozen {
		if _, err := c.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
			st.Frozen = false
			return true
		}); err != nil {
			log.Printf("warning: thaw schedule %s: %v", key, err)
		} else {
			thawed = true
		}
	}
	if _, ok := c.roleHealth[key]; !ok {
		return thawed
	}
	delete(c.roleHealth, key)
	c.forgetRoleHealth(key)
	return true
}

// ReconcileOnce runs one reconciliation pass for all teams.
// Reaps dead sessions first so the reconciler sees accurate state.
func (c *Controller) ReconcileOnce() {
	c.noteAlive()
	// Before anything that can end the pass early: an unused pre-flight pass
	// holds a password file, whatever the teams are doing.
	if c.sessMgr != nil {
		c.sessMgr.ExpirePasses()
	}
	start := time.Now()
	pruned := c.reconcileOnceLocked()
	c.Timing.Record(timing.SiteReconcilePass, time.Since(start))
	if len(pruned) > 0 && c.OnPruned != nil {
		c.OnPruned(pruned)
	}
}

// reconcileOnceLocked is the pass itself, under c.mu. It returns the teams it
// deleted as the end of a prune.
func (c *Controller) reconcileOnceLocked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Suspended != nil && c.Suspended() {
		return nil
	}
	c.prunedThisTick = nil
	c.pruneCrashPending()

	// The reap path converges with the health path on the crash-loop
	// bookkeeping: a clean exit that vacates the pane is just as much a
	// crash as a stale heartbeat, and must bump RoleHealth counters +
	// extend the backoff window. Without this, `marvel inject ... "exit"`
	// respawned instantly forever (ArcavenAE/marvel#11). We defer the
	// spawn decision to reconcileRole, which already honors BackoffUntil
	// and (now) MaxRestarts saturation.
	//
	// The charge is per role per tick, not per lost replica: see
	// noteReapedCrash.
	c.reapDeadLocked(nil)
	c.evaluateHealth()
	c.releaseHandoffDirsLocked()

	// A policy that reads a settings file is projected again when the file
	// changed, so a rewritten file reaches its sessions without a recast. Each
	// session's file is written only on a change.
	if c.sessMgr != nil {
		c.sessMgr.ReprojectFileBacked()
		// A seat's token and bus password files are written back when a
		// sweep or a purge took them, so its next call is not refused.
		c.sessMgr.BackfillSecretFiles()
		c.sessMgr.RestoreSecretFiles()
	}

	// Reset the per-tick automatic-shift budget before the team loop so the
	// fleet-wide cap (maxAutoShiftsPerTick) applies across every team this
	// pass, not per team. See evaluateShiftTriggers.
	c.autoShiftsThisTick = 0
	c.stuckDue = nil

	teams := c.store.ListTeams()
	c.dropStaleRefusals(teams)
	// The clock writes firings before the roles are planned, so a firing
	// that comes due this tick spawns this tick.
	c.reconcileScheduleClock(teams)
	// The cadence clock opens slot records for interactive roles and nothing
	// else; a slot opened this tick is visible to the steps after it.
	c.reconcileCadenceClock(teams)
	for i := range teams {
		c.reconcileTeam(&teams[i])
	}
	// After every team, so the pass's few attempts go to the longest waiting.
	c.publishStuckNotices()
	c.reconcileScheduleFreshness(teams)
	return c.prunedThisTick
}

// releaseLibraryHold drops the hold of a role that no longer wants a seat. A
// failed delete is logged and tried again on a later pass.
func (c *Controller) releaseLibraryHold(workspace, team, role string) {
	if _, err := c.sessMgr.ReleaseLibraryHold(workspace, team, role); err != nil {
		log.Printf("warning: %v", err)
	}
}

func roleIn(teams []api.Team, workspace, team, role string) *api.Role {
	for i := range teams {
		if teams[i].Workspace != workspace || teams[i].Name != team {
			continue
		}
		for j := range teams[i].Roles {
			if teams[i].Roles[j].Name == role {
				return &teams[i].Roles[j]
			}
		}
	}
	return nil
}

// dropStaleRefusals clears the standing placement refusal of a role whose team
// or role no longer exists. A role that still exists is cleared by
// applyRolePlan when it stops wanting a spawn.
func (c *Controller) dropStaleRefusals(teams []api.Team) {
	if c.sessMgr == nil {
		return
	}
	for _, r := range c.sessMgr.PlacementRefusals() {
		found := false
		for i := range teams {
			if teams[i].Workspace != r.Workspace || teams[i].Name != r.Team {
				continue
			}
			for j := range teams[i].Roles {
				if teams[i].Roles[j].Name == r.Role {
					found = true
				}
			}
		}
		if !found {
			c.sessMgr.ClearPlacementRefusal(r.Workspace, r.Team, r.Role)
		}
	}
	// A hold outlives a restart, when no refusal is standing yet, and a check
	// can be running for a role that reports nothing. So the roles that are
	// gone, or name no definition now, are found from the manager's records.
	for _, key := range c.sessMgr.LibraryRoles() {
		parts := strings.Split(key, "/")
		if len(parts) != 3 {
			continue
		}
		role := roleIn(teams, parts[0], parts[1], parts[2])
		_, held := c.store.LibraryHold(key)
		// A run is never held.
		run := role != nil && (role.Schedule != nil || role.Runtime.Mode == api.RuntimeModeHeadless)
		if role == nil || role.Definition == "" || (run && held) {
			c.releaseLibraryHold(parts[0], parts[1], parts[2])
		}
	}
}

// maxAutoShiftsPerTick caps how many automatic shifts the controller initiates
// in one reconcile pass, fleet-wide. It staggers correlated context pressure
// across ticks so an automatic actuator cannot burst the shared per-account
// rate limit (aae-orc-hfc0). One per tick is deliberately conservative: a
// pre-emptive trigger fires with headroom to spare, so a few-second delay for
// the second and later roles costs nothing.
const maxAutoShiftsPerTick = 1

// reapDeadLocked reaps sessions whose panes have vanished, charging each role's
// crash accounting once per tick and emitting it. It is the pane-liveness
// prefix shared by ReconcileOnce and RefreshLiveness — factored out so the
// daemon can establish a truthful live-session count at start without also
// running a spawning reconcile. Caller holds c.mu.
//
// skip names the teams (by key) whose lost seats this call takes without
// charging or freezing them: the teams the boot decision resumes, whose seats a
// reboot took and did not crash (docs/design/resume-on-boot.md section 2.2).
// The rows are still marked crashed and lose their pane, as for any lost seat.
// It is an argument, never controller state, so only the one call that is
// handed a set skips: ReconcileOnce passes nil, and a crash in a resumed team
// from the first tick on is charged as ever.
func (c *Controller) reapDeadLocked(skip map[string]bool) {
	charged := make(map[string]*reapCharge)
	for _, r := range c.sessMgr.ReapDead() {
		if skip[r.Workspace+"/"+r.Team] {
			continue
		}
		c.noteReapedCrash(r, charged)
	}
	c.emitReapAccounting(charged)
}

// RefreshLiveness reaps sessions whose panes have vanished so the store's
// alive-count reflects the panes that actually survived, WITHOUT reconciling
// desired state (no spawns). The daemon calls it at start after adoption and
// before InitConvergencePosture: a team whose panes did not survive (a host
// reboot leaves stale Running records with dead panes) must be counted as the
// cold team it is, not read as alive and given the converge posture. skip
// names the teams the boot decision resumes, whose lost seats the reap takes
// without a charge (see reapDeadLocked); nil charges every team. Takes
// c.mu; must not be called by a caller already holding it.
func (c *Controller) RefreshLiveness(skip map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reapDeadLocked(skip)
}

// InitConvergencePosture sets each team's convergence posture from the ground
// truth left by adoption (and RefreshLiveness's reap): a team with any live
// session is PostureConverge — a daemon restarted under an operator, its fleet
// still running, is maintained, crash-loop restarts and top-ups included; a
// team with none is PostureHold — a fresh or stale start holds at the start
// line and waits for `marvel converge`.
//
// This is the money-safety guarantee for aae-orc-cxdf. It OVERRIDES whatever
// posture the store rehydrated, so a stale bolt that persisted PostureConverge
// cannot cold-spawn a fleet nobody asked for: only surviving panes yield
// converge. It answers the ticket's central question (a daemon restarted under
// an operator vs one started fresh) with a fact the daemon can observe — the
// panes — rather than a guess.
//
// Called once from daemon Start after adoption + RefreshLiveness, before the
// reconcile loop. tu2e (resume-on-power) will let an operator opt a team out of
// the hold default. Takes c.mu; must not be called by a caller already holding
// it.
func (c *Controller) InitConvergencePosture() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.store.ListTeams() {
		want := api.PostureHold
		if api.CountAlive(c.store.ListSessionsByTeam(t.Workspace, t.Name)) > 0 {
			want = api.PostureConverge
		}
		if t.Posture() == want {
			continue // already correct (incl. a pre-field "" record that reads hold)
		}
		key := t.Key()
		now := c.nowUTC()
		if err := c.store.UpdateTeam(key, func(live *api.Team) error {
			// Keep what this derivation overwrites (RB2), unless the record
			// already carries it from an earlier cold start: a start-written
			// posture is not the operator's fact, so a second start must not
			// replace the carried one with it.
			if live.PriorPosture == nil || live.PostureSource != api.PostureSourceStart {
				live.PriorPosture = &api.PriorPosture{Posture: live.Posture(), Source: live.PostureSource, SetAt: live.PostureSetAt}
			}
			live.ConvergencePosture = want
			live.PostureSource = api.PostureSourceStart
			live.PostureSetAt = now
			return nil
		}); err != nil {
			return fmt.Errorf("init convergence posture for %s: %w", key, err)
		}
	}
	return nil
}

// SetConvergencePosture sets the convergence posture for one team, or for every
// team when teamKey is empty, persisting it, and returns the steady-state plans
// the posture now permits so a caller can report what a converge will do. It
// does NOT reconcile — the caller drives that (the converge RPC reconciles
// immediately; a future majordomo may batch). This is the control-plane lever
// behind `marvel converge`; the CLI is one client of it, so the same lever is
// available to an in-process assessor. Takes c.mu; must not be called by a
// caller already holding it.
func (c *Controller) SetConvergencePosture(teamKey string, posture api.ConvergencePosture) ([]RolePlan, error) {
	if posture != api.PostureConverge && posture != api.PostureHold {
		return nil, fmt.Errorf("unknown convergence posture %q", posture)
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	var targets []api.Team
	if teamKey == "" {
		targets = c.store.ListTeams()
	} else {
		t, err := c.store.GetTeam(teamKey)
		if err != nil {
			return nil, err
		}
		if t.Hibernate != nil && t.Hibernate.State == api.HibernateHibernated {
			return nil, fmt.Errorf("%s is hibernated; run marvel wake", teamKey)
		}
		targets = []api.Team{t}
	}

	var plans []RolePlan
	for i := range targets {
		// A converge of every team leaves a hibernated one alone: only a wake
		// lifts its mark.
		if targets[i].Hibernate != nil && targets[i].Hibernate.State == api.HibernateHibernated {
			continue
		}
		key := targets[i].Key()
		now := c.nowUTC()
		if err := c.store.UpdateTeam(key, func(live *api.Team) error {
			live.ConvergencePosture = posture
			live.PostureSource = api.PostureSourceOperator
			live.PriorPosture = nil
			if posture == api.PostureConverge {
				live.BootWithheld = nil // a hold starts nothing, so it leaves the list
			}
			live.PostureSetAt = now
			return nil
		}); err != nil {
			return nil, fmt.Errorf("set convergence posture for %s: %w", key, err)
		}
		// Report the plan against fresh state so the caller can tell the
		// operator what the reconcile it is about to drive will spawn. A team
		// mid-shift is deferred to the shift path, so skip it here as
		// PlanConvergence does.
		t, err := c.store.GetTeam(key)
		if err != nil {
			return nil, err
		}
		if t.Shift.Phase != api.ShiftNone {
			continue
		}
		for j := range t.Roles {
			plans = append(plans, c.planRole(&t, &t.Roles[j], t.Generation))
		}
	}
	return plans, nil
}

// noteReapedCrash attributes a reaped session to its role and records a
// crash in the role's health. If the team or role has vanished (e.g.,
// workspace delete cascade in progress), the crash is untracked — the
// reconciler won't try to recreate those sessions anyway.
//
// charged tracks which roles this tick has already charged, so a tick
// that finds k panes of one role gone records ONE crash rather than k.
// RoleHealth is per-role state, so charging it per lost replica scaled a
// single event by the replica count: three replicas taken down together
// by a tmux server dying, a foreign daemon reclaiming the marvel-* prefix,
// or a host reboot moved the role from restart count 0 to 3 and from a
// 30s backoff to a 4m one, and a role with max_restarts=3 spent its whole
// budget so the next loss froze it permanently. Marvel cannot tell an
// external kill from an application exit at this point — both present as
// a pane ID tmux no longer lists, and a harness exiting from the last
// pane collapses its tmux session exactly as a kill does — so the fix is
// cause-agnostic: bound the blast radius of one event instead of guessing
// at its cause. Flapping still escalates, because flapping repeats across
// ticks. See aae-orc-4bz2.
// reapCharge accumulates one role's crash accounting across a single tick's
// reap loop, so the tick can emit ONE accounting event per role rather than
// one per lost replica (or none, as when the accounting was log-only). See
// emitReapAccounting and aae-orc-m8n0.
type reapCharge struct {
	workspace, team, role string
	charges               int       // reaps that actually charged (0 or 1: only the first non-saturated reap charges)
	suppressed            int       // reaps NOT charged — folded into the one charge, or refused because the role was already saturated
	saturated             bool      // the charge attempt hit max_restarts (noteCrashAndBackoff == false)
	restartCount          int       // RestartCount after the charge
	backoffUntil          time.Time // BackoffUntil after the charge
	maxRestarts           int
}

func (c *Controller) noteReapedCrash(r session.ReapedSession, charged map[string]*reapCharge) {
	t, err := c.store.GetTeam(r.Workspace + "/" + r.Team)
	if err != nil {
		return
	}
	// A retiring seat was leaving: its exit is no crash, so it charges
	// nothing and freezes nothing. Its retirement records how it ended.
	if isRetiring(&t, r.Key) {
		return
	}
	var role *api.Role
	for i := range t.Roles {
		if t.Roles[i].Name == r.Role {
			role = &t.Roles[i]
			break
		}
	}
	if role == nil {
		return
	}
	// ADR-010 Amendment 1: a scheduled role's crash is a failed run, which
	// the run record and the firing record settle (retries, on_failure).
	// The restart policy never charges or freezes it.
	if role.Schedule != nil {
		return
	}
	roleKey := r.Workspace + "/" + r.Team + "/" + r.Role
	if role.RestartPolicy == api.RestartNever {
		// The health path's never contract applies to the reap path
		// too: a vacated pane under never goes terminal instead of
		// being replaced after a backoff window. ReapDead already
		// emitted session.crashed with the cause; session.failed here
		// records the verdict.
		c.freezeRole(r.Workspace, r.Team, r.Role)
		_ = c.store.UpdateSession(r.Key, func(live *api.Session) error {
			live.State = api.SessionFailed
			return nil
		})
		log.Printf("reap: session %s crashed (restart_policy=never), role %s frozen",
			r.Key, roleKey)
		events.Emit(c.Events, events.Event{
			Kind:      events.KindSessionFailed,
			Severity:  events.SeverityWarning,
			Workspace: r.Workspace,
			Team:      r.Team,
			Role:      r.Role,
			Session:   r.Key,
			Message:   "restart_policy=never, pane gone; role frozen",
		})
		return
	}
	if acc, ok := charged[roleKey]; ok {
		acc.suppressed++
		log.Printf("reap: session %s crashed with the rest of role %s in one tick; already charged",
			r.Key, roleKey)
		return
	}
	acc := &reapCharge{workspace: r.Workspace, team: r.Team, role: r.Role, maxRestarts: role.MaxRestarts}
	charged[roleKey] = acc
	if c.noteCrashAndBackoff(r.Workspace, r.Team, r.Role, role.MaxRestarts) {
		rh := c.roleHealth[roleKey]
		acc.charges = 1
		acc.restartCount = rh.RestartCount
		acc.backoffUntil = rh.BackoffUntil
		log.Printf("reap: session %s crashed (role %s restart #%d, next backoff=%s)",
			r.Key, roleKey, rh.RestartCount, time.Until(rh.BackoffUntil))
	} else {
		// Saturated: this reap charged nothing (RestartCount unchanged). It
		// still counts as a non-charged reap so charges+suppressed equals the
		// tick's total reaps for the role.
		acc.saturated = true
		acc.suppressed = 1
		acc.restartCount = c.roleHealth[roleKey].RestartCount
		log.Printf("reap: session %s crashed but role %s already at max_restarts=%d",
			r.Key, roleKey, role.MaxRestarts)
	}
}

// emitReapAccounting brings the reap path to event parity with the health
// path: after a tick's reap loop has folded a role's lost replicas into one
// charge, it emits a single accounting event per charged role so the charge,
// the suppression count, and the resulting backoff are visible on
// `marvel events` instead of inferable only from the daemon log (and from
// the absence of any event at all). No new event kind — it reuses the health
// path's KindCrashLoopBackoff / KindRoleSaturated. See aae-orc-m8n0.
func (c *Controller) emitReapAccounting(charged map[string]*reapCharge) {
	for _, acc := range charged {
		if acc.saturated {
			events.Emit(c.Events, events.Event{
				Kind:      events.KindRoleSaturated,
				Severity:  events.SeverityWarning,
				Workspace: acc.workspace,
				Team:      acc.team,
				Role:      acc.role,
				Message:   fmt.Sprintf("max_restarts=%d reached (charged %d, suppressed %d)", acc.maxRestarts, acc.charges, acc.suppressed),
			})
			continue
		}
		events.Emit(c.Events, events.Event{
			Kind:      events.KindCrashLoopBackoff,
			Severity:  events.SeverityWarning,
			Workspace: acc.workspace,
			Team:      acc.team,
			Role:      acc.role,
			Message: fmt.Sprintf("charged %d, suppressed %d; restart #%d, backoff until %s",
				acc.charges, acc.suppressed, acc.restartCount, acc.backoffUntil.Format(time.RFC3339)),
		})
	}
}

// saturationFreezeUntil is the sentinel BackoffUntil used to freeze a
// saturated role. Chosen far enough in the future that arithmetic on it
// cannot overflow or wrap within the lifetime of a daemon process.
var saturationFreezeUntil = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// noteCrashAndBackoff records a crash on the role: increments the restart
// counter and extends the backoff window. Returns false (and does not
// bump RestartCount) once the role has saturated MaxRestarts — in that
// case it freezes BackoffUntil to the far future so reconcileRole's
// backoff gate permanently refuses to spawn replacements. Shared by the
// health path (via restartSession) and the reap path (via
// noteReapedCrash) so both converge on the same RoleHealth state. See
// ArcavenAE/marvel#11.
func (c *Controller) noteCrashAndBackoff(workspace, team, role string, maxRestarts int) bool {
	roleKey := workspace + "/" + team + "/" + role
	rh := c.getRoleHealth(roleKey)
	// Any charge — from the health path or the reap path, both of which land
	// here — ends the role's healthy streak, so success-based decay starts
	// over the next time it recovers. See decayHealthyRoles (aae-orc-fv3h).
	rh.HealthySince = time.Time{}
	if maxRestarts > 0 && rh.RestartCount >= maxRestarts {
		rh.BackoffUntil = saturationFreezeUntil
		c.persistRoleHealth(roleKey, rh)
		return false
	}
	now := c.nowUTC()
	rh.RestartCount++
	rh.LastRestartAt = now
	nextBackoff := backoff.Restart.Wait(rh.RestartCount + 1)
	rh.BackoffUntil = now.Add(nextBackoff)
	c.persistRoleHealth(roleKey, rh)
	return true
}

// freezeRole permanently blocks replacement spawns for a role by setting
// its BackoffUntil to the saturation sentinel. This is how
// restart_policy=never goes terminal: the first failure stops the role,
// so the reconciler must not repair the replica count with a fresh
// session every tick. The failed row and its pane stay visible for
// post-mortem. Recovery is the same as MaxRestarts saturation: delete
// the team and re-apply (ClearRoleHealthForTeam resets the freeze).
// See ArcavenAE/marvel#107, aae-orc-pyre.
func (c *Controller) freezeRole(workspace, team, role string) {
	roleKey := workspace + "/" + team + "/" + role
	rh := c.getRoleHealth(roleKey)
	rh.BackoffUntil = saturationFreezeUntil
	c.persistRoleHealth(roleKey, rh)
}

func (c *Controller) reconcileTeam(t *api.Team) {
	// Retirements move on first, a shift in progress included, so a seat being
	// removed is killed on time whatever else the team is doing
	// (docs/design/work-prune.md section 6).
	c.resumeRetireDirs(t)
	c.advanceRetirements(t, c.nowUTC())

	// A hibernate or a wake in progress moves on beside the retirements, a shift
	// included: the sign-off asks seats for handoffs and ends the ones that wrote.
	c.advanceHibernate(t, c.nowUTC())

	// Drain sessions whose role no longer exists in the manifest before
	// anything else. Manifest.Apply replaces live.Roles wholesale, so a
	// role removed from a re-applied manifest leaves its sessions running:
	// the loops below iterate only current roles, so orphans are never
	// counted, scaled down, or deleted and survive restarts via bolt.
	// See aae-orc-69i2.
	c.reconcileOrphanedSessions(t)
	c.expireFinishedRows(t)

	// Drop a recorded admission condition this process never refused, before
	// any role is reconciled. See reconcileAdmissionState.
	c.reconcileAdmissionState(t)

	// Evaluate automatic shift triggers before the shift-in-progress check:
	// it initiates a shift on the store when a role's shift policy fires (or
	// asks a seat for its handoff, for max age), and returns without acting if one is already running, so it never
	// interrupts an in-flight shift. A shift it initiates this tick is driven
	// by reconcileShift on the next tick, the same one-tick handoff the
	// operator path takes (handleShift initiates, the next reconcile drives).
	c.evaluateShiftTriggers(t)

	// Read the refused-credential records the director shims left (marvel#1730).
	c.evaluateBusRefusals(t)

	// A standing per-seat replacement moves one step, beside everything else:
	// it is never part of t.Shift, and no shift runs while one stands
	// (docs/design/per-seat-replace.md D1, D5).
	c.advanceReplacements(t)

	c.noteHeldRoles(t)

	// Tell each seat whose view moved, on the handoff timing, during a shift too.
	c.deliverViewNotices(t)

	c.reportCheckRefusals(t)

	if t.Shift.Phase != api.ShiftNone {
		c.reconcileShift(t)
		return
	}
	for i := range t.Roles {
		c.reconcileRole(t, &t.Roles[i])
	}
	if t.Pruning != nil {
		c.finishPrune(t)
	}
}

// reconcileOrphanedSessions deletes every unfinished session whose role is
// absent from the team's current role set (a finished row is kept for
// expireFinishedRows), drained one per orphaned role with an
// operator-visible role.removed event (the per-session deletes also emit
// the manager's own session.deleted events). Crash-loop health state for a
// removed role is forgotten so a later re-add starts clean, mirroring the
// cascade-clear rationale in ClearRoleHealthForTeam. Caller holds c.mu.
// See aae-orc-69i2.
func (c *Controller) reconcileOrphanedSessions(t *api.Team) {
	known := make(map[string]struct{}, len(t.Roles))
	for i := range t.Roles {
		known[t.Roles[i].Name] = struct{}{}
	}
	now := c.nowUTC()
	dropped := map[string]bool{}
	for _, sess := range c.store.ListSessionsByTeam(t.Workspace, t.Name) {
		if _, ok := known[sess.Role]; ok {
			continue
		}
		// A session made by marvel run carries no generation. It belongs to
		// the operator, not to the manifest, so a role the manifest does not
		// declare is no reason to drain it.
		if sess.Generation == 0 || isRetiring(t, sess.Key()) {
			continue
		}
		// A finished row stays as a record until it ages out. It is marked
		// once, which is also what finishes the role on this pass.
		if finishedRow(sess) {
			if !sess.RoleRemoved && c.setRoleRemoved(sess.Key()) {
				dropped[sess.Role] = true
			}
			continue
		}
		// The role's handoff declaration went with the apply, so its seat is
		// asked with the plain grace (the step 4 ruling, Q5).
		if c.roleDrained == nil {
			c.roleDrained = make(map[string]int)
		}
		c.roleDrained[t.Workspace+"/"+t.Name+"/"+sess.Role]++
		c.retireSession(t, nil, sess, now)
		dropped[sess.Role] = true
	}
	// The role's health, holds and role.removed wait until its last seat has
	// gone; a seat still retiring holds the role.
	for role := range dropped {
		c.finishRoleRemoval(t, role)
	}
}

// reconcileRole repairs a role at the team's current generation, subject to the
// team's convergence posture. Outside a shift this is the only generation in
// play; reconcileShift calls reconcileRoleAt directly, so the posture gate here
// governs steady-state convergence only and never interferes with a rotation
// (a shifting team is alive by definition, so it would not be withheld anyway).
//
// The gate is the fix for aae-orc-cxdf: a team that holds at the start line
// with no live presence does NOT spawn toward desired — the cold, from-nothing
// convergence that spent real tokens against a stale bolt. Every other outcome
// proceeds untouched: steady state, scale-down, a crash-loop hold, an admission
// hold, and — the load-bearing exception (question-convergence-posture) — a
// spawn for a team that has live replicas, so steady-state maintenance and the
// crash-loop restart of a still-alive fleet are never suppressed. `marvel
// converge` flips the posture and lets the cold spawn proceed.
func (c *Controller) reconcileRole(t *api.Team, role *api.Role) {
	plan := c.planRole(t, role, t.Generation)
	if plan.Action == RoleSpawn && c.roleWithheld(t, role.Name) {
		return
	}
	c.applyRolePlan(t, role, plan)
}

// postureWithholds reports whether the team's convergence posture withholds a
// COLD spawn this tick: the team holds at the start line AND has no live
// session anywhere in it. The zero-live check is what keeps hold from ever
// suppressing steady-state maintenance — a team with even one live replica is
// being maintained, not cold-started, so its top-ups and crash-loop restarts
// proceed regardless of posture. A team the operator converged is PostureConverge
// and is never withheld. Caller holds c.mu.
func (c *Controller) postureWithholds(t *api.Team) bool {
	if t.Posture() != api.PostureHold {
		return false
	}
	return api.CountAlive(c.store.ListSessionsByTeam(t.Workspace, t.Name)) == 0
}

// roleWithheld reports whether a role is kept from cold spawn, firing and slots
// this tick: the team's posture withholds it (postureWithholds), or a resume on
// boot left the role out and no operator posture write has cleared the list
// (docs/design/resume-on-boot.md section 2.5, RB9). Caller holds c.mu.
func (c *Controller) roleWithheld(t *api.Team, role string) bool {
	return slices.Contains(t.BootWithheld, role) || c.postureWithholds(t)
}

// shiftRepairGeneration returns the generation a mid-shift repair of role
// should carry. Roles the shift has already carried over belong to the new
// generation; every other role still belongs to the old one, because the
// team generation is aspirational until the shift completes and an abort
// may hand it back. Tagging every repair with the new generation is what
// left a rolled-back team holding sessions of a generation it no longer
// claims, undrainable because the abort deletes only the shifting role's.
// See aae-orc-d0pt, finding-010 defect 2.
func shiftRepairGeneration(t *api.Team, role string) int64 {
	shifted := t.Shift.RoleIndex
	if shifted > len(t.Shift.Roles) {
		shifted = len(t.Shift.Roles)
	}
	for _, r := range t.Shift.Roles[:shifted] {
		if r == role {
			return t.Generation
		}
	}
	return t.Shift.OldGeneration
}

// reconcileRoleAt repairs a role at a given generation by computing its
// convergence plan and enacting it. The split is the point of this function:
// planRole decides (pure — no spawns, no store writes, no events) and
// applyRolePlan acts, so reconcileRoleAt == applyRolePlan(planRole(...)). It is
// the keystone for the convergence-posture arc — the dry-run surface
// (aae-orc-nrk1) computes the plan and prints it, the hold posture
// (aae-orc-rwiw) computes the plan and declines to apply it, and the startup
// report is the plan at boot. See planRole for the decision, applyRolePlan for
// the effects, and PlanConvergence for the read-only entry point.
func (c *Controller) reconcileRoleAt(t *api.Team, role *api.Role, generation int64) {
	c.applyRolePlan(t, role, c.planRole(t, role, generation))
}

// RoleAction is the convergence verb planRole chose for a role this tick. It
// summarizes the RolePlan for a reader — a dry-run print, a startup report;
// the payload fields (Spawn, Delete, Hold) carry the detail.
type RoleAction string

const (
	// RoleSteady means the alive replica count already matches desired —
	// nothing to do.
	RoleSteady RoleAction = "steady"
	// RoleSpawn means the plan creates Spawn new sessions. On a partial
	// admission grant, Action is RoleSpawn with Spawn < Desired-Actual and Hold
	// set to HoldAdmission — so a reader must consult Hold even when the action
	// is a spawn.
	RoleSpawn RoleAction = "spawn"
	// RoleScaleDown means the plan deletes the sessions in Delete.
	RoleScaleDown RoleAction = "scale_down"
	// RoleHold means actual is below desired but nothing is spawned this tick —
	// withheld by crash-loop backoff or a full admission refusal. Hold names
	// which.
	RoleHold RoleAction = "hold"
)

// HoldReason names why a would-be spawn is withheld, in whole or in part. It is
// set whenever the plan spawns fewer sessions than (Desired-Actual): on a full
// hold (Action==RoleHold) and on a partial admission grant (Action==RoleSpawn
// with Spawn < Desired-Actual).
type HoldReason string

const (
	// HoldNone means nothing is withheld.
	HoldNone HoldReason = ""
	// HoldBackoff means the role is inside its crash-loop backoff window (or
	// frozen at MaxRestarts / restart_policy=never saturation).
	HoldBackoff HoldReason = "crash_loop_backoff"
	// HoldAdmission means a team budget refused some or all of the spawn.
	HoldAdmission HoldReason = "admission"
	// HoldBus means the cluster's managed bus is not ready: down, restarting
	// under backoff, or not yet started. Spawning would hand a session a
	// NATS_URL nothing answers on.
	HoldBus HoldReason = "bus_unavailable"
	// HoldExposure means the role writes a function its slot has read, or the
	// record of what the slot has read could not be consulted (marvel#945).
	HoldExposure HoldReason = "exposure"
	// HoldScheduleRefused means the role is a stored scheduled role that is
	// refused now, so it never launches (aae-orc-iyun3 part c).
	HoldScheduleRefused HoldReason = "schedule_refused"
	// HoldUnknownKeys means the stored role carries keys this release does not
	// know.
	HoldUnknownKeys HoldReason = "unknown_keys"
	// HoldSchedule means the role is on a schedule and its firing record
	// allows no spawn now: no firing is due yet, the firing settled, a
	// retry is backing off, or on_failure froze the schedule. Without it a
	// failed run would be refilled at once, under a restart policy that
	// does not apply to a scheduled role (ADR-010 Amendment 1).
	HoldSchedule HoldReason = "schedule"
	// HoldHibernated means the team's hibernate mark covers the role: nothing
	// spawns for it, top-ups and crash-loop restarts included, until a wake
	// (docs/design/fleet-hibernate.md sections 4 and 6).
	HoldHibernated HoldReason = "hibernated"
)

// RolePlan is the convergence decision for one role at one generation: what the
// reconciler would change, computed without changing anything. planRole
// produces it (pure — it reads state but mutates none), and applyRolePlan
// enacts exactly it. Exposing the decision as an inspectable value is the
// keystone for the convergence-posture arc (question-convergence-posture,
// aae-orc-nf0w): the dry-run surface prints it, the hold posture computes it
// and declines to apply, and the startup report is the plan at boot.
type RolePlan struct {
	Workspace  string `json:"Workspace"`
	Team       string `json:"Team"`
	Role       string `json:"Role"`
	Generation int64  `json:"Generation"`
	// Desired is the role's declared replica count.
	Desired int `json:"Desired"`
	// Actual is the number of the role's sessions that count as alive now.
	Actual int `json:"Actual"`
	// Action is the convergence verb — a summary of the fields below.
	Action RoleAction `json:"Action"`
	// Spawn is how many new sessions applyRolePlan would create. Zero unless
	// Action is RoleSpawn.
	Spawn int `json:"Spawn"`
	// Delete is the exact set of sessions applyRolePlan would remove, in the
	// order it removes them (newest first). Non-empty only when Action is
	// RoleScaleDown.
	Delete []api.Session `json:"Delete"`
	// Hold names why the plan spawns fewer than Desired-Actual sessions, when
	// it does; HoldNone otherwise.
	Hold HoldReason `json:"Hold"`
	// HoldDetail is the human-readable reason behind Hold, for a dry-run or
	// startup report. It is plan metadata only — never emitted as an event, so
	// it changes no reconcile behavior.
	HoldDetail string `json:"HoldDetail"`
	// Firing is the schedule firing a spawn is stamped with; empty for a
	// role with no schedule.
	Firing string `json:"Firing"`

	// admission is the admission bookkeeping applyRolePlan must perform — clear
	// a stale hold, or latch and announce a refusal. Computed purely here,
	// enacted only in apply. Unexported: it is apply plumbing, not part of the
	// inspectable decision.
	admission admissionIntent
	// bus is the bus-gate intent: hold, clear, or leave the latch alone.
	bus busIntent
	// exposure is the exposure-gate intent, the same shape.
	exposure exposureIntent
}

// admissionOp is the admission bookkeeping applyRolePlan performs for a role.
type admissionOp int

const (
	// admissionNoop leaves the role's admission latch untouched — the gate was
	// not reached this tick, so a role cooling down in backoff keeps whatever
	// hold it had.
	admissionNoop admissionOp = iota
	// admissionClear drops any standing hold: the gate was satisfied or never
	// applied this tick.
	admissionClear
	// admissionLatch records a standing refusal and announces it once.
	admissionLatch
)

// admissionIntent carries what applyRolePlan needs to enact the admission
// bookkeeping planRole decided, without re-running the check.
type admissionIntent struct {
	op     admissionOp
	key    string // verdict key to latch (admissionLatch)
	reason string // human reason for the event and AdmissionState (admissionLatch)
}

// planRole computes the convergence decision for a role at a generation without
// enacting it: no session is spawned or deleted, no store record is written, no
// event is emitted, and the admission-latch and RoleHealth maps are read but
// never mutated. Every effect the decision implies is recorded on the returned
// RolePlan for applyRolePlan to enact.
//
// Counting uses all generations — generation scoping is only for shift logic
// (shiftLaunch/shiftDrain), so non-shifting roles aren't disrupted when one
// role shifts and the team generation advances. Caller holds c.mu.
func (c *Controller) planRole(t *api.Team, role *api.Role, generation int64) RolePlan {
	// A retiring seat is not counted as actual, and is never chosen to shed
	// twice (section 6.1).
	current := withoutRetiring(t, c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name))
	// A standing replacement holds one slot for its predecessor and successor
	// together, and neither row is a delete candidate (D3).
	current, paired := collapseReplacements(t, role.Name, current)
	desired := t.DesiredReplicas(role)
	// Replica accounting, not process liveness: a completed headless run
	// holds its slot (ADR-010). Every other CountAlive caller in the tree
	// is asking the liveness question and must keep using CountAlive.
	actual := api.CountReplicaSlots(current) + paired
	var sched api.ScheduleStatus
	if role.Schedule != nil {
		// ADR-010 Amendment 1: for a scheduled role only sessions of the
		// current firing occupy a slot.
		sched, _ = c.store.GetScheduleStatus(t.Workspace + "/" + t.Name + "/" + role.Name)
		actual = api.CountFiringSlots(current, sched.Firing)
	}

	plan := RolePlan{
		Firing:     sched.Firing,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Generation: generation,
		Desired:    desired,
		Actual:     actual,
		Action:     RoleSteady,
	}
	// A negative count can only be a stored row from a daemon that predates
	// the scale check (marvel#365), and one above api.MaxScaleReplicas from a
	// daemon that predates the upper bound; the daemon reports either at
	// startup. Both plan nothing: shedding against a negative once indexed past
	// the session list and panicked, deleting every session of the role would
	// act on a value nobody meant, and converging on a count that large would
	// spawn without limit.
	if desired < 0 || desired > api.MaxScaleReplicas {
		return plan
	}

	// An admission hold describes a refusal that is still happening. Drop it as
	// soon as the gate below is not reached at all — the role is satisfied, the
	// budget was removed from the manifest, or a shift took over — so
	// applyRolePlan fires admission.cleared and Team.Admission stops naming a
	// condition that has passed. This is the old top-of-function clear; a role
	// that instead reaches the admission gate below overrides it there.
	if actual >= desired || !t.Budget.Declared() || t.Shift.Phase != api.ShiftNone {
		plan.admission = admissionIntent{op: admissionClear}
	}
	// An exposure hold, like an admission hold, describes a refusal still
	// happening: a satisfied role is not refused, so its latch drops.
	if actual >= desired {
		plan.exposure = exposureClear
	}

	switch {
	case actual < desired && len(role.UnknownKeys) > 0:
		plan.Action = RoleHold
		plan.Hold = HoldUnknownKeys
		plan.HoldDetail = role.Held
		return plan
	case actual < desired && role.Held != "":
		// A stored scheduled role that apply would refuse now never launches,
		// a due firing included. Live seats are not touched (aae-orc-iyun3 c).
		plan.Action = RoleHold
		plan.Hold = HoldScheduleRefused
		plan.HoldDetail = role.Held
		return plan
	case actual < desired && role.Schedule != nil && c.holdForFiring(sched, &plan):
		return plan
	case actual < desired:
		// The hibernate mark runs before every other gate and is stronger than
		// the convergence hold: the hold stops only a cold start, but a seat a
		// hibernate just ended must not be topped up or restarted, or its
		// drain would read as a crash and the team would refill (design
		// section 4, step 5).
		if blocked, why := c.hibernateBlocks(t, role); blocked {
			plan.Action = RoleHold
			plan.Hold = HoldHibernated
			plan.HoldDetail = why
			return plan
		}
		// The exposure gate runs before every other: a role that writes a
		// function its slot has read must not start, whatever else holds or
		// admits it, and the record it reads survives the row deletes that a
		// restart, a crash respawn and a shift drain make (marvel#945). A hold,
		// not a crash: nothing is charged to the role.
		if held, reason := c.exposureVerdict(t, role); held {
			plan.Action = RoleHold
			plan.Hold = HoldExposure
			plan.HoldDetail = reason
			plan.exposure = exposureHold
			return plan
		}
		plan.exposure = exposureClear

		// The bus gate comes next: a broker outage is not the role's fault,
		// so it neither charges a crash nor reaches admission. The hold is
		// recorded on the plan; applyRolePlan latches and announces it.
		if c.BusGate != nil {
			if ready, reason := c.BusGate(); !ready {
				plan.Action = RoleHold
				plan.Hold = HoldBus
				plan.HoldDetail = reason
				plan.bus = busHold
				return plan
			}
			plan.bus = busClear
		}

		// Respect crash-loop backoff. If the role is cooling down from a recent
		// restart, spawn nothing until the backoff window elapses; without this
		// the reconciler would immediately recreate a session we just deleted
		// and defeat the whole backoff. Reap-path saturation (MaxRestarts) is
		// honored here too: noteCrashAndBackoff freezes BackoffUntil to the far
		// future on saturation, so this same gate withholds respawns once a role
		// has exhausted its budget. Read-only — the hold is recorded on the
		// plan, not enacted. See ArcavenAE/marvel#11.
		roleKey := t.Workspace + "/" + t.Name + "/" + role.Name
		if rh, ok := c.roleHealth[roleKey]; ok && c.nowUTC().Before(rh.BackoffUntil) {
			plan.Action = RoleHold
			plan.Hold = HoldBackoff
			// A MaxRestarts / restart_policy=never freeze parks BackoffUntil at
			// the year-9999 sentinel; render it as a freeze rather than a finite
			// window so a dry-run reader is not told a permanent hold expires in
			// 9999. HoldDetail is plan metadata only — never emitted — so this
			// distinction changes no reconcile behavior.
			if rh.BackoffUntil.Equal(saturationFreezeUntil) {
				plan.HoldDetail = fmt.Sprintf("frozen at max_restarts (restart #%d)", rh.RestartCount)
			} else {
				plan.HoldDetail = fmt.Sprintf("crash-loop backoff until %s", rh.BackoffUntil.Format(time.RFC3339))
			}
			return plan
		}

		// Admission backstop against a team-declared budget (aae-orc-qiay,
		// resource-matrix enforcement locus 2). The primary refusal point is the
		// operator's verb, where nothing has been committed yet; this catches
		// the state a manifest declaration cannot see, chiefly a declared count
		// that is itself over the ceiling after an out-of-band write or two
		// racing scale calls.
		//
		// Session-count only: the token clause is monotonic within a daemon
		// lifetime, so gating repair on it would make an over-budget team
		// permanently unrepairable (R2). Evaluated AFTER the backoff gate so a
		// cooling role records no admission bookkeeping (backoff is the older,
		// stronger condition). Skipped entirely while a shift is in progress, so
		// a launching generation's transient double count cannot refuse a
		// non-shifting role's legitimate repair (R5).
		if t.Budget.Declared() && t.Shift.Phase == api.ShiftNone {
			v := c.admissionVerdict(t, role, desired-actual)
			if v.Refused() {
				reason := v.Reason(admission.TriggerReconcile)
				plan.admission = admissionIntent{op: admissionLatch, key: v.Key(), reason: reason}
				plan.Hold = HoldAdmission
				plan.HoldDetail = reason
				if v.Granted <= 0 {
					plan.Action = RoleHold
					return plan
				}
				// Partial grant: spawn what was granted; the hold names the rest.
				plan.Spawn = v.Granted
				plan.Action = RoleSpawn
				return plan
			}
			// Fully granted — the gate is satisfied, so any standing hold clears.
			plan.admission = admissionIntent{op: admissionClear}
			plan.Spawn = v.Granted
			plan.Action = RoleSpawn
			return plan
		}

		// No budget (or mid-shift): converge the whole deficit.
		plan.Spawn = desired - actual
		plan.Action = RoleSpawn
		return plan

	case actual > desired && heldForKeys(role) && t.Pruning == nil:
		// A held role starts nothing, so an excess seat of it is kept. A
		// prune that was asked for goes on.
		return plan

	case actual > desired:
		// Shed the excess, oldest first, so the newest sessions survive.
		// current comes from ranging over the store's session map, whose
		// order Go randomizes, so it must be ordered before anything is
		// chosen from it. Taking current[len-1-i] unordered deleted an
		// arbitrary session: after a role shift that left two seats on a
		// one-replica role, the new seat lost about half the time
		// (ArcavenAE/marvel#348).
		// A standing replacement's slot is in actual, but neither of its rows
		// is a candidate. Shed no more than the slots the other rows hold, or
		// the pair's slot is taken out of a row that holds none, such as a
		// newer failed one (marvel#1853).
		excess := actual - desired
		if paired > 0 {
			excess = min(excess, api.CountReplicaSlots(current))
		}
		if excess == 0 {
			return plan
		}
		sortNewestFirst(current)
		plan.Delete = make([]api.Session, 0, excess)
		// Bounded by the list as well as the count: actual counts replica
		// slots, which can differ from len(current).
		for i := 0; i < excess && i < len(current); i++ {
			plan.Delete = append(plan.Delete, current[len(current)-1-i])
		}
		plan.Action = RoleScaleDown
		return plan
	}

	return plan
}

// applyRolePlan enacts a RolePlan: the admission bookkeeping planRole decided,
// then the spawns or the deletes. This is the only side-effecting half of the
// per-role reconcile decision — the dry-run surface and the hold posture reach
// the same RolePlan and stop short of calling this.
//
// role must be the same role plan.Role names: apply reads role.Runtime for new
// sessions and role.Name via nextIndex (which must see live store state to pick
// a non-colliding index, so it is deliberately not precomputed on the plan).
// reconcileRoleAt builds the plan from this same role, keeping them coupled.
// Caller holds c.mu.
func (c *Controller) applyRolePlan(t *api.Team, role *api.Role, plan RolePlan) {
	switch plan.bus {
	case busNoop:
	case busClear:
		c.clearBusHold(t, plan.Role)
	case busHold:
		c.latchBusHold(t, plan.Role, plan.HoldDetail)
	}

	switch plan.exposure {
	case exposureNoop:
	case exposureClear:
		c.clearExposureHold(t, plan.Role)
	case exposureHold:
		c.latchExposureHold(t, plan.Role, plan.HoldDetail)
	}

	switch plan.admission.op {
	case admissionNoop:
		// Gate not reached this tick (e.g. a role cooling down in backoff);
		// leave the role's admission latch as it stands.
	case admissionClear:
		c.clearAdmissionHold(t, plan.Role)
	case admissionLatch:
		c.latchAdmissionHold(t, plan.Role, plan.admission.key, plan.admission.reason)
	}

	if c.sessMgr != nil && (plan.Action == RoleSteady || plan.Action == RoleScaleDown) {
		// Steady or scaling down: the role wants no spawn, so nothing is being
		// refused. A hold (bus gate, backoff, admission, schedule) spawns nothing
		// this tick too, but the role still wants a replica; clearing there would
		// let a flapping gate reset the refusal's start time and re-emit it.
		// A restart still waiting for its new seat keeps its refusal and its
		// library verdict.
		if !c.awaitsRestart(t, role) {
			c.sessMgr.ClearPlacementRefusal(t.Workspace, t.Name, plan.Role)
		}
		if role.Replicas == 0 {
			c.releaseLibraryHold(t.Workspace, t.Name, plan.Role)
		}
		c.dropCrashPending(t, plan.Role, plan.Generation)
	}

	if plan.Spawn > 0 {
		// Crash markers from the reap path have done their observability job by
		// now (operators saw them during the backoff window). The fresh session
		// is the new truth — clear stale Crashed markers for this role, in the
		// same order as the old reconcileRoleAt (clear, then create), so
		// nextIndex computes against live sessions only and `marvel get
		// sessions` doesn't carry the ghost forward.
		// The keys of the seats it clears are the replacements' predecessors:
		// read them first, and keep them until a created seat takes them, since
		// a spawn this tick may be deferred, refused or capped.
		crashedSeats := c.pendingCrashPredecessors(t, plan.Role, plan.Generation)
		c.sessMgr.ClearCrashedForRole(t.Workspace, t.Name, plan.Role)
		// The same goes for a scheduled role's earlier firings: their
		// finished rows are in the run history, so they go when the next
		// firing's run starts. A live one (concurrency allow) stays.
		if plan.Firing != "" {
			for _, s := range c.store.ListSessionsByTeamRole(t.Workspace, t.Name, plan.Role) {
				if s.Firing != plan.Firing && !s.State.CountsAsAlive() {
					if err := c.sessMgr.Delete(s.Key()); err != nil {
						log.Printf("reconcile: drop finished run %s: %v", s.Key(), err)
					}
				}
			}
		}
		// A wake starts each seat as a successor of the seat it replaces, with
		// MARVEL_PREDECESSOR naming it, as a shift does (design section 6).
		// A crash repair does the same with the seats it cleared, for the
		// replacements a wake does not name.
		preds := c.wakePredecessors(t, plan.Role)
		for _, k := range crashedSeats {
			if !slices.Contains(preds, k) {
				preds = append(preds, k)
			}
		}
		for i := 0; i < plan.Spawn; i++ {
			name := fmt.Sprintf("%s-%s-g%d-%d", t.Name, plan.Role, plan.Generation, c.nextIndex(t, role, plan.Generation))
			sess := &api.Session{
				Name:       name,
				Workspace:  t.Workspace,
				Team:       t.Name,
				Role:       plan.Role,
				Generation: plan.Generation,
				Runtime:    role.Runtime,
				Definition: role.Definition,
				WorkDir:    c.placement(t, role),
				Task:       role.Task,
				Firing:     plan.Firing,
			}
			if i < len(preds) {
				sess.Predecessor = preds[i]
			}
			// A seat that names no predecessor has no mail it is owed, so
			// director starts it at the head. A scheduled run is not asked:
			// each firing is a run, not a seat joining its team (MS1).
			if sess.Predecessor == "" && plan.Firing == "" {
				sess.DirectorStart = api.DirectorStartHead
			}
			// A seat whose views are still building waits for a later tick: the
			// build runs in the background, never under this lock.
			if !c.sessMgr.PrepareViews(sess, role) {
				break
			}
			// A refused placement is reported, at a low rate, by the manager.
			err := c.spawnSeat(sess)
			if err == nil && sess.Predecessor != "" {
				c.crashPredecessorTaken(t, plan.Role, plan.Generation, sess.Predecessor)
			}
			// Only a refusal that never clears by itself is recorded as a failed
			// run: a missing directory or a busy harness home can clear on the
			// next pass, and recording it would spend a retry or freeze a
			// schedule that used to skip and try again.
			if err != nil && errors.Is(err, session.ErrEnvPlaceholderRefused) && role.Schedule != nil && plan.Firing != "" {
				c.recordRefusedFiring(t, role, sess, err)
			}
			if err != nil && !errors.Is(err, session.ErrPlacementRefused) && !errors.Is(err, session.ErrExposureRefused) && !errors.Is(err, session.ErrSettingsFileRefused) {
				log.Printf("reconcile: create session %s: %v", name, err)
			}
		}
	}

	now := c.nowUTC()
	for _, sess := range plan.Delete {
		c.retireSession(t, role, sess, now)
	}
}

// PlanConvergence returns the steady-state convergence plan for every team not
// mid-shift — the sessions the next reconcile tick would spawn or scale down,
// computed without enacting anything. It is the read-only companion to
// ReconcileOnce's role loop and the inspection seam the dry-run surface
// (aae-orc-nrk1), the hold posture (aae-orc-rwiw), and the startup report build
// on. It takes c.mu and must NOT be called by a caller already holding it (the
// mutex is not reentrant).
//
// Two fidelity limits a consumer must account for; both are properties of this
// aggregate view, not of any single RolePlan, and neither affects the live
// reconciler (which never calls this):
//
//   - Budgeted multi-role teams are evaluated per role against CURRENT live
//     state, because no plan is applied between roles here. A real tick applies
//     each role before planning the next (that is why admissionVerdict recounts
//     per role), so when several roles share one MaxSessions the summed Spawn
//     across the returned plans can exceed the headroom a real sequence of ticks
//     would grant. A consumer that needs a budget-accurate multi-role preview
//     must simulate sequential application itself.
//   - A team mid-shift contributes nothing. reconcileTeam defers such a team to
//     reconcileShift, which reconciles roles at shift-aware generations; that
//     path is out of scope for this steady-state view, so a dry-run built on it
//     under-reports repairs that happen during a rotation.
func (c *Controller) PlanConvergence() []RolePlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	teams := c.store.ListTeams()
	var plans []RolePlan
	for i := range teams {
		t := &teams[i]
		if t.Shift.Phase != api.ShiftNone {
			continue
		}
		for j := range t.Roles {
			plans = append(plans, c.planRole(t, &t.Roles[j], t.Generation))
		}
	}
	return plans
}

// evaluateHealth checks heartbeat staleness for all sessions and applies
// restart policies when failure thresholds are exceeded.
//
// Per orc finding-032, all mutation to session health state is routed
// through the Store via UpdateSession. The closure body holds the write
// lock, so the mutation is atomic relative to daemon reads and other
// writers. The outer loop works off value snapshots — safe to iterate
// while the closure mutates the live copy.
func (c *Controller) evaluateHealth() {
	now := time.Now().UTC()
	sessions := c.store.ListSessions()

	// Build a lookup cache: workspace/team → team (value snapshot).
	teamCache := make(map[string]api.Team)
	for _, t := range c.store.ListTeams() {
		teamCache[t.Key()] = t
	}

	// Per-role health observed this tick, for success-based RestartCount decay
	// (aae-orc-fv3h). Collected across the whole session loop and applied once
	// after it, so a role with any unhealthy replica breaks its streak
	// regardless of the order its replicas are visited.
	obs := make(map[string]roleObs)

	// The bus gate is read at most once per tick, and only if a bus role is
	// visited (aae-orc-pzv0n). A broker outage stops every bus-role seat's
	// beat at once, which is the broker's fault and not the role's, so while
	// the gate reports down a bus role is neither charged nor restarted. The
	// spawn path holds respawns for the same outage in planRole.
	var (
		gateRead    bool
		gateReady   = true
		gateReason  string
		gateChecked = func() (bool, string) {
			if !gateRead {
				gateRead = true
				if c.BusGate != nil {
					gateReady, gateReason = c.BusGate()
				}
			}
			return gateReady, gateReason
		}
	)

	// One write set per tick: each session's update changes memory at once and
	// the file is written once, at the end, for the records that changed
	// (marvel#1214). A persist error then comes back once, from Flush, not per
	// session; memory is updated either way.
	ws := c.store.NewWriteSet()
	defer func() {
		if err := ws.Flush(); err != nil {
			log.Printf("warning: health tick: %v", err)
		}
	}()

	// Every running session's tick goes into its activity ring, before any
	// early return below, so the ring counts every evaluation.
	ringed := make(map[string]bool, len(sessions))
	defer func() { c.refreshTeamLoad(now) }()
	defer func() { c.dropRingsExcept(ringed) }()

	for _, sess := range sessions {
		if sess.State != api.SessionRunning {
			continue
		}
		c.recordTick(sess.Key(), now, api.WorkAt(&sess))
		ringed[sess.Key()] = true

		// A seat with no team in the cache is not evaluated, and a retiring
		// seat is not restarted: its retirement records how it ended (the
		// step 4 ruling, Q12).
		if !healthVisits(teamCache, &sess) {
			continue
		}
		t := teamCache[sess.Workspace+"/"+sess.Team]

		var role *api.Role
		for i := range t.Roles {
			if t.Roles[i].Name == sess.Role {
				role = &t.Roles[i]
				break
			}
		}

		var (
			reachedThreshold   bool
			shouldApplyRestart bool
			staleFor           time.Duration
			heldForBus         string
		)
		var updated api.Session

		err := ws.UpdateSession(sess.Key(), func(live *api.Session) error {
			// Activity is an orthogonal, restart-neutral axis computed from
			// the same snapshot. It is set first and read by no branch
			// below, so it rides out on every early return with whatever
			// HealthState that branch decides — the two axes never touch.
			live.ActivityState = evaluateActivity(live, role, now)
			if role == nil || role.HealthCheck == nil {
				live.HealthState = api.HealthUnknown
				updated = *live
				return nil
			}
			if role.HealthCheck.Type != api.HealthCheckHeartbeat && role.HealthCheck.Type != api.HealthCheckBus {
				// process-alive is handled by ReapDead, which marks a lost
				// pane unhealthy. Here the pane exists and no check ran
				// beyond that, so the session is alive, not healthy.
				live.HealthState = api.HealthAlive
				live.FailureCount = 0
				updated = *live
				return nil
			}

			// A bus role is not charged while the broker gate reports down:
			// FailureCount stays where it was and the seat reads unknown, so
			// no restart policy runs for the outage (aae-orc-pzv0n).
			if role.HealthCheck.Type == api.HealthCheckBus && c.BusGate != nil {
				if ready, reason := gateChecked(); !ready {
					heldForBus = reason
					live.HealthState = api.HealthUnknown
					updated = *live
					return nil
				}
			}

			// Staleness check. A bus role reads LastBusBeat, the shim's own
			// liveness, in place of LastHeartbeat, which the statusline feed
			// moves. So a seat whose statusline is live and whose bus is dead
			// goes unhealthy (finding-166).
			live.LastHealthCheck = now
			prev := live.FailureCount
			last := live.LastHeartbeat
			if role.HealthCheck.Type == api.HealthCheckBus {
				last = live.LastBusBeat
			}

			if last.IsZero() {
				// Grace period: allow timeout from creation for first beat.
				if live.AgeAt(now) < role.HealthCheck.Timeout {
					live.HealthState = api.HealthUnknown
					updated = *live
					return nil
				}
				staleFor = live.AgeAt(now)
				live.FailureCount++
			} else if now.Sub(last) > role.HealthCheck.Timeout {
				staleFor = now.Sub(last)
				live.FailureCount++
			} else {
				live.FailureCount = 0
				live.HealthState = api.HealthHealthy
				updated = *live
				return nil
			}

			if live.FailureCount >= role.HealthCheck.FailureThreshold {
				// The tick that reaches the threshold emits, so the event marks
				// the restart policy's trigger. A seat already unhealthy below
				// the threshold would otherwise never emit (aae-orc-6zmvw).
				if prev < role.HealthCheck.FailureThreshold || live.HealthState != api.HealthUnhealthy {
					reachedThreshold = true
				}
				live.HealthState = api.HealthUnhealthy
				shouldApplyRestart = true
			} else {
				live.HealthState = api.HealthUnhealthy
			}
			updated = *live
			return nil
		})
		if err != nil {
			// Session disappeared between snapshot and update — fine,
			// another tick will handle whatever's next.
			continue
		}

		if role != nil && role.HealthCheck != nil && role.HealthCheck.Type == api.HealthCheckBus && c.BusGate != nil {
			if heldForBus != "" {
				c.latchBusHold(&t, role.Name, heldForBus)
			} else if ready, _ := gateChecked(); ready {
				c.clearBusHold(&t, role.Name)
			}
		}

		// Record this session's health against its role for decay. Unknown
		// (no healthcheck, or inside the first-heartbeat grace period) counts
		// as neither: a role marvel cannot assert is healthy does not decay.
		// Alive counts as healthy here, as it did before it had its own name:
		// a process-alive role that stops crashing still decays.
		key := updated.Workspace + "/" + updated.Team + "/" + updated.Role
		switch updated.HealthState {
		case api.HealthHealthy, api.HealthAlive:
			o := obs[key]
			o.healthy = true
			obs[key] = o
		case api.HealthUnhealthy:
			o := obs[key]
			o.unhealthy = true
			obs[key] = o
		}

		if reachedThreshold {
			events.Emit(c.Events, events.Event{
				Kind:      events.KindHealthCheckFailed,
				Severity:  events.SeverityWarning,
				Workspace: updated.Workspace,
				Team:      updated.Team,
				Role:      updated.Role,
				Session:   updated.Key(),
				Message:   healthFailureMessage(role.HealthCheck.Type, staleFor, updated.FailureCount, role.HealthCheck.FailureThreshold),
			})
		}
		// ADR-010 Amendment 1: the restart policy does not apply to a
		// scheduled role; a stuck run ends at its deadline (S-4).
		if shouldApplyRestart && role.Schedule == nil {
			c.applyRestartPolicy(&updated, &t, role)
		}
	}

	c.decayHealthyRoles(obs, c.nowUTC())
}

// healthFailureMessage is the KindHealthCheckFailed text. A heartbeat role keeps
// the text it always had. A bus role names its cause, so an operator reading the
// ring sees that the director shim lost the bus and not that the statusline
// went quiet.
func healthFailureMessage(typ api.HealthCheckType, staleFor time.Duration, failures, threshold int) string {
	if typ == api.HealthCheckBus {
		return fmt.Sprintf("no bus beat from the director shim for %s (%d/%d failures)",
			staleFor.Round(time.Second), failures, threshold)
	}
	return fmt.Sprintf("heartbeat stale %d/%d failures", failures, threshold)
}

// evaluateActivity is the restart-neutral staleness advisory (aae-orc-9box).
// It is a pure function of the session snapshot, its role, and the clock: it
// returns an ActivityState and NOTHING else — it never touches FailureCount,
// HealthState, or any restart trigger, and no caller routes its result into
// the restart path. That structural separation is the "a stalled session is
// never restarted" guarantee.
//
// It answers "has marvel recently seen this harness do work?" without parsing
// harness output for meaning. The signal is api.WorkAt: the time the session's
// reading last changed (SessionContext.ReadingChangedAt), or ContextAt where the
// producer never wrote that stamp. ContextAt is the "measured" sentinel both of
// marvel's activity producers stamp, the usage accountant on each token-bearing
// stream sample (headless) and the cooperative heartbeat RPC (interactive
// statusline/codex feeds and the simulator), but a heartbeat repeats it every
// beat, so a seat that only beats reads stalled once the window passes (marvel#801).
// No stream scraping is added here.
//
// Two false-positive guards are the reason this is careful rather than a bare
// timeout:
//
//   - Opt-in per role. ActivityTimeout == 0 disables the signal entirely, so a
//     role whose workload has long legitimate quiet stretches (a long model
//     call, a multi-minute tool execution) is never flagged unless its
//     operator sets a window sized to that workload.
//   - Channel-gated for the never-observed case. A working interactive session
//     with no cooperative context feed and no heartbeat healthcheck produces
//     nothing marvel observes, so a zero ContextAt on such a session means
//     "marvel cannot see it", not "it is idle" — it stays Unknown. Only a
//     session with a declared activity channel (activityObservable) is a
//     candidate for "stalled from birth", and only past the startup grace.
//
// Once ContextAt is non-zero marvel has demonstrably observed this session,
// so staleness is assessable regardless of declared channel: this is the
// expired-credentials / hung-harness case (worked, then went silent, even if
// the statusline keeps beating).
//
// One accepted transient: a headless session's stream-sourced ContextAt is
// not persisted (UpdateSessionContext does not persist), so a session adopted
// across a daemon restart reads ContextAt zero until its next sample. If its
// role opted in and its (persisted) CreatedAt is older than the window, it can
// read Stalled for the gap between restart and that next sample. The verdict
// is advisory, self-corrects on the next sample, and is bounded by the window;
// the alternative — never seeing the real defect — is worse.
func evaluateActivity(s *api.Session, role *api.Role, now time.Time) api.ActivityState {
	if role == nil || role.ActivityTimeout <= 0 {
		return api.ActivityUnknown
	}
	if !s.ContextAt.IsZero() {
		// The one quiet test, shared with the rate and ACTIVE%; the zero
		// ContextAt path below keeps its own rules.
		if api.Quiet(s, role.ActivityTimeout, now) {
			return api.ActivityStalled
		}
		return api.ActivityActive
	}
	// Never observed. Without a declared activity channel marvel cannot tell
	// a dead-at-login session from a healthy one it simply cannot see, so it
	// stays silent — the residual only an adapter Ready/Blocked verdict
	// (option 2, deferred) could close.
	if !activityObservable(s, role) {
		return api.ActivityUnknown
	}
	// Startup grace, measured from creation and sized to the same window, so
	// a session that has not yet had time to emit its first signal is not
	// flagged. Mirrors the first-heartbeat grace in evaluateHealth.
	if s.AgeAt(now) > role.ActivityTimeout {
		return api.ActivityStalled
	}
	return api.ActivityUnknown
}

// activityObservable reports whether marvel has an activity channel it can
// observe for this session — i.e. whether a working session is EXPECTED to
// produce a signal marvel already collects. It gates only the never-observed
// (ContextAt zero) branch of evaluateActivity, where a false positive would
// otherwise flag a healthy-but-unobservable interactive session.
//
//   - Headless sessions redirect their structured output to the usage
//     accountant, which stamps ContextAt on every token-bearing sample.
//   - An interactive session with runtime.context_feed = "statusline"
//     forwards its context figures over the heartbeat RPC, which stamps
//     ContextAt.
//   - A role with a heartbeat healthcheck expects cooperative heartbeats,
//     which stamp ContextAt.
//
// An interactive session with none of these produces nothing marvel sees, so
// it is not a candidate for the never-observed stalled verdict.
func activityObservable(s *api.Session, role *api.Role) bool {
	if s.Runtime.Mode == api.RuntimeModeHeadless {
		return true
	}
	if s.Runtime.ContextFeed == api.ContextFeedStatusline {
		return true
	}
	if role != nil && role.HealthCheck != nil && role.HealthCheck.Type == api.HealthCheckHeartbeat {
		return true
	}
	return false
}

// roleObs is the health a role showed across one evaluateHealth tick: whether
// any RUNNING replica read healthy and whether any read unhealthy. It is
// populated only from SessionRunning sessions classified this tick, so a
// declared replica with no running session (not yet spawned, drained, or gone
// without a crash) contributes nothing, and a session that read HealthUnknown
// (no healthcheck, or inside the first-heartbeat grace) contributes nothing
// either. Both fields can be true for a multi-replica role mid-wobble.
type roleObs struct {
	healthy   bool
	unhealthy bool
}

// decayHealthyRoles advances success-based RestartCount decay (aae-orc-fv3h).
// A role observed continuously healthy — at least one healthy running replica
// and no unhealthy one — for restartCountDecayWindow has its RestartCount reset
// to zero and its backoff cleared, so a long-lived role that crashed a few
// times long ago does not carry a lifetime-sized backoff into its next crash.
//
// It ranges only over roles with an observation this tick (see roleObs), so two
// boundaries are consciously accepted:
//
//   - The streak breaks only on an unhealthy RUNNING replica. A replica that is
//     down but not crashing (scaled away, pending spawn) leaves no observation
//     and does not break the streak; a replica that is down BECAUSE it crashed
//     already reset the streak at charge time (noteCrashAndBackoff), so this is
//     not a hole through which a crash-looper decays.
//   - A tick with no classified observation for a role (all its sessions
//     HealthUnknown, or none running) neither advances nor resets the streak —
//     the role is simply not visited, and its HealthySince stands. The window
//     is therefore wall-clock, not consecutive-healthy-ticks; a role cannot ride
//     an Unknown gap to a full window while actually failing, because a real
//     crash-looper re-crashes within backoff.Restart.Max (5m) < the window (10m)
//     and each crash resets the streak.
//
// A saturation or restart_policy=never freeze is deliberately never auto-thawed:
// that is a terminal verdict cleared only by the operator (reset-health) or a
// team delete, and auto-thawing it would re-introduce the uncapped-respawn leak
// the freeze exists to stop. Caller holds c.mu.
func (c *Controller) decayHealthyRoles(obs map[string]roleObs, now time.Time) {
	for key, o := range obs {
		rh, ok := c.roleHealth[key]
		if !ok || rh.RestartCount == 0 {
			// Nothing accumulated to decay.
			continue
		}
		if rh.BackoffUntil.Equal(saturationFreezeUntil) {
			// Frozen: operator-cleared only.
			continue
		}
		if o.unhealthy || !o.healthy {
			// A flap (or no healthy replica) breaks the streak; start over.
			rh.HealthySince = time.Time{}
			continue
		}
		if rh.HealthySince.IsZero() {
			rh.HealthySince = now
			continue
		}
		if now.Sub(rh.HealthySince) >= restartCountDecayWindow {
			log.Printf("health: role %s ran healthy for %s, decaying restart count %d→0",
				key, restartCountDecayWindow, rh.RestartCount)
			rh.RestartCount = 0
			rh.BackoffUntil = time.Time{}
			rh.HealthySince = time.Time{}
			c.persistRoleHealth(key, rh)
		}
	}
}

func (c *Controller) applyRestartPolicy(sess *api.Session, t *api.Team, role *api.Role) {
	switch role.RestartPolicy {
	case api.RestartNever:
		_ = c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
			live.State = api.SessionFailed
			return nil
		})
		sess.State = api.SessionFailed
		// never means the role stops. Without the freeze, SessionFailed
		// drops out of CountsAsAlive and the reconciler replaces the
		// session every tick, uncapped and with no backoff — one live
		// pane leaked per cycle (marvel#107, aae-orc-pyre).
		c.freezeRole(t.Workspace, t.Name, role.Name)
		log.Printf("health: session %s failed (restart_policy=never, failures=%d), role frozen",
			sess.Key(), sess.FailureCount)
		events.Emit(c.Events, events.Event{
			Kind:      events.KindSessionFailed,
			Severity:  events.SeverityWarning,
			Workspace: t.Workspace,
			Team:      t.Name,
			Role:      role.Name,
			Session:   sess.Key(),
			Message:   fmt.Sprintf("restart_policy=never, failures=%d", sess.FailureCount),
		})
	case api.RestartOnFailure:
		if sess.State == api.SessionFailed {
			c.restartSession(sess, t, role)
		} else if restartsByReplacement(role) {
			// Marked failed it would lose its health checks while its new seat
			// may still not start, so it is restarted from here.
			c.restartSession(sess, t, role)
		} else {
			// Marking it failed would end its health checks, and it gets no
			// restart.
			_ = c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
				live.State = api.SessionFailed
				return nil
			})
			sess.State = api.SessionFailed
		}
	default: // RestartAlways
		c.restartSession(sess, t, role)
	}
}

// restartSession decides whether to restart an unhealthy session now,
// hold it in crash-loop backoff, or mark it permanently failed. State
// is tracked on the Controller's roleHealth map (keyed by workspace/
// team/role) so the restart count and backoff window survive the
// Delete+Recreate round-trip that a restart implies.
//
// Policy summary:
//   - First restart is immediate (k8s-style).
//   - Subsequent restarts wait the exponential backoff window.
//   - If role.MaxRestarts > 0 and we've hit it, the session moves to
//     SessionFailed and stays there.
//
// Ref: ArcavenAE/marvel#11, aae-orc-xhk.
func (c *Controller) restartSession(sess *api.Session, t *api.Team, role *api.Role) {
	// A restart removes the session first, and such a role gets no new one.
	if cannotStartAgain(role) {
		return
	}
	roleKey := t.Workspace + "/" + t.Name + "/" + role.Name
	rh := c.getRoleHealth(roleKey)
	now := c.nowUTC()

	// Inside the backoff window: mark visible, keep the pane alive,
	// let the reconciler hold steady — do not create replacements
	// during backoff, and do not re-kill the session we're waiting on.
	// Checked before saturation so we don't clobber a CrashLoopBackOff
	// marker with Failed on the tick that hits MaxRestarts.
	if now.Before(rh.BackoffUntil) {
		// A definition seat stays running, so it is checked again and
		// restarted once the window has passed.
		if restartsByReplacement(role) {
			return
		}
		if sess.State != api.SessionCrashLoopBackOff {
			events.Emit(c.Events, events.Event{
				Kind:      events.KindCrashLoopBackoff,
				Severity:  events.SeverityWarning,
				Workspace: t.Workspace,
				Team:      t.Name,
				Role:      role.Name,
				Session:   sess.Key(),
				Message:   fmt.Sprintf("cooling down, backoff until %s", rh.BackoffUntil.Format(time.RFC3339)),
			})
		}
		_ = c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
			live.State = api.SessionCrashLoopBackOff
			return nil
		})
		sess.State = api.SessionCrashLoopBackOff
		return
	}

	saturated := role.MaxRestarts > 0 && rh.RestartCount >= role.MaxRestarts
	if restartsByReplacement(role) {
		if !saturated {
			c.replaceUnhealthy(sess, t, role)
			return
		}
		if c.leaveToHealthPair(sess, t) {
			return
		}
	}

	// Saturation check: noteCrashAndBackoff refuses to record a crash
	// once MaxRestarts is hit, so we treat a false return as permanent
	// failure and keep the session in the store. reconcileRole's
	// MaxRestarts gate then refuses to spawn a replacement.
	if !c.noteCrashAndBackoff(t.Workspace, t.Name, role.Name, role.MaxRestarts) {
		if sess.State != api.SessionFailed {
			log.Printf("health: session %s: role %s hit max_restarts=%d, not restarting",
				sess.Key(), roleKey, role.MaxRestarts)
			events.Emit(c.Events, events.Event{
				Kind:      events.KindRoleSaturated,
				Severity:  events.SeverityWarning,
				Workspace: t.Workspace,
				Team:      t.Name,
				Role:      role.Name,
				Session:   sess.Key(),
				Message:   fmt.Sprintf("max_restarts=%d reached", role.MaxRestarts),
			})
			events.Emit(c.Events, events.Event{
				Kind:      events.KindSessionFailed,
				Severity:  events.SeverityWarning,
				Workspace: t.Workspace,
				Team:      t.Name,
				Role:      role.Name,
				Session:   sess.Key(),
				Message:   fmt.Sprintf("max_restarts=%d reached, not restarting", role.MaxRestarts),
			})
		}
		_ = c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
			live.State = api.SessionFailed
			return nil
		})
		sess.State = api.SessionFailed
		return
	}

	log.Printf("health: restarting session %s (role %s restart #%d, next backoff=%s)",
		sess.Key(), roleKey, rh.RestartCount, time.Until(rh.BackoffUntil))
	events.Emit(c.Events, events.Event{
		Kind:      events.KindSessionRestarted,
		Severity:  events.SeverityWarning,
		Workspace: t.Workspace,
		Team:      t.Name,
		Role:      role.Name,
		Session:   sess.Key(),
		Message:   fmt.Sprintf("restart #%d, next backoff %s", rh.RestartCount, time.Until(rh.BackoffUntil)),
	})
	_ = c.store.UpdateSession(sess.Key(), func(live *api.Session) error {
		live.RestartCount++
		live.State = api.SessionFailed
		return nil
	})
	sess.RestartCount++
	sess.State = api.SessionFailed
	if err := c.sessMgr.Delete(sess.Key()); err != nil {
		log.Printf("health: delete session %s for restart: %v", sess.Key(), err)
	} else {
		// The row is gone, so the replacement cannot read its predecessor
		// from it: keep the key for the spawn loop (marvel#1402).
		c.keepRestartPredecessor(t, role.Name, sess.Generation, sess.Key())
	}
	// Reconciler sees actual<desired on its next pass but holds off on
	// recreating until BackoffUntil elapses (set by noteCrashAndBackoff
	// above).
}

// awaitsRestart says whether a definition role has a live seat that failed its
// health check and has not been replaced yet.
func (c *Controller) awaitsRestart(t *api.Team, role *api.Role) bool {
	if role.Definition == "" {
		return false
	}
	return slices.ContainsFunc(c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name), func(s api.Session) bool {
		return s.State == api.SessionRunning && s.HealthState == api.HealthUnhealthy
	})
}

// restartsByReplacement says whether a health restart of the role starts the new
// seat beside the old one: an interactive definition role. A headless or
// scheduled seat is a run, and restarts as a role with no definition does.
func restartsByReplacement(role *api.Role) bool {
	return role.Definition != "" && role.Schedule == nil && role.Runtime.Mode != api.RuntimeModeHeadless
}

// replaceUnhealthy restarts an unhealthy seat through a standing replacement,
// so the old seat stays until a new one is ready. What holds a spawn holds
// this too. One replacement stands per role, so a second unhealthy seat waits,
// and a seat already in a pair is left to it. Caller holds c.mu.
func (c *Controller) replaceUnhealthy(sess *api.Session, team *api.Team, role *api.Role) {
	// Read again: the health pass hands each seat its own copy of the team, and
	// an earlier seat of this pass may have started a replacement.
	t, err := c.store.GetTeam(team.Key())
	if err != nil {
		return
	}
	if t.Posture() == api.PostureHold || t.Pruning != nil || t.Shift.Phase != api.ShiftNone {
		return
	}
	if _, ok := replacementOf(&t, sess.Key()); ok || len(replacementsOfRole(&t, role.Name)) > 0 {
		return
	}
	// A surplus seat, scaled away, is shed, not replaced.
	if api.CountReplicaSlots(c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name)) > t.DesiredReplicas(role) {
		return
	}
	if blocked, _ := c.hibernateBlocks(&t, role); blocked {
		return
	}
	if held, _ := c.exposureVerdict(&t, role); held {
		return
	}
	if c.BusGate != nil {
		if ready, _ := c.BusGate(); !ready {
			return
		}
	}
	if err := c.startReplacement(&t, role, *sess, replaceCauseHealth, replaceReasonUnhealthy, nil); err != nil {
		log.Printf("health: restart of %s: %v", sess.Key(), err)
	}
}

// InitiateShift starts a shift operation for a team.
// If role is empty, all roles shift (supervisor last). If role is specified, only that role shifts.
func (c *Controller) InitiateShift(teamKey, role string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initiateShiftLocked(teamKey, role)
}

// initiateShiftLocked is InitiateShift's body without the lock, for callers
// that already hold c.mu. The operator RPC takes the lock via InitiateShift;
// the automatic trigger (evaluateShiftTriggers) runs inside the reconcile pass,
// which already holds it. Splitting the lock out is what lets the trigger fire
// a shift without the non-reentrant mu deadlocking.
func (c *Controller) initiateShiftLocked(teamKey, role string) error {
	return c.initiateShiftIfLocked(teamKey, role, nil)
}

// initiateShiftIfLocked is initiateShiftLocked with a last check, nil for
// none, run on the team inside the store update that starts the shift. It must
// not change the team.
func (c *Controller) initiateShiftIfLocked(teamKey, role string, check func(*api.Team) error) error {
	t, err := c.store.GetTeam(teamKey)
	if err != nil {
		return fmt.Errorf("get team %s: %w", teamKey, err)
	}

	if t.Shift.Phase != api.ShiftNone {
		return fmt.Errorf("team %s: shift already in progress (phase: %s)", teamKey, t.Shift.Phase)
	}
	// A shift drains every seat outside its generation, which names a standing
	// replacement's pair (D5).
	if why, ok := ReplacementRefusal(&t); ok {
		return fmt.Errorf("team %s: %s; a shift starts when it is done", teamKey, why)
	}
	// A shift ends running seats and starts none for a held role.
	for _, r := range t.Roles {
		if (role == "" || r.Name == role) && cannotStartAgain(&r) {
			return fmt.Errorf("team %s: role %s %s; it starts no shift", teamKey, r.Name, whyNotStarted(r))
		}
	}
	// A pruning team starts no shift, from marvel shift or a trigger, so no
	// drain can bypass the prune (docs/design/work-prune.md section 5).
	if t.Pruning != nil {
		return fmt.Errorf("team %s is being pruned; it starts no shift", teamKey)
	}

	// Build role list in shift order (supervisor last).
	var roles []string
	if role != "" {
		found := false
		for _, r := range t.Roles {
			if r.Name == role {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("team %s: role %s not found", teamKey, role)
		}
		roles = []string{role}
	} else {
		roles = shiftOrder(t.Roles)
	}
	// A shift launches its successors itself, outside planRole, so the hibernate
	// mark's spawn gate would not reach it: refuse while the mark covers any
	// role the shift would drain.
	for _, name := range roles {
		if t.Hibernate.Covers(name) {
			return fmt.Errorf("team %s: role %s is hibernated; run marvel wake before a shift", teamKey, name)
		}
	}

	// Admission, before any shift state is written. See admitShift for why
	// the gate is here and not in shiftLaunch.
	if t.Budget.Declared() {
		if v := c.admitShift(&t, roles); v.Refused() {
			reason := v.Reason(admission.TriggerShift)
			log.Printf("admission: %s shift refused: %s", teamKey, reason)
			events.Emit(c.Events, events.Event{
				Kind:      events.KindAdmissionRefused,
				Severity:  events.SeverityWarning,
				Workspace: t.Workspace,
				Team:      t.Name,
				Message:   reason,
			})
			return fmt.Errorf("team %s: %s", teamKey, reason)
		}
	}

	oldGen := t.Generation
	newGen := oldGen + 1
	phase := api.ShiftLaunching
	for _, r := range t.Roles {
		if r.Definition != "" && slices.Contains(roles, r.Name) {
			phase = api.ShiftChecking
		}
	}
	if err := c.store.UpdateTeam(teamKey, func(live *api.Team) error {
		// Re-check inside the lock — another caller could have started
		// a shift between our snapshot and this mutation.
		if live.Shift.Phase != api.ShiftNone {
			return fmt.Errorf("team %s: shift already in progress (phase: %s)", teamKey, live.Shift.Phase)
		}
		if check != nil {
			if err := check(live); err != nil {
				return err
			}
		}
		live.Generation = newGen
		live.Shift = api.ShiftState{
			Phase:         phase,
			OldGeneration: oldGen,
			RoleIndex:     0,
			Roles:         roles,
			StartedAt:     c.nowUTC(),
		}
		// A pending handoff request moves into the shift, for any shift that
		// covers its role (automatic or operator), so the successor of the
		// seat that was asked can be told when (design D5 item 4).
		for _, key := range slices.Sorted(maps.Keys(live.ShiftRequests)) {
			req := live.ShiftRequests[key]
			if !slices.Contains(roles, req.Role) {
				continue
			}
			if live.Shift.HandoffRequests == nil {
				live.Shift.HandoffRequests = make(map[string]api.ShiftRequest)
			}
			live.Shift.HandoffRequests[key] = req
			delete(live.ShiftRequests, key)
			c.handoffProbes.forget(req.Session)
			delete(c.missingEmitted, req.Session)
			delete(c.stuckEmitted, req.Session)
			delete(c.stuckAt, req.Session)
			delete(c.publishRecords, req.Session)
		}
		return nil
	}); err != nil {
		return err
	}

	log.Printf("shift: initiated for %s gen %d→%d roles=%v", teamKey, oldGen, newGen, roles)
	events.Emit(c.Events, events.Event{
		Kind:      events.KindShiftStarted,
		Workspace: t.Workspace,
		Team:      t.Name,
		Message:   fmt.Sprintf("gen %d→%d roles=%v", oldGen, newGen, roles),
	})
	return nil
}

// placement is where a new session of role runs: the role's workdir, else the
// team's, read from the applied team at spawn so a restart or a shift places the
// successor from the current declaration and not from the dead session's value
// (docs/design/session-working-directory.md, decisions 4 and 7). The team's
// workdir is the anchor snapshotted when it was applied, and the workspace's
// live root is deliberately not read here: it is one value per workspace, and
// reading it at spawn would move a team whenever another team's apply moved it.
// Empty places nothing, as before placement existed.
func (c *Controller) placement(t *api.Team, role *api.Role) string {
	return api.ResolveWorkDir("", t.WorkDir, role.WorkDir)
}

// shiftOrder returns role names with the supervisor-type roles last, so the
// team keeps its coordinator while the workers turn over. A role is
// supervisor-type when it declares global_role supervisor, or, as a fallback
// where global_role is unset, when it is named "supervisor"; "none" opts out,
// as config.ResolvedGlobalRole reads it. Roles of one kind keep their roster
// order.
func shiftOrder(roles []api.Role) []string {
	names := make([]string, 0, len(roles))
	last := make(map[string]bool, len(roles))
	for _, r := range roles {
		names = append(names, r.Name)
		last[r.Name] = api.IsSupervisorRole(r)
	}
	sort.SliceStable(names, func(i, j int) bool {
		return !last[names[i]] && last[names[j]]
	})
	return names
}

// evaluateShiftTriggers walks each role's shift conditions and acts on the
// first that holds, in list order (marvel#437, design D1 and D6). Caller holds
// c.mu. It never interrupts an in-flight shift and ignores roles with no
// policy.
//
// Context pressure is a REMAINDER, not a percentage: it holds when any live
// current-generation session has a resolved window and its occupancy has risen
// within the condition's headroom of that window. Firing on the level rather
// than on a post-compaction event is what lets the shift finish BEFORE the
// harness auto-compacts; the event would arrive one compaction too late. A
// session on an unresolved window (ContextLimit == 0: codex, or opencode with
// no context_window override) is skipped, because a remainder against no
// denominator is meaningless (orc finding-016). It shifts at once, as before.
//
// Max age holds when a running session is older than its bound and either
// quiet or past the hard threshold. It never shifts by itself: it asks the
// seat for a handoff, and the shift follows only an observed handoff. A role
// with a pending request is advanced instead of re-evaluated (shift_handoff.go).
//
// Shift initiations, from either path, count against the fleet-wide per-tick
// budget, and a team starts at most one shift per tick.
func (c *Controller) evaluateShiftTriggers(t *api.Team) {
	// A pruning team opens no handoff request either.
	if t.Shift.Phase != api.ShiftNone || t.Pruning != nil {
		return
	}
	now := c.nowUTC()
roles:
	for i := range t.Roles {
		role := &t.Roles[i]
		// A hibernating or hibernated role gets no shift trigger: the hibernate
		// request supersedes a max-age one, and nothing new opens beside it.
		if t.Hibernate.Covers(role.Name) {
			continue
		}
		// A held role starts nothing, so it is asked for no handoff either.
		if cannotStartAgain(role) {
			continue
		}
		conds := role.Shift.Conditions()
		// Each seat's request moves on by itself: a role may hold several
		// (docs/design/per-seat-replace.md D8).
		for _, key := range slices.Sorted(maps.Keys(t.ShiftRequests)) {
			req, ok := t.ShiftRequests[key]
			if !ok || req.Role != role.Name {
				continue
			}
			// A request no condition asked for (askedWithoutCondition) is kept
			// whatever conditions the policy declares, and advanced on a role
			// that declares no automatic trigger at all (marvel#1447).
			// With no shift block there is nothing to shift by, whoever asked.
			// A failover request stays: its advance marks the seat missing.
			blockGone := role.Shift == nil && req.Cause != api.HandoffCauseFailover
			if blockGone || (!askedWithoutCondition(req.Cause) && !hasCondition(conds, req.Cause)) {
				// The policy that asked no longer declares the cause.
				c.dropShiftRequest(t, key, holdReasonPolicyRemoved)
				continue
			}
			if c.advanceShiftRequest(t, role, req, now) {
				return // a role shift started, and a team starts one at a time
			}
		}
		// A role being asked ahead of a move takes no trigger: an automatic
		// request would replace the one seat asked, and a standing replacement
		// blocks the role's shift.
		if len(stepRequests(t, role.Name)) > 0 {
			continue
		}
		// No new automatic ask while a check refusal stands, since its shift
		// would leave the role out. A request already made moved on above.
		if role.Definition != "" && c.sessMgr.RefusalStands(c.successor(t, role)) {
			continue
		}
		for _, cond := range conds {
			switch cond.On {
			case api.ShiftTriggerContextPressure:
				sessKey, tokens, limit, ok := c.firstSessionOverRemainder(t, role, cond.HeadroomTokens)
				if !ok {
					continue
				}
				sess, err := c.store.GetSession(sessKey)
				if err != nil {
					continue
				}
				// Handoff-first (marvel#442, the operator's ruling of 2026-10-04):
				// no handoff is worse than autocompaction, so pressure asks and
				// never shifts by itself.
				// Tokens are measured even when the harness's percentage is in
				// doubt, so they arm the trigger, and the detail says so.
				doubt := ""
				if sess.ContextInDoubt {
					doubt = " (context percentage in doubt)"
				}
				c.requestHandoff(t, role, cond, sess, handoffAsk{
					notice: pressureNotice,
					origin: NoticeContextPressure,
					detail: fmt.Sprintf("session %s at %d/%d tokens, remainder %d <= headroom %d%s",
						sessKey, tokens, limit, limit-tokens, cond.HeadroomTokens, doubt),
				}, now)
				continue roles
			case api.ShiftTriggerMaxAge:
				sess, age, stage, ok := c.firstSessionOverAge(t, role, cond, now)
				if !ok {
					continue
				}
				c.requestHandoff(t, role, cond, sess, handoffAsk{
					notice: handoffNotice,
					origin: NoticeMaxAge,
					detail: fmt.Sprintf("session %s age %s >= %s, %s threshold",
						sess.Key(), age.Round(time.Second), cond.MaxAge, stage),
				}, now)
				continue roles
			}
		}
	}
}

// askedWithoutCondition reports whether a handoff request's cause is one no
// shift condition declares: an operator asked (manual), or a seat's refused bus
// credential was repaired (docs/design/bus-credential-reports.md). A policy
// cannot have removed such a cause.
func askedWithoutCondition(cause string) bool {
	return cause == api.HandoffCauseManual || cause == api.HandoffCauseBusRepaired || cause == api.HandoffCauseFailover
}

// shiftsRole reports whether a request's marker shifts the whole role rather
// than replacing the one seat asked: a manual role shift, or a repaired bus
// credential. A failover request's marker shifts nothing.
func shiftsRole(req api.ShiftRequest) bool {
	return !req.Replace && askedWithoutCondition(req.Cause) && req.Cause != api.HandoffCauseFailover
}

func hasCondition(conds []api.ShiftCondition, on string) bool {
	for _, c := range conds {
		if c.On == on {
			return true
		}
	}
	return false
}

// autoShift emits the auto-triggered event and initiates a role-scoped shift,
// reporting whether it started. A concurrent operator shift or a store race
// can refuse it; that is not fatal, and the next tick re-evaluates.
func (c *Controller) autoShift(t *api.Team, role *api.Role, sess, cause, msg string) bool {
	events.Emit(c.Events, events.Event{
		Kind:       events.KindShiftAutoTriggered,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Session:    sess,
		Generation: c.seatGeneration(t, sess),
		Cause:      shiftEventCause(cause),
		Reason:     "marker",
		Message:    msg,
	})
	if err := c.initiateShiftLocked(t.Key(), role.Name); err != nil {
		log.Printf("auto-shift: %s role %s not initiated: %v", t.Key(), role.Name, err)
		return false
	}
	c.autoShiftsThisTick++
	return true
}

// firstSessionOverRemainder returns the first live session of role, at any
// generation, whose resolved-window occupancy has crossed the headroom
// remainder, with its token count and window. A role's seats carry the
// generation of the last shift that covered the role, not the team's counter,
// so a team-generation filter hides them (marvel#451, #924). ok is false when
// none has (none over the remainder, or none on a resolved window with a fresh
// reading). A reading older than api.DefaultQuietWindow, the cluster's default
// quiet window, does not count.
func (c *Controller) firstSessionOverRemainder(t *api.Team, role *api.Role, headroom int) (sessionKey string, tokens, limit int, ok bool) {
	live := withoutRetiring(t, aliveSessions(c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name)))
	now := c.nowUTC()
	for i := range live {
		s := &live[i]
		// A seat with a request or in a replacement is never selected again (D7).
		if s.ContextLimit <= 0 || seatBusy(t, s.Key()) {
			continue
		}
		// A reading older than the bound, or never stamped, is not the
		// seat's occupancy now, so it cannot arm a shift.
		if s.ContextAt.IsZero() || now.Sub(s.ContextAt) > api.DefaultQuietWindow {
			continue
		}
		if s.ContextTokens > s.ContextLimit-headroom {
			return s.Key(), s.ContextTokens, s.ContextLimit, true
		}
	}
	return "", 0, 0, false
}

func (c *Controller) reconcileShift(t *api.Team) {
	// Checking comes before the timeout: a check has its own limits.
	if t.Shift.Phase == api.ShiftChecking {
		c.shiftCheck(t)
		return
	}
	// Shift timeout: bound how long a shift may run. A launch whose new
	// generation never reaches readiness would otherwise keep the team in
	// phase=launching forever, both generations running and scale refused
	// (ShiftState.StartedAt was written and read by nothing). On expiry we
	// abort the shift; see abortStuckShift for the rollback rationale.
	// See aae-orc-qkfl.
	// A held role is passed over first, keeping all its seats, so neither the
	// drain nor the timeout's rollback ends one.
	skipped := false
	for t.Shift.RoleIndex < len(t.Shift.Roles) && cannotStartAgain(roleOf(t, t.Shift.Roles[t.Shift.RoleIndex])) {
		_ = c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
			live.Shift.RoleIndex++
			live.Shift.Phase = api.ShiftLaunching
			return nil
		})
		t.Shift.RoleIndex++
		t.Shift.Phase = api.ShiftLaunching
		skipped = true
	}
	finished := skipped && t.Shift.RoleIndex >= len(t.Shift.Roles)
	if !finished && !t.Shift.StartedAt.IsZero() && c.nowUTC().Sub(t.Shift.StartedAt) > c.shiftTimeout() {
		c.abortStuckShift(t)
		return
	}

	if t.Shift.RoleIndex >= len(t.Shift.Roles) {
		// All roles shifted — complete.
		log.Printf("shift: complete for %s/%s", t.Workspace, t.Name)
		events.Emit(c.Events, events.Event{
			Kind:      events.KindShiftCompleted,
			Workspace: t.Workspace,
			Team:      t.Name,
			Message:   fmt.Sprintf("gen %d active", t.Generation),
		})
		_ = c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
			live.Shift = api.ShiftState{}
			return nil
		})
		t.Shift = api.ShiftState{}
		return
	}

	shiftingRoleName := t.Shift.Roles[t.Shift.RoleIndex]

	// Reconcile non-shifting roles normally, each at the generation it
	// actually belongs to. See shiftRepairGeneration.
	for i := range t.Roles {
		if t.Roles[i].Name != shiftingRoleName {
			c.reconcileRoleAt(t, &t.Roles[i], shiftRepairGeneration(t, t.Roles[i].Name))
		}
	}

	// Find the role being shifted.
	var role *api.Role
	for i := range t.Roles {
		if t.Roles[i].Name == shiftingRoleName {
			role = &t.Roles[i]
			break
		}
	}
	if role == nil {
		log.Printf("shift: role %s not found in team %s, skipping", shiftingRoleName, t.Key())
		_ = c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
			live.Shift.RoleIndex++
			return nil
		})
		t.Shift.RoleIndex++
		return
	}

	switch t.Shift.Phase {
	case api.ShiftLaunching:
		c.shiftLaunch(t, role)
	case api.ShiftDraining:
		c.shiftDrain(t, role)
	}
}

// abortStuckShift ends a shift that exceeded the timeout. Rolling the
// stuck generation back is the safer default than tearing down the
// working sessions: in the launching phase the new generation is the one
// that never came ready, so it is deleted and the known-good old
// generation is kept; in draining the sessions are left in place and
// normal reconciliation converges the replica counts. Either way the
// shift state is cleared, which resumes normal reconciliation and
// unblocks scale (the daemon refuses scale while a shift is in progress).
// An operator-visible warning names the phase and the state the abort
// left: the generation rolled back to, or the generation it stopped at
// and how far it got. Caller holds c.mu. See aae-orc-qkfl, aae-orc-d0pt.
func (c *Controller) abortStuckShift(t *api.Team) {
	var role string
	if t.Shift.RoleIndex < len(t.Shift.Roles) {
		role = t.Shift.Roles[t.Shift.RoleIndex]
	}
	// Rolling the counter back is only honest while nothing has drained.
	// At the first role's launch the pre-shift state is intact, so the
	// team goes back to the generation it came from. Once a drain has
	// happened the old generation's sessions are gone, and handing the
	// team back to it would name a generation that no longer exists; the
	// shift stops where it stands instead, and reconciliation converges
	// the roles that never got their turn. Generation is written in
	// exactly two places, InitiateShift and here; without this restore a
	// stuck shift leaked one permanently, and since the session key is
	// <team>-<role>-g<gen>-<index> the leak renamed every session the
	// team created afterwards. See aae-orc-d0pt, finding-010 defect 1.
	rollback := t.Shift.Phase == api.ShiftLaunching && t.Shift.RoleIndex == 0
	oldGen := t.Shift.OldGeneration
	elapsed := c.nowUTC().Sub(t.Shift.StartedAt)
	outcome := fmt.Sprintf("rolled back to gen %d", oldGen)
	if !rollback {
		outcome = fmt.Sprintf("stopped at gen %d with %d of %d roles shifted",
			t.Generation, t.Shift.RoleIndex, len(t.Shift.Roles))
	}
	log.Printf("shift: %s stuck in %s for %s (role %s), aborting, %s",
		t.Key(), t.Shift.Phase, elapsed, role, outcome)
	events.Emit(c.Events, events.Event{
		Kind:      events.KindShiftTimedOut,
		Severity:  events.SeverityWarning,
		Workspace: t.Workspace,
		Team:      t.Name,
		Role:      role,
		Message:   fmt.Sprintf("shift stuck in %s past %s, %s", t.Shift.Phase, c.shiftTimeout(), outcome),
	})
	if t.Shift.Phase == api.ShiftLaunching && role != "" {
		for _, sess := range c.store.ListSessionsByTeamRoleGeneration(t.Workspace, t.Name, role, t.Generation) {
			if err := c.sessMgr.Delete(sess.Key()); err != nil {
				log.Printf("shift: abort delete new-gen session %s: %v", sess.Key(), err)
			}
		}
	}
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		if rollback {
			live.Generation = oldGen
		}
		live.Shift = api.ShiftState{}
		return nil
	}); err != nil {
		log.Printf("shift: abort clear shift state for %s: %v", t.Key(), err)
	}
	if rollback {
		t.Generation = oldGen
	}
	t.Shift = api.ShiftState{}
}

func (c *Controller) shiftLaunch(t *api.Team, role *api.Role) {
	// Count only LIVE new-gen rows against the replica count, the same
	// predicate reconcileRoleAt uses. The store query stays all-states
	// (three of its five callers depend on that; see nextIndex, shiftDrain,
	// abortStuckShift), so the live filter belongs at this call site: a
	// Failed or Crashed successor must not satisfy the launch and suppress
	// the live replacement that should take its place. See aae-orc-6kgq.
	live := withoutRetiring(t, aliveSessions(c.store.ListSessionsByTeamRoleGeneration(t.Workspace, t.Name, role.Name, t.Generation)))
	desired := t.DesiredReplicas(role)
	// A scheduled role spawns only through its firing, in planRole, so a
	// shift launches nothing for it and passes straight to draining.
	if role.Schedule != nil {
		desired = 0
	}

	if len(live) < desired {
		// A writer whose slot has read its function launches no successor:
		// this path creates sessions itself and reconcile never plans the
		// shifting role, so the planner's gate does not reach it. The shift
		// stays in launching and says so once (marvel#945).
		if held, reason := c.exposureVerdict(t, role); held {
			c.latchExposureHold(t, role.Name, reason)
			return
		}
		c.clearExposureHold(t, role.Name)

		// The bus gate, as in planRole: a broker outage is not the role's
		// fault, so no successor is created while it lasts. The shift stays
		// in launching and says so once (aae-orc-pzv0n).
		if c.BusGate != nil {
			if ready, reason := c.BusGate(); !ready {
				c.latchBusHold(t, role.Name, reason)
				return
			}
			c.clearBusHold(t, role.Name)
		}

		// Each successor is paired with one of the seats shiftDrain will
		// retire, oldest first, the order it retires them in. Selected the
		// way shiftDrain selects them: outside this shift's generation, not
		// at OldGeneration (marvel#345).
		predecessors := aliveSessions(sessionsOutsideGeneration(
			c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name), t.Generation))
		sortNewestFirst(predecessors)
		// Create remaining new-gen sessions. nextIndex counts all states,
		// so a dead row keeps its index and the replacement gets a fresh,
		// non-colliding one.
		for i := len(live); i < desired; i++ {
			sess := c.successor(t, role)
			name := sess.Name
			if i < len(predecessors) {
				sess.Predecessor = predecessors[len(predecessors)-1-i].Key()
				if req, ok := t.Shift.HandoffRequests[sess.Predecessor]; ok {
					sess.HandoffRequestedAt = req.RequestedAt
				}
			}
			// The successor's views build in the background; the shift stays in
			// launching and tries again next tick.
			if !c.sessMgr.PrepareViews(sess, role) {
				return
			}
			if err := c.sessMgr.Create(sess); err != nil {
				var no *session.CheckRefusal
				// A stop of marvel leaves the role in: the shift asks again.
				if errors.As(err, &no) && !no.Stopped() {
					c.leaveOutRole(t, role)
					return
				}
				if !errors.Is(err, session.ErrPlacementRefused) && !errors.Is(err, session.ErrExposureRefused) && !errors.Is(err, session.ErrSettingsFileRefused) {
					log.Printf("shift: create session %s: %v", name, err)
				}
				return
			}
		}
	}

	// All new-gen sessions created — check readiness, then transition to
	// draining. Filter to live rows again so a leftover dead row neither
	// counts toward "launched" nor fails allReady and holds the shift in
	// launching forever.
	live = aliveSessions(c.store.ListSessionsByTeamRoleGeneration(t.Workspace, t.Name, role.Name, t.Generation))
	newGen := live
	if len(newGen) >= desired {
		if c.allReady(newGen, role) {
			log.Printf("shift: %s/%s role %s — %d new sessions ready, draining old gen %d",
				t.Workspace, t.Name, role.Name, len(newGen), t.Shift.OldGeneration)
			// Record the phase flip before announcing it. A failed update
			// leaves the team in launching, so allReady is consulted again
			// next tick, and an event emitted ahead of the write would then
			// be a readiness stamp for a transition that did not happen.
			// Emitting after the write keeps the ring's count of
			// KindShiftRoleReady equal to the number of transitions.
			if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
				live.Shift.Phase = api.ShiftDraining
				return nil
			}); err != nil {
				log.Printf("shift: %s advance role %s to draining: %v", t.Key(), role.Name, err)
				return
			}
			t.Shift.Phase = api.ShiftDraining
			events.Emit(c.Events, events.Event{
				Kind:       events.KindShiftRoleReady,
				Workspace:  t.Workspace,
				Team:       t.Name,
				Role:       role.Name,
				Generation: t.Generation,
				Message: fmt.Sprintf("gen %d ready, gate=%s, draining gen %d: %s",
					t.Generation, readinessGate(role), t.Shift.OldGeneration,
					strings.Join(sessionKeys(newGen), " ")),
			})
		} else {
			log.Printf("shift: %s/%s role %s — %d sessions launched, waiting for readiness",
				t.Workspace, t.Name, role.Name, len(newGen))
		}
	}
}

// readinessGate names the rule allReady applied, so a reader of the
// readiness event can tell a heartbeat-gated successor from one admitted on
// pane existence alone. The distinction matters for anything reasoning about
// shift latency: pane-Running fires within about 100 ms of spawn and says
// nothing about whether the harness inside can work yet.
func readinessGate(role *api.Role) string {
	if role.HealthCheck == nil {
		return "running"
	}
	return string(role.HealthCheck.Type)
}

// aliveSessions returns the subset of sessions the reconciler counts as
// alive (pending, running, crashloop-backoff), preserving order. It is the
// shift path's slice-shaped companion to api.CountAlive: shiftLaunch needs
// both the count and the filtered slice (to feed allReady), so it filters
// once here rather than counting and filtering separately.
func aliveSessions(sessions []api.Session) []api.Session {
	out := make([]api.Session, 0, len(sessions))
	for i := range sessions {
		if sessions[i].State.CountsAsAlive() {
			out = append(out, sessions[i])
		}
	}
	return out
}

// sessionKeys returns the session keys in order, for event messages.
func sessionKeys(sessions []api.Session) []string {
	keys := make([]string, 0, len(sessions))
	for i := range sessions {
		keys = append(keys, sessions[i].Key())
	}
	return keys
}

// allReady returns true if all sessions are ready to take over.
// For roles without a healthcheck, pane existence (Running state) is sufficient.
// For heartbeat-based checks, at least one heartbeat must have been received.
func (c *Controller) allReady(sessions []api.Session, role *api.Role) bool {
	if role.HealthCheck == nil {
		// No healthcheck — running state is sufficient.
		for _, s := range sessions {
			if s.State != api.SessionRunning {
				return false
			}
		}
		return true
	}
	for _, s := range sessions {
		if s.State != api.SessionRunning {
			return false
		}
		if role.HealthCheck.Type == api.HealthCheckHeartbeat && s.LastHeartbeat.IsZero() {
			return false
		}
		// A bus role is ready once the shim has reached the bus, which is
		// what its first bus beat says.
		if role.HealthCheck.Type == api.HealthCheckBus && s.LastBusBeat.IsZero() {
			return false
		}
	}
	return true
}

func (c *Controller) shiftDrain(t *api.Team, role *api.Role) {
	// Drain every seat the role has outside the generation this shift just
	// launched, not the team's previous generation. The counter is team-wide
	// but a role's seats carry the generation of the last shift that covered
	// that role, so after one --role shift the two disagree and a lookup at
	// OldGeneration finds nothing while the role's real old seat keeps
	// running (ArcavenAE/marvel#345).
	// A retiring seat leaves by its retirement, not by the drain.
	oldGen := withoutRetiring(t, sessionsOutsideGeneration(
		c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name), t.Generation))

	if len(oldGen) == 0 {
		// Old generation empty — advance to the next role. Drained tells a
		// completed drain from an advance through a role nothing was ever
		// moved for; both advance, but the empty-and-undrained case earns a
		// distinct event so it is not silently indistinguishable from a real
		// drain. See aae-orc-094e.
		if t.Shift.Drained[role.Name] > 0 {
			log.Printf("shift: %s/%s role %s — old gen drained (%d session(s))",
				t.Workspace, t.Name, role.Name, t.Shift.Drained[role.Name])
		} else {
			log.Printf("shift: %s/%s role %s — old gen empty, nothing drained; advancing",
				t.Workspace, t.Name, role.Name)
			events.Emit(c.Events, events.Event{
				Kind:       events.KindShiftDrainedEmpty,
				Severity:   events.SeverityWarning,
				Workspace:  t.Workspace,
				Team:       t.Name,
				Role:       role.Name,
				Generation: t.Shift.OldGeneration,
				Message:    fmt.Sprintf("role %s had no seats outside gen %d, nothing drained", role.Name, t.Generation),
			})
		}
		_ = c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
			live.Shift.RoleIndex++
			if live.Shift.RoleIndex < len(live.Shift.Roles) {
				live.Shift.Phase = api.ShiftLaunching
			}
			return nil
		})
		t.Shift.RoleIndex++
		if t.Shift.RoleIndex < len(t.Shift.Roles) {
			t.Shift.Phase = api.ShiftLaunching
		}
		return
	}

	// Rolling drain: delete one old seat per reconcile tick, oldest first, and
	// record the progress so the empty-generation branch above can tell a
	// finished drain from one that never moved anything.
	sortNewestFirst(oldGen)
	sess := oldGen[len(oldGen)-1]
	if err := c.sessMgr.Delete(sess.Key()); err != nil {
		log.Printf("shift: drain session %s: %v", sess.Key(), err)
		return
	}
	// Persist the drain progress through the store — the empty-generation
	// branch reads it from a fresh snapshot on a later tick, so mutating this
	// tick's discarded snapshot would be a dead write.
	_ = c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		if live.Shift.Drained == nil {
			live.Shift.Drained = make(map[string]int)
		}
		live.Shift.Drained[role.Name]++
		return nil
	})
}

// sessionsOutsideGeneration returns the sessions whose generation is not gen,
// in their input order.
func sessionsOutsideGeneration(sessions []api.Session, gen int64) []api.Session {
	out := make([]api.Session, 0, len(sessions))
	for i := range sessions {
		if sessions[i].Generation != gen {
			out = append(out, sessions[i])
		}
	}
	return out
}

// sortNewestFirst orders sessions by creation time, newest first, so a
// caller choosing which session survives gets the same answer every time.
// The store returns sessions in map order, which Go randomizes. Ties, and
// rows with no creation time, fall back to the higher generation and then
// the higher name, which keeps the order total.
func sortNewestFirst(sessions []api.Session) {
	sort.SliceStable(sessions, func(i, j int) bool {
		a, b := sessions[i], sessions[j]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		if a.Generation != b.Generation {
			return a.Generation > b.Generation
		}
		return a.Name > b.Name
	})
}

// nextIndex finds the next available index for a role's sessions within a
// generation, skipping the names standing replacements have reserved.
func (c *Controller) nextIndex(t *api.Team, role *api.Role, generation int64) int {
	current := c.store.ListSessionsByTeamRoleGeneration(t.Workspace, t.Name, role.Name, generation)
	prefix := fmt.Sprintf("%s-%s-g%d-", t.Name, role.Name, generation)
	max := -1
	for _, s := range current {
		var idx int
		if _, err := fmt.Sscanf(s.Name, prefix+"%d", &idx); err == nil {
			if idx > max {
				max = idx
			}
		}
	}
	// A standing replacement reserves its successor's name before the row
	// exists, and holds it while a gate or a refused create keeps the row from
	// being made. Counting rows alone would hand the name out again, to a second
	// replacement or to the plain spawn (docs/design/per-seat-replace.md D2).
	for _, e := range t.Replacements {
		var idx int
		if _, err := fmt.Sscanf(e.Successor, t.Workspace+"/"+prefix+"%d", &idx); err == nil && idx > max {
			max = idx
		}
	}
	return max + 1
}

// Run starts the reconciliation loop, reconciling every interval.
// Blocks until ctx is cancelled.
func (c *Controller) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	prev := c.nowUTC()

	// Reconcile immediately on start.
	c.ReconcileOnce()

	for {
		select {
		case <-ctx.Done():
			c.mu.Lock()
			c.closeHandoffDirsLocked()
			c.mu.Unlock()
			return
		case <-ticker.C:
			// A Go ticker drops the ticks that fall inside a long pass and
			// delivers one. The gap between successive receives, read through
			// the controller's clock, says how many were dropped; the value on
			// ticker.C is stale after a long pass.
			now := c.nowUTC()
			if n := int64(now.Sub(prev) / interval); n > 1 {
				c.Timing.Add(timing.CounterMissedTicks, uint64(n-1))
			}
			prev = now
			c.ReconcileOnce()
		}
	}
}

// IsShifting returns true if the team is currently shifting.
func (c *Controller) IsShifting(teamKey string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.store.GetTeam(teamKey)
	if err != nil {
		return false
	}
	return t.Shift.Phase != api.ShiftNone
}

// holdForFiring reports whether a scheduled role's firing record withholds
// a spawn, and if so writes the hold onto the plan.
func (c *Controller) holdForFiring(st api.ScheduleStatus, plan *RolePlan) bool {
	var detail string
	switch {
	case st.Frozen:
		detail = "frozen by on_failure; marvel reset-health clears it"
	case st.Firing == "" && st.NextDueAt.IsZero():
		detail = "scheduled; next due not computed yet"
	case st.Firing == "":
		detail = "scheduled; next due " + st.NextDueAt.Format(time.RFC3339)
	case st.Settled:
		detail = fmt.Sprintf("firing %s settled; next due %s", st.Firing, st.NextDueAt.Format(time.RFC3339))
	case c.nowUTC().Before(st.RetryAfter):
		detail = fmt.Sprintf("firing %s retry after %s", st.Firing, st.RetryAfter.Format(time.RFC3339))
	default:
		return false
	}
	plan.Action = RoleHold
	plan.Hold = HoldSchedule
	plan.HoldDetail = detail
	return true
}

// healthVisits reports whether the health tick evaluates a session and so
// writes its record through the update that carries its memory-only changes to
// the file: a running seat whose team is in the cache and is not retiring it.
func healthVisits(teamCache map[string]api.Team, sess *api.Session) bool {
	if sess.State != api.SessionRunning {
		return false
	}
	t, ok := teamCache[sess.Workspace+"/"+sess.Team]
	if !ok {
		return false
	}
	// Most teams retire no one; skip building the session key for them.
	return len(t.Retiring) == 0 || !isRetiring(&t, sess.Key())
}

// HealthVisits returns a test, over one snapshot of the teams, of whether the
// health tick evaluates a session. A caller that skips a record's write because
// it changed nothing may do so only for a session this says the health tick
// will write, since the health tick is what carries a record's memory-only
// changes (a context reading) to the file.
func (c *Controller) HealthVisits() func(*api.Session) bool {
	teamCache := make(map[string]api.Team)
	for _, t := range c.store.ListTeams() {
		teamCache[t.Key()] = t
	}
	return func(sess *api.Session) bool { return healthVisits(teamCache, sess) }
}

// recordRefusedFiring gives a firing whose spawn was refused the trace a run
// that started would have: a failed run row that carries the reason, the
// attempt settled the way a failed run settles it (retries, on_failure), and a
// schedule.skipped event that names the firing. A refused spawn creates no
// session, so without this the firing read as current with nothing run and the
// only word was a placement event the ring could roll over. on_failure = wait
// holds nothing: the next firing runs as declared.
func (c *Controller) recordRefusedFiring(t *api.Team, role *api.Role, sess *api.Session, cause error) {
	now := c.nowUTC()
	key := t.Workspace + "/" + t.Name + "/" + role.Name
	policy := *role.Schedule
	rec := api.RunRecord{
		Session:   sess.Key(),
		Firing:    sess.Firing,
		StartedAt: now,
		EndedAt:   now,
		Outcome:   api.RunFailed,
	}
	rec.SetResult("not started: " + cause.Error())
	var froze bool
	if _, err := c.store.UpdateScheduleStatus(key, func(st *api.ScheduleStatus) bool {
		if st.Firing != sess.Firing {
			return false
		}
		rec.DueAt, rec.CatchUp = st.FiringDueAt, st.FiringCatchUp
		st.AddRun(rec, policy.HistoryBound())
		froze = st.SettleRun(rec, policy, now)
		return true
	}); err != nil {
		log.Printf("warning: firing %s of %s: record refused run: %v", sess.Firing, key, err)
		return
	}
	if froze {
		events.Emit(c.Events, events.Event{
			Kind: events.KindScheduleFrozen, Severity: events.SeverityWarning,
			Workspace: t.Workspace, Team: t.Name, Role: role.Name,
			Message: fmt.Sprintf("firing %s was not started and its retries are used up; on_failure = freeze stops the schedule until reset-health", sess.Firing),
		})
	}
	events.Emit(c.Events, events.Event{
		Kind: events.KindScheduleSkipped, Severity: events.SeverityWarning,
		Workspace: t.Workspace, Team: t.Name, Role: role.Name,
		Message: fmt.Sprintf("firing %s not started: %v; recorded as a failed run", sess.Firing, cause),
	})
}

// heldForKeys says whether a role is held for stored keys this release does
// not know. marvel starts no session of such a role and ends none by itself,
// apart from a scheduled run's own deadline and an end already asked for.
func heldForKeys(r *api.Role) bool { return r != nil && len(r.UnknownKeys) > 0 }

// cannotStartAgain says whether a seat of the role, once ended, could not be
// started again: the role is held for unknown keys.
func cannotStartAgain(r *api.Role) bool { return heldForKeys(r) }

// whyNotStarted is the words for a role cannotStartAgain refuses.
func whyNotStarted(r api.Role) string {
	return "is held for keys this release does not know (" + strings.Join(r.UnknownKeys, ", ") + ")"
}

// noteHeldRoles reports each held role once per hold. Caller holds c.mu.
func (c *Controller) noteHeldRoles(t *api.Team) {
	for i := range t.Roles {
		role := &t.Roles[i]
		key := t.Key() + "/" + role.Name
		if !heldForKeys(role) {
			delete(c.heldNoted, key)
			continue
		}
		if c.heldNoted[key] {
			continue
		}
		if c.heldNoted == nil {
			c.heldNoted = map[string]bool{}
		}
		c.heldNoted[key] = true
		events.Emit(c.Events, events.Event{
			Kind:      events.KindRoleHeld,
			Severity:  events.SeverityWarning,
			Workspace: t.Workspace,
			Team:      t.Name,
			Role:      role.Name,
			Message:   role.Held,
		})
	}
}
