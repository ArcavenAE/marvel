// Package api defines marvel's resource types — the k8s-like primitives
// for agent orchestration.
package api

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/arcavenae/marvel/internal/asof"
)

// SessionState represents the lifecycle state of a session.
type SessionState string

const (
	SessionPending   SessionState = "pending"
	SessionRunning   SessionState = "running"
	SessionSucceeded SessionState = "succeeded"
	SessionFailed    SessionState = "failed"
	// SessionCrashLoopBackOff is the state the reconciler assigns to a
	// role whose replicas keep failing faster than they start, while
	// backoff is in effect. Borrowed from Kubernetes' vocabulary.
	// The session stays in this state until backoff elapses and
	// another restart is attempted, or MaxRestarts is reached and the
	// state transitions to Failed.
	SessionCrashLoopBackOff SessionState = "crashloop-backoff"
	// SessionCrashed is the transition state set by ReapDead when the
	// underlying tmux pane's process is gone (a non-zero or unknown
	// exit, manual kill, runtime binary crashed; a headless role's clean
	// exit is SessionSucceeded instead). The session is kept in the store
	// with PaneID cleared, so operators see the event via `marvel get sessions`
	// during the backoff window. The reconciler does not count Crashed
	// sessions toward replica totals, and clears any stale Crashed
	// sessions for a role at the moment it spawns a replacement. See
	// ArcavenAE/marvel#10, aae-orc-8ci.
	SessionCrashed SessionState = "crashed"
)

// CountsAsAlive reports whether a session in this state has a LIVE
// PROCESS behind it. Pending and Running are obviously alive;
// CrashLoopBackOff sessions still have a live pane (the reconciler is
// deliberately not restarting them), so they are counted too. Succeeded,
// Failed, and Crashed sessions are terminal markers kept for visibility
// and do NOT count.
//
// This is process liveness, NOT replica-slot occupancy. The two were one
// predicate until ADR-010 separated them, and every consumer except the
// reconciler's desired-vs-actual arithmetic wants this one: budget
// admission (a finished job consumes no budget), convergence posture and
// shift readiness (did real processes survive), procstat sampling, and
// policy re-projection. For "does this session satisfy one of the role's
// declared replicas", use OccupiesReplicaSlot, which needs the session
// rather than the state alone because the answer depends on runtime mode.
func (s SessionState) CountsAsAlive() bool {
	switch s {
	case SessionPending, SessionRunning, SessionCrashLoopBackOff:
		return true
	}
	return false
}

// Finished reports a state nothing restarts in place: the row is a record.
func (s SessionState) Finished() bool {
	switch s {
	case SessionSucceeded, SessionFailed, SessionCrashed:
		return true
	}
	return false
}

// HealthState represents the health of a session.
type HealthState string

const (
	// HealthUnknown: marvel asserts nothing (no check declared, inside the
	// first-heartbeat grace, or a finished headless run).
	HealthUnknown HealthState = "unknown"
	// HealthAlive: the process runs in a pane that exists, and no check
	// beyond that ran. It is what a process-alive check can say. The restart
	// path never reads it, and decay counts it the way it counts healthy.
	HealthAlive HealthState = "alive"
	// HealthHealthy: a check ran and passed (a heartbeat inside its timeout).
	HealthHealthy   HealthState = "healthy"
	HealthUnhealthy HealthState = "unhealthy"
)

// ActivityState is a restart-neutral advisory read of whether marvel has
// recently observed the harness do work. It is ORTHOGONAL to HealthState:
// health is liveness (the process is alive and its pane exists), activity
// is a staleness read over the timestamps marvel already collects.
//
// The two answer different questions, and this axis exists because a live
// process is not a working one: a harness sitting at a login prompt, one
// whose credentials expired, or one that started and immediately errored
// is a live process in a live pane, so health calls it healthy while it
// does nothing (aae-orc-9box, marvel finding-025). Activity is that
// missing signal — and it is deliberately a SEPARATE field, not a fourth
// HealthState, so that the restart path (which keys on HealthUnhealthy and
// FailureCount) can never read it: a stalled session is never restarted.
//
// The reading is api.WorkAt: SessionContext.ReadingChangedAt where a producer
// stamps it, else SessionContext.ContextAt. Both activity producers marvel
// already has write them: the usage accountant on each token-bearing stream
// sample (headless) and the cooperative heartbeat RPC (interactive
// statusline/codex feeds and the simulator). No stream scraping is added. See
// team.evaluateActivity.
type ActivityState string

const (
	// ActivityUnknown is the zero value: the role did not opt into the
	// signal (Role.ActivityTimeout == 0), or marvel has no activity
	// channel for this session (an interactive launch with no cooperative
	// context feed and no heartbeat healthcheck, which produces nothing
	// marvel observes even while working), or the session is inside its
	// startup grace. Renders as absence, never as a problem.
	ActivityUnknown ActivityState = ""
	// ActivityActive: an activity signal landed within the role's
	// ActivityTimeout.
	ActivityActive ActivityState = "active"
	// ActivityStalled: the role opted in, marvel has an activity channel,
	// and no activity signal has landed within the window (either none
	// ever, past the startup grace, or the last one is now older than the
	// window). Advisory only — it never triggers a restart or any
	// destructive path.
	ActivityStalled ActivityState = "stalled"
)

// RestartPolicy controls what happens when a session becomes unhealthy.
type RestartPolicy string

const (
	RestartAlways    RestartPolicy = "always"
	RestartOnFailure RestartPolicy = "on-failure"
	RestartNever     RestartPolicy = "never"
)

// HealthCheckType identifies the kind of health check.
type HealthCheckType string

const (
	HealthCheckHeartbeat    HealthCheckType = "heartbeat"
	HealthCheckProcessAlive HealthCheckType = "process-alive"
	// HealthCheckBus reads LastBusBeat, the director shim's own liveness beat,
	// in place of LastHeartbeat. The value is ruled (aae-orc-z63a4, 2026-11-09);
	// it is named once here.
	HealthCheckBus HealthCheckType = "bus"
)

// BusHealthTimeout is the ruled timeout for a bus healthcheck (aae-orc-z63a4,
// ruled 2026-11-09): three beats of the shim's 30 s presence timer,
// matching the TTL of its presence record. A bus role that names no timeout
// gets it; the failure threshold keeps its default. It is the one place the
// number is written.
const BusHealthTimeout = 90 * time.Second

// HealthCheck configures health checking for a role's sessions.
type HealthCheck struct {
	Type             HealthCheckType
	Timeout          time.Duration
	FailureThreshold int
}

// Workspace is an isolation boundary (namespace equivalent).
type Workspace struct {
	Name string `toml:"name"`
	// Root is the absolute filesystem root the workspace lives in, the one
	// anchor a relative workdir resolves against (docs/design/
	// session-working-directory.md, decision 1).
	Root string `toml:"root,omitempty"`
	// TrustedFolders are the git top-levels of the operator's own repos, as
	// the manifest wrote them (a leading ~/ and a relative path are resolved at
	// spawn). A codex seat whose start directory is inside one is seeded
	// trusted; every other folder stays untrusted (marvel#684).
	TrustedFolders []string  `toml:"trusted_folders,omitempty"`
	CreatedAt      time.Time `toml:"-"`
	Placement      Placement `toml:"placement,omitempty"`
	// Scope is WorkspaceScopeClient for a workspace whose seats work on a
	// client's material. marvel reads no pane of such a seat for a listing,
	// so no client screen text reaches a scheduler.
	Scope string `toml:"scope,omitempty"`
}

// WorkspaceScopeClient marks a client workspace.
const WorkspaceScopeClient = "client"

// RuntimeMode selects how a harness is launched within its pane.
type RuntimeMode string

const (
	// RuntimeModeInteractive attaches the harness to the pane's tty. The
	// zero value, so every manifest written before headless mode existed
	// keeps its behavior.
	RuntimeModeInteractive RuntimeMode = ""
	// RuntimeModeHeadless runs one non-interactive request whose
	// structured output marvel parses. Adapters that can redirect that
	// output declare it via runtime.StreamCapable; the session manager
	// then observes the session instead of only supervising the pane.
	RuntimeModeHeadless RuntimeMode = "headless"
)

// Runtime is the program to execute (container image equivalent).
type Runtime struct {
	Name    string   `toml:"name"`
	Command string   `toml:"command"`
	Args    []string `toml:"args,omitempty"`
	Script  string   `toml:"script,omitempty"`
	// Mode is interactive (default) or headless.
	Mode RuntimeMode `toml:"mode,omitempty"`
	// Prompt is the request a headless launch carries. Required in
	// headless mode: a harness given no prompt reads stdin, and stdin in
	// a detached pane is a tty nobody types into.
	Prompt string `toml:"prompt,omitempty"`
	// SuccessorPrompt turns the fixed successor first message off when it is
	// false. Nil, the default, leaves it on. See SuccessorPromptOn and
	// docs/design/interactive-first-prompt.md D2 and D3.
	SuccessorPrompt *bool `toml:"successor_prompt,omitempty"`
	// FirstRunAnswers turns off marvel's answers to a harness's first-run and
	// setup screens when it is false. Nil, the default, leaves them on. See
	// FirstRunAnswersOn.
	FirstRunAnswers *bool `toml:"first_run_answers,omitempty"`
	// PromptArtifactSha256 is the hash of the prompt artifact the role library
	// projected this role from, 64 lowercase hex characters, or empty. marvel
	// only carries it: it is stamped as marvel.prompt_artifact.sha256, and a
	// change to it is spec drift until the seats are recast (aae-orc-mdr0n).
	PromptArtifactSha256 string `toml:"prompt_artifact_sha256,omitempty"`
	// ContextWindow overrides the model-to-limit table for this runtime,
	// in tokens. The escape hatch for a model marvel does not know: a
	// shipped table tracks the vendor's release cadence, not marvel's. A
	// window the harness declares itself outranks this, because the
	// harness's own belief is what enforces compaction.
	ContextWindow int `toml:"context_window,omitempty"`
	// ContextFeed opts an interactive session into a cooperative context
	// pressure feed. The only value today is "statusline": the projection
	// layer injects statusLine/subagentStatusLine hooks pointing at
	// `marvel ctx-forward`, which forwards the harness's own context
	// figures to the heartbeat RPC. Headless sessions do not need this —
	// their stream already feeds the usage accountant. See finding-011.
	ContextFeed string `toml:"context_feed,omitempty"`
	// Env is the per-role environment override, the Layer B declaration
	// surface for a per-role backend (design-backend-swaps.md). Each entry
	// is merged over marvel's constructed base environment at spawn
	// (baseEnv, the documented override seam), so a manifest chooses a
	// backend per role without editing the role. A plain env value is
	// ADVISORY on a host whose settings.json already selects a backend
	// (silent no-op, measurement M1); the reliable enforcement is the
	// per-session --settings overlay (Backend + the overlay writer). Keep
	// bearer secrets out: an entry here is visible to anything that reads
	// the pane environment (finding-020).
	Env map[string]string `toml:"env,omitempty"`
	// Backend is the per-role INTENDED backend label (design R1/R4). It
	// names the backend the operator declared this role should run on
	// (for example "bedrock", "anthropic-aws", "subscription", "default"),
	// recorded on the Session at spawn so marvel can compare the intent
	// against the backend the constructed environment actually resolves to
	// and fail loudly when they disagree. Empty means no declared intent.
	Backend string `toml:"backend,omitempty"`
	// AccountLabel is the login the operator says this role runs on, one word
	// such as a tier name. It is declared, never checked: marvel does not ask
	// the harness who is logged in. It is display text for the SERVICE column
	// and takes no part in the account key.
	AccountLabel string `toml:"account_label,omitempty" json:"account_label,omitempty"`
	// Goose is the runtime.goose table, read only by the goose adapter. Nil
	// means the role declared none.
	Goose *GooseRuntime `toml:"goose,omitempty"`
	// Freehand is the runtime.freehand table, read only by the freehand
	// adapter. Nil means the role declared none.
	Freehand *FreehandRuntime `toml:"freehand,omitempty"`
}

// FirstRunAnswersOn reports whether marvel answers the first-run screens of a
// seat of this role. It is on unless the role declares first_run_answers = false.
func (r Runtime) FirstRunAnswersOn() bool {
	return r.FirstRunAnswers == nil || *r.FirstRunAnswers
}

// SuccessorPromptOn reports whether a session that replaces another gets
// marvel's fixed successor first message. It is on unless the role declares
// successor_prompt = false (docs/design/interactive-first-prompt.md D3).
func (r Runtime) SuccessorPromptOn() bool {
	return r.SuccessorPrompt == nil || *r.SuccessorPrompt
}

// ContextFeedStatusline is the only ContextFeed value marvel understands
// today: statusline-hook forwarding for interactive claude sessions.
const ContextFeedStatusline = "statusline"

// LaunchedLibrary is the library record of one launch.
type LaunchedLibrary struct {
	// Company and Recipes are name@version; each hash is the tree the accepted
	// list named.
	Company      string `json:"company" toml:"company"`
	CompanyHash  string `json:"company_hash" toml:"company_hash"`
	Recipes      string `json:"recipes,omitempty" toml:"recipes,omitempty"`
	RecipesHash  string `json:"recipes_hash,omitempty" toml:"recipes_hash,omitempty"`
	Recipe       string `json:"recipe,omitempty" toml:"recipe,omitempty"`
	Definition   string `json:"definition" toml:"definition"`
	PromptSha256 string `json:"prompt_sha256" toml:"prompt_sha256"`
	// SpawnLogged is false when the host sets no spawn log.
	SpawnLogged bool `json:"spawn_logged" toml:"spawn_logged"`
}

// Session is the atomic unit: a tmux pane running one process (pod equivalent).
//
// PID is tmux's pane_pid: the shell tmux started, not the agent binary
// it exec'd. Resource readings are therefore a rollup over the pid's
// subtree, not a read of the pid itself. See internal/procstat.
type Session struct {
	// Definition is the definition the role had when this launch was asked
	// for. It is carried to the spawn and never stored.
	Definition string `toml:"-" json:"-"`
	// Library is what a session started from a definition was started with,
	// nil for any other session.
	Library *LaunchedLibrary `json:"library,omitempty" toml:"library,omitempty"`
	// SettingSources is the value marvel appended as --setting-sources at
	// launch, kept for describe. Empty when marvel passed none (a wrapper owns
	// its command line). Nothing reads it back for a restart: a new launch
	// computes its own.
	SettingSources string `toml:"setting_sources,omitempty"`
	// SettingSourcesDelivery says how far marvel can vouch for that value:
	// SettingSourcesArgv when the command was readable and the flag sits in
	// its argument list, SettingSourcesShellText when the command is shell
	// text and marvel only appended the flag to it (marvel#748). Empty with an
	// empty SettingSources means nothing was passed; empty with a set one
	// means a record written before this field existed, which is never
	// guessed at.
	SettingSourcesDelivery string `toml:"setting_sources_delivery,omitempty"`
	// UncarriedEvents counts the listed vendor kinds read from this session's
	// stream and kept out of the event ring. Set by describe, never stored.
	UncarriedEvents map[string]int `json:"uncarried_events,omitempty" toml:"-"`
	// FirstPromptSha256 and SystemPromptSha256 are the hex sha256 of the first
	// message and of the --append-system-prompt text this launch passed, the
	// same values marvel stamps into the harness's telemetry as
	// marvel.first_prompt.sha256 and marvel.system_prompt.sha256. Empty when
	// no such text was passed or marvel could not read it. They never hold the
	// text (aae-orc-mdr0n).
	FirstPromptSha256  string `toml:"first_prompt_sha256,omitempty"`
	SystemPromptSha256 string `toml:"system_prompt_sha256,omitempty"`
	// TCCDenyNote is why this launch started without the privacy-folder deny
	// (docs/design/seat-tcc-deny.md, section 4). Empty means the deny was
	// applied, or does not apply to the seat. A launch sets it fresh, so a
	// re-plan does not carry the previous launch's reason.
	TCCDenyNote string `json:"tcc_deny_note,omitempty" toml:"tcc_deny_note,omitempty"`
	// Bootstrap is what this launch's bootstrap reported. Nil when no adapter
	// launched the session; a daemon start that adopts its pane then writes
	// `unknown`.
	Bootstrap *SessionBootstrap `json:"bootstrap,omitempty" toml:"-"`
	// SecretNote is why a seat that declares a seat secret started without it:
	// the cluster maps no such need, the daemon does not hold the value, or no
	// pane read the hand-over in time. It names the need and the variable, never
	// the value, and marvel doctor shows it as a warning.
	SecretNote string `json:"secret_note,omitempty" toml:"secret_note,omitempty"`
	// SettingSourcesNote is filled on read by describe for a record that has
	// SettingSources and no delivery, and never stored.
	SettingSourcesNote string `json:"setting_sources_note,omitempty" toml:"-"`
	// WorkDir is the directory the session was placed in, copied from the
	// role at spawn (marvel#255 build item 2). Empty on a session spawned
	// before placement existed.
	WorkDir string `toml:"workdir,omitempty"`
	// Task is the task key the session works on: a bd id or an ask id, set at
	// cast and never changed. It is the fleet's form of the A2A attribute
	// a2a.task.id. Empty means the session carries none.
	Task      string `json:"task,omitempty" toml:"task,omitempty"`
	Name      string `toml:"name"`
	Workspace string `toml:"workspace"`
	// Cluster names the cluster a row was read from. The client sets it when
	// one view reads several clusters; it is not on the wire, so a daemon
	// cannot name its own cluster or another's.
	Cluster string `json:"-" toml:"-"`
	// Host is the computer the answering daemon said it runs on. The client
	// sets it from the reply envelope; like Cluster it is not on the wire.
	Host string `json:"-" toml:"-"`
	// AskedCluster is the cluster whose address a one-cluster read used,
	// empty when none chose it. Set by the client; not on the wire.
	AskedCluster string       `json:"-" toml:"-"`
	Team         string       `toml:"team"`
	Role         string       `toml:"role"`
	Generation   int64        `toml:"-"`
	Runtime      Runtime      `toml:"runtime"`
	State        SessionState `toml:"-"`
	PaneID       string       `toml:"-"`
	PID          int          `toml:"-"`
	// PanePIDStart is when the process at PID started, as the kernel says it
	// (childproof.Identity.Start). Empty when it was not read. A pid alone can
	// be used again, so a match needs both. Stored; an older binary drops it.
	PanePIDStart  string    `json:"pane_pid_start,omitempty" toml:"-"`
	LastHeartbeat time.Time `toml:"-"`
	// HeartbeatArrivedAt is when the last beat came. No pause moves it, as one
	// moves LastHeartbeat for the health checks. Zero means none is recorded.
	HeartbeatArrivedAt time.Time `json:"heartbeat_arrived_at,omitzero" toml:"-"`
	// ArrivalUptime is Uptime when that beat came. It is never stored or sent,
	// so only the daemon that received the beat holds one: zero means this one
	// did not, and ArrivalUnreadable that the clock could not be read.
	ArrivalUptime time.Duration `json:"-" toml:"-"`
	// EndedAt is when the controller first saw the row finished. Rows already
	// finished at an upgrade take that first sight, not their real end.
	EndedAt time.Time `json:"ended_at,omitzero" toml:"-"`
	// RoleRemoved marks a finished row kept after its role left the manifest.
	// If the role is declared again the row is deleted.
	RoleRemoved bool `json:"role_removed,omitempty" toml:"-"`
	// ClockTolerance is the round trip of the read that produced this row, the
	// slack the client allows a daemon stamp past its own clock before the
	// stamp reads as a future one. The client sets it per read and per cluster;
	// it is not on the wire. Zero means the client measured none.
	ClockTolerance time.Duration `json:"-" toml:"-"`
	// LastBusBeat is when the director shim last reported that it reached the
	// bus (the bus.beat RPC). It is a second liveness stamp beside LastHeartbeat,
	// not a replacement: LastHeartbeat belongs to the statusline feed and moves
	// with CTX%, so a live statusline beat can keep a seat looking healthy with
	// its bus dead (finding-166). Only a role on HealthCheckBus reads this one.
	LastBusBeat time.Time `toml:"-"`
	// BusRefusedAt and BusRefusedCause are the record of a final bus.beat marked
	// refused: when it came and which of the two fixed causes it named. Zero and
	// empty until one arrives, and cleared once the controller has acted on it.
	// BusRefusedHeld says the controller held the record while a shift was
	// pending or running on the seat's role, so a seat that is gone when the
	// shift clears was replaced by it. Status, not spec (marvel#1730).
	BusRefusedAt    time.Time `toml:"-"`
	BusRefusedCause string    `toml:"-"`
	BusRefusedHeld  bool      `toml:"-"`
	// CostTotalUSD and APIDurationMS are the statusline feed's running totals
	// for this session, and TotalsChangedAt is when either last moved. They sit
	// outside SessionContext on purpose: that block is replaced whole by each
	// CTX% producer, and these have one producer, the statusline heartbeat, so
	// nothing needs carrying across a replace. Nil is never reported, not zero.
	// The TOUT and RATE cells read the cost total for a seat with no token
	// stream; CostSamples is the ring RATE reads (cost_samples.go).
	CostTotalUSD *float64     `json:"cost_total_usd,omitempty" toml:"-"`
	CostSamples  []CostSample `json:"cost_samples,omitempty" toml:"-"`
	// CostSeenAt is when a beat last carried the cost total, changed or not. A
	// gap in it is what tells a silent feed from a flat run (cost_samples.go).
	CostSeenAt time.Time `json:"cost_seen_at,omitempty" toml:"-"`
	// CostGapAt is when the feed last came back after a silence longer than
	// CostGapLimit, which a daemon restart is too. RATE reads ? while it is
	// inside the window.
	CostGapAt     time.Time `json:"cost_gap_at,omitempty" toml:"-"`
	APIDurationMS *int64    `json:"api_duration_ms,omitempty" toml:"-"`
	// HarnessVersion is the harness build the seat's statusline reported, and
	// HarnessVersionAt is the beat that carried it. Both are zero until a beat
	// carries a version matching HarnessVersionPattern. Seat-reported; a reader
	// treats it as a claim (register row R7).
	HarnessVersion   string    `json:"harness_version,omitempty" toml:"-"`
	HarnessVersionAt time.Time `json:"harness_version_at,omitempty" toml:"-"`
	// APISamples, APISeenAt and APIGapAt are the API-time total's ring, last
	// beat and last return from a silence, kept by the same rules as the cost
	// ring. ACTIVE% reads them for a seat with a statusline feed
	// (cost_samples.go). Provisional, with the reading they feed.
	APISamples      []APISample `json:"api_samples,omitempty" toml:"-"`
	APISeenAt       time.Time   `json:"api_seen_at,omitempty" toml:"-"`
	APIGapAt        time.Time   `json:"api_gap_at,omitempty" toml:"-"`
	TotalsChangedAt time.Time   `json:"totals_changed_at,omitempty" toml:"-"`
	HealthState     HealthState `toml:"-"`
	// ActivityState is the restart-neutral staleness advisory (aae-orc-9box).
	// Recomputed every evaluateHealth tick from WorkAt/CreatedAt against
	// the role's ActivityTimeout; orthogonal to HealthState and never read
	// by the restart path. Status, not spec (toml:"-"), same as HealthState.
	ActivityState ActivityState `toml:"-"`
	// HarnessState is what the harness-state watchdog classified the pane as
	// (docs/design/harness-state-watchdog-p1.md). Nil until it has looked and
	// found something. Advisory and restart-neutral, like ActivityState: nothing
	// in the restart or shift path reads it. Status, not spec.
	HarnessState *HarnessState `json:"harness_state,omitempty" toml:"-"`
	// Blocked is the blocked record (blocked.go). Status only, not persisted.
	Blocked         *Blocked  `json:"blocked,omitempty" toml:"-"`
	FailureCount    int       `toml:"-"`
	RestartCount    int       `toml:"-"`
	LastHealthCheck time.Time `toml:"-"`
	CreatedAt       time.Time `toml:"-"`
	// TranscriptGap says why the watchdog's transcript reader has no reading
	// for this seat, when it has none. Empty while it reads or does not apply.
	// Status only, never persisted.
	TranscriptGap string `json:"transcript_gap,omitempty" toml:"-"`
	// PausedTotal is how long a fleet suspend held this session still. An age
	// check of the form now.Sub(CreatedAt) reads AgeAt instead, so a seat that
	// was frozen does not age while it did no work (docs/design/
	// fleet-suspend-resume.md, SR-F). CreatedAt is never rewritten.
	PausedTotal time.Duration `toml:"-"`
	// PauseAppliedSince is the Since of the suspend record whose pause is
	// already in PausedTotal. A resume repeated after a crash adds the same
	// pause only once.
	PauseAppliedSince time.Time `toml:"-"`

	// RingClaim is the last ring written through `marvel inject --ring`
	// (docs/design/marvel-watcher.md, section 11.2). It persists with the
	// session record, so a restart keeps the window.
	RingClaim *RingClaim `json:"ring_claim,omitempty" toml:"-"`
	// Predecessor is the key of the session this one replaced in a shift,
	// empty for a first spawn. Stamped at create and exported to the seat
	// as MARVEL_PREDECESSOR, so a successor can tell "my predecessor wrote
	// nothing" from "I have no predecessor" (design D5 item 4).
	Predecessor string `toml:"-"`
	// HandoffRequestedAt is when marvel asked the predecessor for a
	// handoff, zero when it did not. Exported as MARVEL_HANDOFF_REQUESTED_AT.
	HandoffRequestedAt time.Time `toml:"-"`
	// DirectorStart is where marvel asks director to start this seat's mail,
	// empty when marvel says nothing and director infers it from the lineage.
	// The reconciler sets it to DirectorStartHead on a spawn that names no
	// predecessor: a seat new to its team, a replica added by a scale-up, a
	// new role, or a seat re-created after a delete. A shift, wake, crash repair
	// and health restart name a predecessor, and a scheduled run is outside it.
	// Exported as DIRECTOR_START (MS1, aae-orc-x2qbc). It matters only at
	// launch, so it stays off the wire and out of the stored row.
	DirectorStart string `json:"-" toml:"-"`
	// ExitStatus is what tmux reported when the pane's process ended, as
	// pane_dead_status formats it: a decimal exit code, or empty when the
	// process died by signal or tmux lost the status (indistinguishable
	// below tmux 3.5). Set by the reap path on every session it marks
	// Succeeded or Crashed; empty on live sessions and on sessions whose
	// window closed on exit (interactive roles, where tmux keeps nothing).
	// Status, not spec; json omitempty keeps it out of pre-existing rows.
	ExitStatus string `json:"exit_status,omitempty" toml:"-"`
	// Firing is the schedule firing this session was spawned for, empty
	// for a role with no schedule. Only a session of the role's current
	// firing occupies a replica slot (ADR-010 Amendment 1).
	Firing string `json:"firing,omitempty" toml:"-"`
	// Reason is a projection-only annotation: empty on every real session
	// row, filled by the read-path join (team.Controller.ProjectHeldRoleRows)
	// on the synthetic rows it invents for a role held down with no live
	// session — e.g. "restart #N, backoff until T". json omitempty keeps it
	// out of every persisted and real-row payload (so no bolt schema bump),
	// and toml:"-" keeps it out of manifests. See aae-orc-prhx.
	Reason string `json:"reason,omitempty" toml:"-"`
	// KillError is set when a delete was asked for and the pane kill did
	// not take: the text of the kill error. The row is kept, marked
	// SessionFailed with PaneID intact, so the name it holds is not reused
	// while the old process may still run, and a later ReapDead that finds
	// the pane gone completes the delete instead of charging a crash
	// (marvel#364). Empty on every other row. Status, not spec; additive on
	// the json path, so no bolt schema move.
	KillError string `json:"kill_error,omitempty" toml:"-"`
	// Ending is set, in memory only, when the session manager has reported
	// the session's end to the credential broker and is about to kill the
	// process. The row stays Running until the kill settles, so this is what
	// keeps a seat that is still alive from being issued a credential in that
	// window. It is never persisted: a restart forgets it, and a row left
	// Running by a crashed delete authenticates again.
	Ending bool `json:"-" toml:"-"`
	// HarnessSessionID is the session identifier marvel ASSIGNED to this
	// launch, for a harness that accepts one (Claude Code's --session-id).
	// It is the spawn-time alternative to discovering the binding
	// afterwards: marvel names the session, so it already knows which
	// transcript belongs to which pane and needs no per-pid probe to find
	// out (aae-orc-ca7y).
	//
	// Empty for a runtime with no id pin, and for records written before
	// this field existed. Re-minted on every launch rather than held for
	// the session's life, because the harness refuses a reused id; see
	// NewHarnessSessionID for the measurement.
	//
	// Status, not spec. Additive on the json path, so pre-field records
	// rehydrate with it empty and no bolt schema move is needed.
	HarnessSessionID string `json:"harness_session_id,omitempty" toml:"-"`
	// HarnessHome is the private harness state directory marvel created
	// for this session, for a runtime whose whole state tree one
	// environment variable relocates (codex's CODEX_HOME). It is the
	// container half of assigning identity rather than discovering it
	// (aae-orc-ca7y): a harness with no session-id pin still lands its
	// artifacts somewhere marvel chose, so the binding is a lookup rather
	// than a probe.
	//
	// Empty for a runtime that shares the operator's own home, which is
	// every runtime's behavior before this field existed, and for records
	// written before it. Stable across restarts of the same session key.
	// Status, not spec; additive on the json path.
	HarnessHome string `json:"harness_home,omitempty" toml:"-"`
	// AccountHome is the harness home this session's login comes from: the
	// directory a private harness home is seeded and linked from, never the
	// private home itself, which differs for every session. It is one input
	// to the account key (AccountKeyOf). Empty means the harness's own
	// default home. Status, not spec; additive on the json path.
	AccountHome string `json:"account_home,omitempty" toml:"-"`
	// Condition is a restart-neutral advisory, stored beside ActivityState.
	// It is "limited" while the session's account is at a rate limit. It is a
	// condition and not a State: State stays running, and nothing in the
	// restart, kill or shift paths reads it (see EvaluateLimit). Limit holds
	// why it was set, so it survives a daemon restart without the reading
	// that set it. Status, not spec; additive on the json path.
	Condition SessionCondition `json:"condition,omitempty" toml:"-"`
	Limit     *LimitProvenance `json:"limit,omitempty" toml:"-"`
	// LimitReading and LimitReadingText are the account's reading state as a
	// view, filled on the copies get and describe return and never stored.
	LimitReading     ReadingState `json:"limit_reading,omitempty" toml:"-"`
	LimitReadingText string       `json:"limit_reading_text,omitempty" toml:"-"`
	// LimitWindows, LimitReadAt and LimitStale are the same reading broken into
	// figures a client can lay out in columns: each window's used percent and
	// reset time as numbers, when the reading was taken, and whether it is old
	// enough to show as stale. LimitStale is a pointer so a fresh reading says
	// false in the json and an account with no reading says nothing. View-only,
	// filled on the same copies, never stored, and absent when the account has no
	// reading. A new client never
	// parses LimitReadingText; against a daemon that sends none of these, the
	// client prints "-" (docs/design/get-sessions-output.md section 4.3).
	LimitWindows []LimitWindowView `json:"limit_windows,omitempty" toml:"-"`
	LimitReadAt  *time.Time        `json:"limit_read_at,omitempty" toml:"-"`
	LimitStale   *bool             `json:"limit_stale,omitempty" toml:"-"`

	// ActiveTicks is the share-of-ticks reading behind ACTIVE%, filled on read
	// from the controller's in-memory tick ring and never stored. See ActiveTicks.
	ActiveTicks ActiveTicks `json:"active_ticks,omitzero" toml:"-"`
	// Spec says whether the stored Runtime still equals the role's current
	// one (SpecCurrent or SpecBehind), and SpecDiff names the fields that
	// differ. Both are filled on read by the daemon and never stored. Empty
	// Spec means no role to compare against (docs/design/drift-view.md).
	Spec     string   `json:"spec,omitempty" toml:"-"`
	SpecDiff []string `json:"spec_diff,omitempty" toml:"-"`
	// Composer is the composer reader's verdict for the seat's pane (empty,
	// holds_text, mid_turn, menu_unsafe, shell or unknown), filled on read
	// for a `get sessions` that asks for the COMPOSER column and never
	// stored. No captured text travels with it.
	Composer string `json:"composer,omitempty" toml:"-"`
	// ComposerGap is why Composer is unknown when marvel knows why: a fixed
	// reason, never pane text or an error string. Filled and kept as Composer.
	ComposerGap string `json:"composer_gap,omitempty" toml:"-"`
	// Pane is the seat's pane state (working, idle, prompt, restart,
	// logged-out or unknown), filled on read for a `get sessions` that asks
	// for the PANE column and never stored. No captured text travels with it.
	Pane string `json:"pane,omitempty" toml:"-"`
	// PaneGap is why Pane is unknown when marvel knows why: a fixed reason,
	// never pane text or an error string. Filled and kept as Pane.
	PaneGap string `json:"pane_gap,omitempty" toml:"-"`
	// HeartbeatToken is the secret marvel mints at spawn and injects into
	// the session's process environment. It binds a heartbeat to the
	// session that claims it: the RPC takes a session key off the wire,
	// and without this any process reaching the socket could stamp any
	// session's liveness and context pressure.
	//
	// `json:"-"` is load-bearing twice over. The store's records go to
	// bbolt through encoding/json, and ListSessions goes to every RPC
	// client the same way, so a serialized plaintext token would be
	// readable by exactly the sibling agents it is meant to separate. The
	// plaintext therefore never rests in anything the daemon can read back
	// after a restart: not the store, the RPC or a log. It lives in this
	// process's memory and in one delivery file per seat, mode 0600, which
	// the daemon writes at the recorded TokenPath and never opens for
	// reading (docs/design/secret-file-lifecycle.md section 2).
	// HeartbeatTokenHash is what persists.
	HeartbeatToken string `json:"-" toml:"-"`
	// HeartbeatTokenHash is the SHA-256 of HeartbeatToken, hex-encoded.
	// It persists with the record and is cleared from what the daemon sends.
	// A 256-bit random token is not recoverable from its digest, and
	// verification only ever needs to recompute it.
	//
	// Persisting the hash is what lets an adopted session keep beating
	// across a daemon restart. The agent still holds the plaintext in its
	// environment; the rehydrated record still holds the digest to check
	// it against.
	//
	// Empty means the record predates this field, which is the one case
	// AuthenticateHeartbeat admits unbound. See its comment.
	HeartbeatTokenHash string `toml:"-"`
	// HeartbeatIssuedAt and HeartbeatGeneration say when the current token was
	// minted and at which session generation. HeartbeatRevoked holds the hashes
	// of the tokens an operator revoked, newest first.
	HeartbeatIssuedAt   time.Time      `json:",omitzero" toml:"-"`
	HeartbeatGeneration int64          `json:",omitempty" toml:"-"`
	HeartbeatRevoked    []RevokedToken `json:",omitempty" toml:"-"`
	// HeartbeatUnheld says the current hash is of a token nothing was given.
	HeartbeatUnheld bool `json:",omitempty" toml:"-"`

	// LaunchID names one launch of this session. A key is handed out again once
	// its row is gone, so the pane a launch makes is matched by both. It is
	// stored with the row, is shown with it, and is no secret.
	LaunchID string `json:"launch_id,omitempty" toml:"-"`
	// BusUser is the broker user the seat launched as: the team user, or the
	// per-role user once the broker had accepted it. It is a name, never a
	// secret. Restoring a missing bus password file looks the password up by
	// this name, because the user Credential names now can differ from the one
	// the seat logged in as. Empty means the record predates this field.
	BusUser string `toml:"-"`
	// TokenPath and PassPath are where this launch's token and bus password
	// files were written: random 128-bit hex names under the secrets directory,
	// chosen at Create and stored in the same write as the hash. They are
	// names, never contents, so they persist and describe shows them. Empty
	// means the record predates them.
	TokenPath string `toml:"-"`
	PassPath  string `toml:"-"`
	// TokenFileHash and PassFileHash are the hash of what a launch wrote, and
	// TokenFileStat and PassFileStat the lstat fingerprint taken after the
	// rename. The daemon compares records against records and never opens a
	// secret file. Hashes and fingerprints, never contents, so they persist and
	// describe shows them. Empty or zero means the record predates them or the
	// backfill has not reached it.
	TokenFileHash string   `toml:"-"`
	TokenFileStat FileStat `toml:"-"`
	PassFileHash  string   `toml:"-"`
	PassFileStat  FileStat `toml:"-"`
	// RefusedSince, RefusedCause and RefusedCount record a by-file seat whose
	// heartbeat or account.limits report was refused for presenting no token:
	// when the refusals began, the cause lstat of the recorded path named, and
	// how many refusals there have been, throttled notices included. All three
	// clear together on the next accepted beat. A token-file-present refusal
	// never sets them: it records the orphan sighting and the cumulative total
	// only. Status only, never a secret.
	RefusedSince time.Time `json:"refused_since,omitzero" toml:"-"`
	RefusedCause string    `json:"refused_cause,omitempty" toml:"-"`
	RefusedCount int       `json:"refused_count,omitempty" toml:"-"`
	// SecretRepairs, SecretRepairLast and SecretRepairCause record the restores
	// of this seat's token and password files: how many, when the last one
	// was written and what it repaired. SecretRepairFailed is the class of a
	// restore that could not be written, kept until a restore succeeds. Status
	// only, never a secret.
	SecretRepairs      int       `json:"secret_repairs,omitempty" toml:"-"`
	SecretRepairLast   time.Time `json:"secret_repair_last,omitzero" toml:"-"`
	SecretRepairCause  string    `json:"secret_repair_cause,omitempty" toml:"-"`
	SecretRepairFailed string    `json:"secret_repair_failed,omitempty" toml:"-"`
	// LegacyPath marks a seat cast before the recorded-path change: "legacy-path",
	// "legacy-path-unknown" or "legacy-path-unconfirmed". Status only, never a secret.
	LegacyPath string `json:"legacy_path,omitempty" toml:"-"`
	// LegacyRestoredAt is when the daemon last restored a legacy-path seat's
	// password file in place. It clears on the first admitted beat after it, or
	// when LegacyPath becomes legacy-path-unconfirmed.
	LegacyRestoredAt time.Time `json:"legacy_restored_at,omitzero" toml:"-"`
	// LegacyConfirmedBy names the beat that confirmed a legacy-path seat's
	// in-place password restore: "bus-beat" or "heartbeat". A reader must not take
	// the weaker proof for the stronger one.
	LegacyConfirmedBy string `json:"legacy_confirmed_by,omitempty" toml:"-"`
	// BackendRedirection is the spawn-time verdict on whether this session
	// reaches the model vendor's direct API or has been redirected off it
	// (Bedrock, Vertex, a proxy — finding-016 axis 4). The window resolver
	// consumes it to grade a table hit: the shipped table holds direct-API
	// windows, so a redirected session's table value does not apply. Set at
	// Create by classifying the constructed spawn environment; the zero
	// value (BackendUnknown, "cannot tell") is honest for a session marvel
	// never spawned or a record predating this field. See finding-031 and
	// usage.Request.Redirection.
	//
	// Status, not spec (toml:"-"), and it persists to bolt via json so an
	// adopted session keeps the verdict observed at its spawn across a
	// daemon restart — the pane still runs under the environment it was
	// launched with.
	BackendRedirection BackendRedirection `toml:"-"`
	// BackendIntended is the named backend the operator declared this
	// session's role should run on (Runtime.Backend), recorded at spawn.
	// BackendResolved is the named backend the constructed spawn
	// environment actually selects (ResolveBackend over the pane env). The
	// pair is the intent-versus-actual signal the loud-failure gate and the
	// verification command read: agreement is the healthy case, a
	// disagreement is the silent-redirect the commission exists to catch
	// (design R4/R5). Both empty for a session marvel never classified or a
	// record predating these fields. Status, not spec (toml:"-"); persisted
	// to bolt via json so an adopted session keeps the spawn-time verdict.
	BackendIntended Backend `toml:"-" json:"backend_intended,omitempty"`
	BackendResolved Backend `toml:"-" json:"backend_resolved,omitempty"`
	// BackendOverlayPath is the settings overlay marvel wrote for this session
	// and passed to the harness, recorded at spawn. Recorded rather than
	// recomputed because MARVEL_BACKEND_OVERLAY_DIR can move between a launch
	// and the delete that sweeps it: a recomputed path then points at a
	// directory the file was never in, os.Remove returns ErrNotExist, the
	// best-effort sweep swallows it, and the real 0600 overlay outlives the
	// session that owned it with nothing left to remove it. Verification reads
	// it for the same reason (design R5): an adopted session keeps classifying
	// the file it was launched with rather than one recomputed from wherever
	// the directory points now. Empty when the declared backend warranted no
	// overlay. Status, not spec.
	BackendOverlayPath string `toml:"-" json:"backend_overlay_path,omitempty"`
	// ProjectionPath is the projected settings file this session was launched
	// with, recorded at spawn. Recorded rather than recomputed because the
	// projection directory can move between a launch and a later policy edit:
	// a running seat keeps reading the path it was started with, and a recomputed
	// path would leave that file stale. Reproject writes it as well as the
	// current path (aae-orc-bc107). Empty when no file was projected. Status,
	// not spec.
	ProjectionPath string `toml:"-" json:"projection_path,omitempty"`
	// BackendCredentialSource names HOW this session's backend authenticates,
	// which neither of the fields above can show: the IAM twins and their
	// static counterparts set the same selector, and only one of the two
	// expires mid-shift (design Q3). Resolved at spawn from what the role
	// DECLARED - a helper-script path or a profile NAME - so it is a
	// non-secret fact about configuration and never a credential (ADR-009).
	// The verification command reads it back to name the variant, and the
	// loud-failure gate asks whether an expiring session can renew itself.
	// Empty for a session marvel never classified. Status, not spec.
	BackendCredentialSource BackendCredentialSource `toml:"-" json:"backend_credential_source,omitempty"`
	// AmbientBearer records which bearer variable NAMES the tmux environment
	// held when an ambient session was spawned: "" never checked, "none",
	// "unknown" (tmux could not say), or kinds joined by "+" in the fixed order
	// api-key, auth-token, oauth-token, profile. The last is ANTHROPIC_PROFILE,
	// which names a profile and is not a bearer. Names only, never a value. It is
	// written through SetAmbientBearer, which refuses anything outside that set.
	// Absence is not proof of no key: a harness setting or a later environment
	// change is outside what was read. Status, not spec; it takes no part in
	// AccountKey.
	AmbientBearer string `toml:"-" json:"ambient_bearer,omitempty"`
	// HomeSource says where a claude seat's config home came from, and HomePath
	// is that home. Both are empty for other runtimes. Written at spawn through
	// SetHome. Neither is part of the account key.
	HomeSource     HomeSource `toml:"-" json:"home_source,omitempty"`
	HomePath       string     `toml:"-" json:"home_path,omitempty"`
	SessionMetrics `toml:"-"`
	SessionContext `toml:"-"`
}

// SessionContext is one context-window reading for a session.
//
// ContextAt separates "measured" from "never measured", exactly as
// SessionMetrics.MetricsAt does. ContextLimit == 0 further separates
// "tokens measured, window unknown" from both, so callers render three
// states rather than a convincing percentage against a guessed window.
// See orc finding-055 for the recorded cost of a wrong denominator.
//
// The reading is raw occupancy against the model's window, which is not
// the figure a harness displays to its own user (see internal/usage).
type SessionContext struct {
	// ContextSource names which producer wrote this reading. Two write
	// the same field set from different places (the usage accountant
	// parsing a stream, and a cooperative agent reporting a percentage
	// it computed itself), and before this field existed three sites
	// inferred the producer from which fields happened to be populated:
	// the CLI renderer, the bolt rehydrate path, and the store's own
	// reasoning about what to keep.
	//
	// Shape is not provenance. An accountant reading that could not
	// resolve a window is shaped like nothing at all, so a later
	// cooperative reading on the same session was rendered absent. See
	// aae-orc-ibu9. Declared, never inferred, exactly as
	// ContextLimitSource already is for the denominator.
	ContextSource  ContextSourceKind
	ContextPercent float64
	// ContextWindowMatched is which window the producer's percentage agreed
	// with (HeartbeatRequest.ContextWindowMatched). ContextPercent is always
	// against ContextLimit, whichever matched.
	ContextWindowMatched string `json:",omitempty"`
	// ContextInDoubt says the producer marked this reading refused
	// (HeartbeatRequest.ContextRefused): the harness's percentage matched no
	// window. The tokens are the measured ones. The next reading clears it.
	ContextInDoubt bool `json:",omitempty"`
	ContextTokens  int
	ContextLimit   int
	// ContextLimitSource names the rung of the resolution ladder that
	// produced ContextLimit, so a consumer can tell a measured window
	// from a table guess. Values are usage.LimitSource.
	ContextLimitSource string
	ContextModel       string
	ContextRequests    int
	ContextCompactions int
	// ContextPeak is the high-water ContextPercent, valid when
	// ContextLimit > 0.
	ContextPeak float64
	ContextAt   time.Time
	// ReadingChangedAt is when the reading last changed, as opposed to when it
	// was last repeated. ContextAt moves on every beat, and an idle statusline
	// seat beats every 15 seconds, so ContextAt alone cannot say whether the seat
	// worked. Readers of "did work" use WorkAt. Zero means the producer never
	// wrote it (marvel#801).
	ReadingChangedAt time.Time `toml:"-" json:"reading_changed_at,omitzero"`
	// SpendOut and SpendPromptTokens are the session's cumulative output
	// tokens and layout-normalized prompt tokens, as the usage accountant
	// has summed them (usage.Spend.Out and usage.Spend.PromptTokens).
	//
	// nil means never metered, which is not the same as zero: a seat that
	// reports only a heartbeat percentage has no token stream, and a cell
	// that printed 0 for it would read as an idle seat. The accountant
	// writes both once it has folded a request; a codex hook beat writes SpendOut alone.
	// Cumulative levels need no as-of stamp (docs/design/get-sessions-output.md,
	// section 3).
	SpendOut          *int
	SpendPromptTokens *int
	// SpendFresh, SpendCacheRead and SpendCacheWrite split SpendPromptTokens into
	// the TIN, CR and CW columns: fresh input, cache reads and cache writes, so
	// that TIN + CR + CW = PROMPT on every harness (I-477 slice 2, card
	// i477c1113-1). Each is nil when the producer never reported that class, which
	// is not the same as zero: codex reports no cache write, so its SpendCacheWrite
	// stays nil.
	SpendFresh      *int
	SpendCacheRead  *int
	SpendCacheWrite *int
	// SpendPartial marks SpendOut as a lower bound: the transcript reader began
	// at the file's end, or the file shrank or changed inode, so the sum may
	// miss earlier output. Always emitted, false included (I-477 slice 1).
	SpendPartial bool `json:"spend_partial"`
	// SpendTail is where the transcript reader stopped: the byte offset and the
	// file's inode. A restarted daemon seeds its per-id figures from the file up
	// to the offset, so the sum survives a restart without counting twice.
	SpendTail *SpendTail `json:"spend_tail,omitempty"`
	// OutRate is the session's decaying output-token rate in tokens per
	// second, as of ObservedAt. It is a level that ages, so it carries its
	// own as-of stamp: the value shown later is the value decayed from
	// ObservedAt (usage.DecayedRate), and a zero ObservedAt means never
	// sampled, which is not a rate of 0. Only the usage accountant writes
	// it. The rendering is the RATE cell's (docs/design/get-sessions-output.md,
	// section 4.3).
	OutRate asof.Cell[float64]
}

// The hysteresis band a context reading must fall past before the fall counts
// as a compaction. Smaller steps are noise. The defaults, and the one rule
// that applies them, are shared by both producers: the accountant's request
// path and the heartbeat path call CompactionDroppedBy (marvel#630).
const (
	CompactionHysteresisTokens   = 2048
	CompactionHysteresisFraction = 0.10
)

// CompactionBand is the size a drop from prev must exceed to count: the larger
// of abs tokens and frac of prev.
func CompactionBand(prev, abs int, frac float64) int {
	return max(int(float64(prev)*frac), abs)
}

// CompactionDroppedBy reports whether a reading of now tokens after a reading
// of prev is a drop past the band for abs and frac. With no prior reading
// (prev of zero or less) there is nothing to drop from.
func CompactionDroppedBy(prev, now, abs int, frac float64) bool {
	return prev > 0 && prev-now > CompactionBand(prev, abs, frac)
}

// CompactionDropped is CompactionDroppedBy at the default band.
func CompactionDropped(prev, now int) bool {
	return CompactionDroppedBy(prev, now, CompactionHysteresisTokens, CompactionHysteresisFraction)
}

// ContextSourceKind identifies a CTX% producer.
type ContextSourceKind string

const (
	// ContextSourceNone is the zero value: no reading has landed.
	ContextSourceNone ContextSourceKind = ""
	// ContextSourceAccountant is the usage accountant reading a parsed
	// harness stream. Carries a token count and a request count, and may
	// carry no window at all when the model is unresolved.
	ContextSourceAccountant ContextSourceKind = "accountant"
	// ContextSourceHeartbeat is a cooperative agent reporting a
	// percentage it computed itself over the heartbeat RPC. Carries no
	// token count, no window, and no request count: the percentage IS
	// the whole reading.
	ContextSourceHeartbeat ContextSourceKind = "heartbeat"
)

// SessionMetrics is one process-sampler reading for a session, rolled up
// over the pid subtree.
//
// MetricsAt separates "sampled, idle" from "never sampled": a session
// with no PID, or one running where marvel has no process-table reader,
// keeps MetricsAt zero and callers render absence instead of a
// convincing 0.0.
type SessionMetrics struct {
	CPUPercent float64
	// Millicpu is CPUPercent in the unit Kubernetes uses: 1000 is one core. It is
	// CPUPercent times ten, rounded, so 968.1 reads 9681. CPUPercent keeps its
	// meaning; a reader of an older daemon's output has only CPUPercent.
	Millicpu int64
	RSSBytes int64
	// IOReadBytes and IOWriteBytes are cumulative block-layer bytes over
	// the subtree. IOAvailable is false where the platform exposes no
	// per-process counter (darwin today).
	IOReadBytes  int64
	IOWriteBytes int64
	IOAvailable  bool
	MetricsAt    time.Time
}

// MillicpuFromPercent converts a percent of one core to millicpu.
func MillicpuFromPercent(percent float64) int64 {
	return int64(math.Round(percent * 10))
}

// The values a role's global_role may take. The word is the global address
// word (the token in global.<cluster>.supervisor.inbox and in
// DIRECTOR_GLOBAL_ROLE), not a role class.
const (
	GlobalRoleSupervisor = "supervisor"
	GlobalRoleNone       = "none"
)

// View defaults and floor (docs/design/readonly-view.md section 2).
const (
	// DefaultViewRefreshEvery is how often a view follows its ref when the
	// role does not say.
	DefaultViewRefreshEvery = 10 * time.Minute
	// MinViewRefreshEvery is the floor for refresh_every.
	MinViewRefreshEvery = time.Minute
	// DefaultViewReenterGrace is how long a superseded tree stays readable
	// after its seat was told about the next one and its pane was next
	// observed quiet.
	DefaultViewReenterGrace = 2 * time.Minute
)

// View is a read-only view of a repository's default branch that a seat
// declares (marvel#609). This is the declaration; building the tree is a
// separate step.
type View struct {
	// Name is one path element and names the view. It also names the seat
	// variable MARVEL_VIEW_<NAME>.
	Name string
	// Remote is the repository to mirror and Ref the branch to follow.
	Remote string
	Ref    string
	// RefreshEvery is how often the view follows Ref, defaulted at parse.
	RefreshEvery time.Duration
	// ReenterGrace is how long a superseded tree stays readable, counted
	// from the first quiet after the seat was told, defaulted at parse. Zero
	// seals it at that quiet.
	ReenterGrace time.Duration
}

// Role declares desired state for one kind of agent within a team.
// Name is the job function (reviewer, supervisor, probe-runner).
// Persona and Identity are the costume and lens per finding-019.
type Role struct {
	// SettingsSources, when declared, is the list of Claude Code settings
	// sources a bare claude seat loads (user, project, local), passed as
	// given. Empty means every source today; SB-1 makes the default depend on
	// where the seat is placed (docs/design/seat-bootstrap.md section 4).
	SettingsSources []string `toml:"settings_sources,omitempty"`
	Name            string   `toml:"name"`
	Replicas        int      `toml:"replicas"`
	// ResumeOnBoot is this role's own resume-on-boot setting; nil reads its
	// team's (docs/design/resume-on-boot.md section 2.5).
	ResumeOnBoot *bool `toml:"resume_on_boot,omitempty"`
	// Writes names the functions this role writes. A role that names one is not
	// started while its slot carries an exposure record for it (marvel#945).
	// Empty on every role that predates the key.
	Writes []string `toml:"writes,omitempty"`
	// WorkDir is where this role's sessions run; empty means the team's
	// workdir, then the workspace root. Absolute once applied.
	WorkDir string `toml:"workdir,omitempty"`
	// Task is the task key copied onto each session of this role at spawn (see
	// Session.Task). Empty means none.
	Task string `toml:"task,omitempty"`
	// ContainerImage is the image a seat of this role runs in when its placement
	// resolves to container. Empty means none: such a seat is refused, and no
	// default image is ever substituted.
	ContainerImage string `toml:"container_image,omitempty"`
	// SandboxProfile is the absolute path of the sandbox-exec profile a seat of
	// this role runs under (darwin only). Empty means none. The key name was
	// ratified by the operator on 2026-11-03.
	SandboxProfile string `toml:"sandbox_profile,omitempty"`
	// TCCDeny is the role's opt-out of the default deny of the macOS privacy
	// folders and network volumes. Nil means on; only an explicit false turns it
	// off. See TCCDenied.
	TCCDeny *bool `toml:"tcc_deny,omitempty"`
	// SeatSecrets names the secrets a seat of this role needs by name, such as
	// bd; the cluster maps a name to a variable (seat_env.secrets) and the daemon
	// hands the value to the pane through a FIFO. Never a value.
	SeatSecrets   []string      `toml:"seat_secrets,omitempty"`
	Runtime       Runtime       `toml:"runtime"`
	RestartPolicy RestartPolicy `toml:"restart_policy,omitempty"`
	Permissions   string        `toml:"permissions,omitempty"`
	// DangerousPermissions, when true, causes adapters that support it to
	// append --dangerously-skip-permissions (or equivalent) to the spawned
	// agent. Intended for autonomous marvel-managed teams where no
	// interactive approver exists. Per orc finding-023, the permission UI
	// is a cooperative contract; real enforcement belongs to the sandbox tool.
	// Combined with a sandbox-tool profile, this is the default sensible shape
	// for autonomous fleet agents.
	//
	// DangerousPermissions is orthogonal to Permissions and combines with
	// any permission mode. Permissions maps to Claude Code's
	// --permission-mode (one of acceptEdits, auto, bypassPermissions,
	// default, dontAsk, plan) and selects HOW the harness prompts within
	// its cooperative permission model. DangerousPermissions instead
	// appends --dangerously-skip-permissions, which removes that model.
	// An operator picks permissions: bypassPermissions to keep the
	// harness's permission machinery engaged (still auditable, still
	// hookable) while auto-allowing within it; they pick
	// dangerous_permissions: true to skip the machinery outright. The two
	// are validated independently — permission_mode against the canonical
	// mode set (see api.canonicalPermissionModes), dangerous_permissions
	// as a free boolean.
	DangerousPermissions bool   `toml:"dangerous_permissions,omitempty"`
	Persona              string `toml:"persona,omitempty"`  // character slug (e.g. "naomi-nagata")
	Identity             string `toml:"identity,omitempty"` // professional lens (e.g. "homicide detective")
	// GlobalRole is the global-tier role this role holds: "supervisor", or
	// "none" to opt out. Empty means the manifest declared nothing, and the
	// default by role name applies (docs/design/global-role-declaration.md).
	// Read it only through config.ResolvedGlobalRole, which also checks that
	// the cluster admits the role's name.
	GlobalRole string `toml:"global_role,omitempty"`
	// Supervises names the teams of the same workspace this role supervises.
	// A name is a team, never an agent. See internal/bus.SupervisedGrants.
	Supervises []string `toml:"supervises,omitempty"`
	// Duties names the readiness checks this role must pass, each from the
	// fixed library (DutyNames). Empty means the role declared none. Read it
	// only through config.ResolvedDuties, which adds the duties every
	// supervised seat carries (docs/design/seat-readiness.md section 3).
	Duties []string `toml:"duties,omitempty"`
	// Policy names the Policy this role's sessions are projected with —
	// the contract half of finding-024: a Claude Code settings fragment
	// marvel writes to a per-session file the harness reads. Empty means
	// no projection. Resolved within the role's workspace. The sandbox
	// half (a sandbox-tool profile) stays parked with aae-orc-10x.
	Policy      string       `toml:"policy,omitempty"`
	HealthCheck *HealthCheck `toml:"-"`
	// Shift declares when marvel automatically shifts this role. Nil (unset)
	// means the role shifts only on an operator `marvel shift`. Parsed from
	// the manifest like HealthCheck. See ShiftPolicy.
	Shift *ShiftPolicy `toml:"-"`
	// Schedule puts this headless role on a clock (ADR-010 Amendment 1).
	// Nil means the role runs as an ordinary Job. See SchedulePolicy.
	Schedule *SchedulePolicy `toml:"-"`
	// Held is why a stored scheduled role is not started, or "" when it is not
	// held. It is set when a team is read back at daemon start and the role
	// would be refused at apply now; a re-apply of a valid manifest replaces
	// the role and so clears it (aae-orc-iyun3 part c). It is derived at each
	// start and never written: json:"-" keeps it out of the stored row and the
	// team's JSON.
	Held string `toml:"-" json:"-"`
	// UnknownKeys names the keys of a stored role that this release does not
	// know.
	UnknownKeys []string `toml:"-" json:"-"`
	// extra and raw keep those keys, and the role as it was read, so that a
	// rewrite loses nothing. See unknown_keys.go.
	extra []extraKey
	raw   []byte
	// MaxRestarts caps the number of restarts for any single replica
	// slot in this role before the reconciler gives up and leaves the
	// session in SessionFailed. Zero means unlimited; negative values
	// are clamped to zero. See ArcavenAE/marvel#11.
	MaxRestarts int `toml:"max_restarts,omitempty"`
	// ActivityTimeout, when > 0, opts this role's sessions into the
	// activity-staleness advisory (aae-orc-9box). A running session for
	// which marvel has an activity channel (headless stream, statusline
	// context feed, or a heartbeat healthcheck) that has shown no activity
	// within this window is surfaced as ActivityStalled — an advisory that
	// NEVER triggers a restart or any destructive path.
	//
	// Zero (the default) disables the signal for the role. It is opt-in
	// because a signal that over-fires is worse than none: a fixed default
	// window would eventually flag a session in a long model call or a long
	// tool execution as stalled while it is working. The operator sets a
	// window generous relative to the role's longest legitimate quiet
	// stretch. This is the "threshold is a role-level setting" the ticket
	// names.
	ActivityTimeout time.Duration `toml:"-"`
	// Views are the read-only views each seat of this role declares.
	Views []View `toml:"-"`
	// Cadence is the periodic prompts this interactive role declares
	// (docs/design/declared-cadence.md V1). Set only by applying a manifest.
	Cadence []Cadence `toml:"-"`
	// The library keys, empty on anything that names no definition.
	Definition    string         `toml:"definition,omitempty" json:",omitempty"`
	Recipe        string         `toml:"recipe,omitempty" json:",omitempty"`
	Params        map[string]any `toml:"params,omitempty" json:",omitempty"`
	AllowProposal bool           `toml:"allow_proposal,omitempty" json:",omitempty"`
}

// ShiftTriggerContextPressure shifts a role before its context occupancy
// forces the harness to compact.
const ShiftTriggerContextPressure = "context-pressure"

// ShiftTriggerMaxAge is the blunt backstop for a seat context pressure cannot
// meter: once a session is older than its bound, marvel asks it for a handoff
// and shifts only on an observed one (marvel#437, docs/design/shift-trigger-list.md).
const ShiftTriggerMaxAge = "max-age"

// HandoffCauseHibernate is the cause of a handoff request made by a hibernate.
// It is not a shift trigger a role declares: a request of this cause ends the
// seat on its marker and starts no successor.
const HandoffCauseHibernate = "hibernate"

// HandoffCauseFailover is the cause of a handoff request made ahead of an
// account move. Its marker records the handoff and shifts nothing.
const HandoffCauseFailover = "failover"

// HandoffCauseManual is the cause of a handoff request made by a manual shift
// of a role that declares a handoff (marvel#1447).
const HandoffCauseManual = "manual"

// HandoffCauseBusRepaired is the cause of a handoff request made when a seat's
// director shim left because its refused credential was repaired (marvel#1730).
// Like manual it is implicit for every role: no role declares it.
const HandoffCauseBusRepaired = "bus-credential-repaired"

// BusRefusal is the episode record of a refused credential on one role: when
// the episode began, which cause opened it and which seat showed it. It is kept
// by team and role, so it outlives the shift that follows it, and it expires
// after an hour. Status, not spec.
type BusRefusal struct {
	At      time.Time
	Cause   string
	Session string
}

// Defaults and floor for the max-age trigger (design D4, D5; ruling 3).
const (
	DefaultShiftQuietFor      = 2 * time.Minute
	DefaultShiftAskPause      = 5 * time.Minute
	DefaultShiftMaxDefer      = 30 * time.Minute
	DefaultShiftHandoffWindow = 5 * time.Minute
	// DefaultShiftRepeatFlat is how many repeats of an escalated request's
	// notice follow the escalation at one window each, before the gap doubles.
	DefaultShiftRepeatFlat = 3
	// DefaultShiftRepeatCeiling is the longest gap between those repeats.
	DefaultShiftRepeatCeiling = 24 * time.Hour
	MinShiftMaxAge            = 15 * time.Minute
)

// ShiftPolicy declares when marvel automatically shifts a role, replacing its
// sessions with fresh ones before an external limit forces the harness to act.
//
// Two triggers exist. Max age (ShiftTriggerMaxAge) asks a seat past its bound
// for a handoff and shifts only on an observed one; see ShiftCondition and
// internal/team/shift_handoff.go. Context pressure is expressed as a token
// REMAINDER, not a percentage. It fires for the role when a live session's
// occupancy rises within HeadroomTokens of its resolved window:
//
//	ContextTokens > ContextLimit - HeadroomTokens   (ContextLimit > 0)
//
// The remainder is the right shape because the quantity that forces the
// harness's hand is "tokens left before it auto-compacts", and the auto-compact
// point is an absolute token count on a resolved window, not a fixed fraction
// of it (orc finding-016). HeadroomTokens must cover a clean shift: the
// successor's launch-to-ready, plus the departing agent's handoff turn where a
// handoff is in play. Set it above that floor so the shift completes before the
// harness compacts.
//
// A session on an unresolved window (ContextLimit == 0: codex, or opencode with
// no context_window override) cannot be metered this way and is never shifted by
// this trigger. The operator gives it a denominator with runtime.context_window,
// or the role stays operator-shifted.
//
// A policy is a list of conditions, any-of (design D1): the role shifts when
// any one holds. On and HeadroomTokens are the single-trigger form every
// policy persisted before the list existed carries; Conditions reads both.
type ShiftPolicy struct {
	// On names the trigger of the single form.
	On string `toml:"on"`
	// HeadroomTokens is the remainder floor of the single form. Required and
	// > 0 when On == ShiftTriggerContextPressure.
	HeadroomTokens int `toml:"headroom_tokens,omitempty"`
	// Any is the list form. The manifest's single form is normalized to a
	// list of one here too, so the evaluator has one path.
	Any []ShiftCondition `toml:"-"`
	// Handoff is the path, with {session} standing for the session name,
	// where a seat asked for a handoff writes it. Empty means marvel cannot
	// observe the handoff, so an expired request always escalates (D5).
	Handoff string `toml:"-"`
	// HandoffMarker is the line that, as the file's last line, marks the
	// handoff complete.
	HandoffMarker string `toml:"-"`
	// HandoffWindow is how long after a request marvel waits for the marker
	// before it escalates. Zero means DefaultShiftHandoffWindow.
	HandoffWindow time.Duration `toml:"-"`
	// HandoffRepeatFlat and HandoffRepeatCeiling shape how an escalated
	// request's notices back off (marvel#1381): the escalation and this many
	// repeats go one window apart, then the gap doubles up to the ceiling. Zero
	// means DefaultShiftRepeatFlat and DefaultShiftRepeatCeiling.
	HandoffRepeatFlat    int           `toml:"-"`
	HandoffRepeatCeiling time.Duration `toml:"-"`
	// HandoffVia names how a seat that cannot write a file hands off. Empty
	// means the seat writes the declared file itself; ShiftHandoffViaTool means
	// it calls the submit_handoff tool and marvel writes the file for it
	// (docs/design/read-only-seat-handoff.md).
	HandoffVia string `toml:"-"`
}

// ShiftHandoffViaTool is the one value handoff_via takes.
const ShiftHandoffViaTool = "tool"

// ShiftCondition is one entry of a shift policy's list.
type ShiftCondition struct {
	On             string
	HeadroomTokens int
	// MaxAge, QuietFor and MaxDefer apply to ShiftTriggerMaxAge. A zero
	// QuietFor means DefaultShiftAskPause and a zero MaxDefer its default.
	MaxAge   time.Duration
	QuietFor time.Duration
	MaxDefer time.Duration
}

// Conditions returns the policy's list, reading the single form of a policy
// written before the list existed as a list of one.
func (p *ShiftPolicy) Conditions() []ShiftCondition {
	if p == nil {
		return nil
	}
	if len(p.Any) > 0 {
		return p.Any
	}
	if p.On == "" {
		return nil
	}
	return []ShiftCondition{{On: p.On, HeadroomTokens: p.HeadroomTokens}}
}

// HandoffWindowOrDefault returns the request window, defaulted.
func (p *ShiftPolicy) HandoffWindowOrDefault() time.Duration {
	if p == nil || p.HandoffWindow <= 0 {
		return DefaultShiftHandoffWindow
	}
	return p.HandoffWindow
}

// HandoffRepeatFlatOrDefault returns the number of flat repeats, defaulted.
func (p *ShiftPolicy) HandoffRepeatFlatOrDefault() int {
	if p == nil || p.HandoffRepeatFlat <= 0 {
		return DefaultShiftRepeatFlat
	}
	return p.HandoffRepeatFlat
}

// HandoffRepeatCeilingOrDefault returns the longest repeat gap, defaulted.
func (p *ShiftPolicy) HandoffRepeatCeilingOrDefault() time.Duration {
	if p == nil || p.HandoffRepeatCeiling <= 0 {
		return DefaultShiftRepeatCeiling
	}
	return p.HandoffRepeatCeiling
}

// HandoffRepeatGap is how long after the delivered-th send of an escalated
// request the next one is due. The escalation and the flat repeats go one
// handoff window apart; after that the gap doubles with each send, up to the
// ceiling. A window longer than the ceiling is never shortened. The supervisor
// stays told for as long as the request stands, without a request nobody
// decides sending once a window for days.
func (p *ShiftPolicy) HandoffRepeatGap(delivered int) time.Duration {
	window := p.HandoffWindowOrDefault()
	ceiling := max(p.HandoffRepeatCeilingOrDefault(), window)
	gap := window
	for i := p.HandoffRepeatFlatOrDefault(); i < delivered && gap < ceiling; i++ {
		gap *= 2
	}
	return min(gap, ceiling)
}

// PredecessorEnv and HandoffRequestedAtEnv carry a successor's lineage into
// its environment (design D5 item 4). Each is set only when it has a value:
// absent PredecessorEnv means a first spawn.
const (
	PredecessorEnv        = "MARVEL_PREDECESSOR"
	HandoffRequestedAtEnv = "MARVEL_HANDOFF_REQUESTED_AT"
	// DirectorStartEnv names the variable director reads to choose where a new
	// durable starts, and DirectorStartHead is the one value marvel passes.
	DirectorStartEnv  = "DIRECTOR_START"
	DirectorStartHead = "head"
	// HandoffPathEnv is the handoff file marvel watches for the seat's role,
	// {session} filled in, set only when the role declares a handoff. A seat
	// that writes on its own threshold, before any notice, finds the path here
	// and not in role text.
	HandoffPathEnv = "MARVEL_HANDOFF_PATH"
)

// HandoffFile identifies one version of a handoff file.
type HandoffFile struct {
	Dev, Ino      uint64
	Size, ModNano int64
}

// ShiftRequest is a pending handoff request on one role: marvel asked a seat
// past its max age for a handoff and is waiting for the marker (design D5).
// It is per seat: Team.ShiftRequests is keyed by the session key, and a role
// may hold several (docs/design/per-seat-replace.md D8).
// Status, not spec. It persists with the team so a daemon restart inside the
// window resumes it.
type ShiftRequest struct {
	// Session is the key of the session asked.
	Session string
	// Role is the session's role, kept so a request for a seat that is gone
	// can still be released against its role.
	Role string
	// Replace marks a manual request made by `marvel shift --session`: its
	// marker starts a per-seat replacement, where a manual request without it
	// starts a role shift. Automatic causes always replace one seat.
	Replace bool
	// Cause names the condition that fired: ShiftTriggerMaxAge or
	// ShiftTriggerContextPressure. Both are set from the condition in
	// Controller.requestHandoff.
	Cause string
	// RequestedAt is when the notice was sent.
	RequestedAt time.Time
	// NoticeUndelivered is why the notice never reached the seat, empty when
	// it did. It is kept on the request, not only in the event that reported
	// the refusal, because that ring wraps and empties on a restart, and the
	// escalation must still say the seat may never have been asked.
	NoticeUndelivered string
	// DirError is why marvel could not create the handoff file's directory
	// when it asked, empty when it could or had no path to create. It is kept
	// on the request for the same reason as NoticeUndelivered: the escalation
	// must still name the cause after the event ring is gone (marvel#608).
	DirError string
	// DirDev and DirIno identify the handoff file's directory as it was when
	// marvel asked (device and inode, zero when it could not be read). A
	// handoff.put writes only into a directory that still has this identity,
	// so a swap of the directory or of an ancestor after the request is
	// refused instead of followed (docs/design/read-only-seat-handoff.md,
	// section 2).
	DirDev, DirIno uint64
	// HandoffWritten is set on a failover request once its marker was read.
	HandoffWritten bool `json:",omitempty"`
	// AskedHandoff and AskedMarker are the declaration a failover request was
	// asked under, and AskedOver the file already at its path then, zero for
	// none. Superseded is set once the declaration changes: the request is
	// then answered by nothing until the seat is asked again.
	AskedHandoff string      `json:",omitempty"`
	AskedMarker  string      `json:",omitempty"`
	AskedOver    HandoffFile `json:",omitzero"`
	Superseded   bool        `json:",omitempty"`
	// PutAt is when the daemon wrote the seat's handoff for a handoff.put, zero
	// until then. The daemon's receipt, not a seat's report, is what it records.
	PutAt time.Time
	// DeliveredCount is how many escalation envelopes marvel has published to
	// the team's supervisor for this request, and LastDeliveredAt when the last
	// one went. They are written in the store update that records a send, so a
	// daemon restart sends again only at the next window boundary
	// (docs/design/handoff-missing-delivery.md, H4).
	DeliveredCount  int
	LastDeliveredAt time.Time
	// LastDeliveryQueued records that the last send went out while the
	// supervisor role had no live seat, so the first holder gets an immediate
	// send instead of waiting out a window.
	LastDeliveryQueued bool
	// DirectorSent is how many escalation notices marvel has published to the
	// director for this request, at most two: one at escalation and one when the
	// request is reported stuck. DirectorSentAt is when the last one went.
	DirectorSent   int
	DirectorSentAt time.Time
	// Escalated is set once the window expired with no marker and marvel
	// emitted shift.handoff-missing. From then on the team's supervisor
	// decides; marvel neither re-requests nor shifts on its own.
	Escalated bool
	// EscalatedAt is when Escalated was set, zero until then. It is stored with
	// the request, so it survives a restart.
	EscalatedAt time.Time
}

// Replacement is one standing per-seat replacement: the seat being replaced,
// the successor whose name was chosen before it was created, why, and when it
// began. The entry is written before the successor exists and clears only when
// the predecessor's row is gone (docs/design/per-seat-replace.md D2).
type Replacement struct {
	// Predecessor and Successor are session keys.
	Predecessor string
	Successor   string
	// Cause is max-age, context-pressure, operator or health-restart; Reason is
	// marker, operator or unhealthy.
	Cause  string
	Reason string
	// Role is the role both seats belong to.
	Role      string
	StartedAt time.Time
	// HandoffRequestedAt is when the predecessor was asked for its handoff,
	// zero when it was not asked. A recreated successor carries it, as the
	// first one did (MARVEL_HANDOFF_REQUESTED_AT).
	HandoffRequestedAt time.Time
}

// ViewNotice is the told-or-not state of one seat's view. A refresh that moves
// the view sets Commit and replaces any notice not yet delivered, so a seat busy
// through three refreshes is told once, about the latest. It persists with the
// team so a restart neither forgets an undelivered notice nor starts a grace
// early.
type ViewNotice struct {
	// Commit is the commit the latest notice names. The notice is pending while
	// it differs from DeliveredCommit.
	Commit string
	// Path is the view's cur path the notice tells the seat to cd to again.
	Path string
	// PendingSince is when the oldest undelivered move happened. It bounds the
	// deferral: the notice is sent at max_defer from here however busy the seat.
	PendingSince time.Time
	// Undelivered is why the last attempt did not reach the seat, empty when
	// none failed.
	Undelivered string
	// DeliveredCommit and DeliveredAt record the notice that reached the seat.
	// A view that leaves DeliveredCommit and returns to it owes no new notice, so
	// the return sets DeliveredAt to the time of the return: the seat is told
	// about this commit, and the grace runs from the next quiet.
	DeliveredCommit string
	DeliveredAt     time.Time
	// GraceStart is the first time the pane was observed quiet after
	// DeliveredAt, which is when the re-entry grace starts. A notice delivered
	// mid-turn waits for the next quiet. Zero until then.
	GraceStart time.Time
	// Superseded lists the trees swapped out and still readable, oldest first.
	// A tree joins it when its view moves on and leaves it when it is sealed or
	// the view returns to it (docs/design/readonly-view.md section 6).
	Superseded []string
	// Sealed lists the trees marvel has hollowed and sealed. They stay on disk
	// as a directory skeleton until teardown.
	Sealed []string
}

// Pending reports whether the notice has not been delivered yet.
func (n ViewNotice) Pending() bool { return n.Commit != "" && n.Commit != n.DeliveredCommit }

// ShiftPhase represents the current phase of a shift operation.
type ShiftPhase string

const (
	ShiftNone      ShiftPhase = ""
	ShiftLaunching ShiftPhase = "launching"
	// ShiftChecking is a shift that has not yet had a verdict for every role
	// it names. No role that names a definition is touched before every such
	// role has its verdict; a role without one is repaired as usual, at the
	// old generation.
	ShiftChecking ShiftPhase = "checking"
	ShiftDraining ShiftPhase = "draining"
)

// ShiftState tracks an in-progress shift operation on a team.
type ShiftState struct {
	Phase         ShiftPhase
	OldGeneration int64
	RoleIndex     int      // index into Roles (shift order)
	Roles         []string // role names in shift order (supervisor last)
	StartedAt     time.Time
	// Drained counts, per role name, the old-generation sessions this shift
	// actually deleted while draining that role. It lets shiftDrain tell a
	// completed drain (Drained[role] > 0) from advancing through a role
	// whose old generation was already empty (Drained[role] == 0), which
	// len(oldGen)==0 alone cannot. Status, not spec — same treatment as the
	// rest of ShiftState (the whole field is toml:"-" on Team); it persists
	// to bolt with the shift and resets to nil when the shift clears. See
	// aae-orc-094e.
	Drained map[string]int
	// HandoffRequests carries, per session key, the handoff request marvel made
	// of a departing seat, so that seat's successor can be told when
	// (MARVEL_HANDOFF_REQUESTED_AT). Moved here from Team.ShiftRequests when
	// the shift starts; clears with the shift.
	HandoffRequests map[string]ShiftRequest
	// Checked is the verdict on each role while the shift is checking: true
	// for one that may start.
	Checked map[string]bool `json:",omitempty"`
}

// Team declares desired state: a cohesive unit of agents with heterogeneous roles.
type Team struct {
	// UnknownKeys names the stored team keys, with their paths, that this
	// release does not know.
	UnknownKeys []string `toml:"-" json:"-"`
	extra       []extraKey
	Name        string `toml:"name"`
	Workspace   string `toml:"workspace"`
	Roles       []Role `toml:"role"`
	// WorkDir is where the team's sessions run unless a role declares its
	// own; empty means the workspace root. Absolute once applied.
	WorkDir string `toml:"workdir,omitempty"`
	// WorkDirSource says where WorkDir came from when it was not declared:
	// "legacy" is the daemon's cwd, stamped once by the v1 to v2 store
	// migration so a team that had no root keeps its place
	// (docs/design/seat-bootstrap.md section 3). Empty for a declared WorkDir.
	WorkDirSource string `toml:"workdir_source,omitempty"`
	// Budget is the team's declared resource ceiling. The zero value
	// declares no gate, which is every manifest written before this field
	// existed. See budget.go and aae-orc-qiay.
	Budget Budget `toml:"budget,omitempty"`
	// ResumeOnBoot is the team's resume-on-boot setting, the default for its
	// roles; nil reads the cluster's (docs/design/resume-on-boot.md section 2.5).
	ResumeOnBoot *bool      `toml:"resume_on_boot,omitempty"`
	Generation   int64      `toml:"-"`
	Shift        ShiftState `toml:"-"`
	// ShiftRequests holds the pending handoff requests, keyed by session key.
	// Status, not spec, persisted like Shift. See ShiftRequest.
	ShiftRequests map[string]ShiftRequest `toml:"-"`
	// BusRefusals holds the open refused-credential episode per role name, if
	// any (marvel#1730). Status, not spec, persisted like ShiftRequests.
	BusRefusals map[string]BusRefusal `toml:"-"`
	// Replacements holds the standing per-seat replacements, keyed by the
	// predecessor's session key (docs/design/per-seat-replace.md D2). Status,
	// not spec, persisted like ShiftRequests, so a restart resumes each one.
	Replacements map[string]Replacement `toml:"-"`
	// ViewNotices holds, per "<session key>/<view name>", the notice that the
	// view moved: pending until delivered, then the delivery time and the start
	// of the re-entry grace. Status, not spec, persisted like ShiftRequests
	// (docs/design/readonly-view.md section 5). See ViewNotice.
	ViewNotices map[string]ViewNotice `toml:"-"`
	// Admission is the standing admission condition the reconciler
	// recomputes each tick. Status, not spec — same treatment as Shift.
	Admission AdmissionState `toml:"-"`
	// ConvergencePosture is the team's runtime stance on COLD convergence
	// toward desired. Status, not spec (toml:"-", same as Shift/Admission):
	// an operator never declares it in a manifest; the daemon sets it at start
	// from what adoption found, and `marvel converge` flips it. Read it through
	// Posture(), which normalizes the zero value to the safe default.
	// See question-convergence-posture, aae-orc-rwiw / cxdf.
	ConvergencePosture ConvergencePosture `toml:"-"`
	// PostureSource and PostureSetAt record which writer set the posture and
	// when. Status, not spec, persisted with the team. Empty and zero for a
	// team written before the fields existed.
	PostureSource PostureSource `toml:"-"`
	PostureSetAt  time.Time     `toml:"-"`
	// PriorPosture is the posture, source and time that the start-time
	// derivation overwrote. It is kept across further cold starts and cleared by
	// the next non-start writer (docs/design/resume-on-boot.md section 2.1,
	// RB2). Status, not spec. Nil when nothing was overwritten.
	PriorPosture *PriorPosture `toml:"-"`
	// BootWithheld lists the roles a resume on boot left out: those whose
	// effective resume_on_boot is off in a team that resumed. A listed role is
	// withheld from cold spawn and from firing until the next operator posture
	// write (apply, converge or wake) clears the list (docs/design/resume-on-boot.md
	// section 2.5, RB9). Status, not spec.
	// A hold does not clear it, because a hold starts nothing.
	BootWithheld []string `toml:"-"`
	// Claims records which manifest sources have applied this team. nil means
	// the team predates claims, or was last applied by a client that sent no
	// source: it is never pruned (docs/design/work-prune.md section 3.2).
	Claims *TeamClaims `toml:"-"`
	// Pruning is set while a prune removes the team: every role's desired
	// count reads 0 and the team starts no shift. An apply that names the team
	// clears it (docs/design/work-prune.md section 5).
	Pruning *TeamPruning `toml:"-"`
	// Retiring holds the seats being removed with a handoff ask, keyed by
	// session key (docs/design/work-prune.md section 6). Status, persisted, so
	// a daemon restart inside the window resumes each one. A retiring seat is
	// not counted as actual for its role.
	Retiring map[string]RetireRequest `toml:"-"`
	// Hibernate is the team's hibernate mark, nil when it has none. Status,
	// not spec (toml:"-", as Pruning): apply never sets or clears it, only
	// hibernate and wake do (docs/design/fleet-hibernate.md sections 4 and 6).
	Hibernate *HibernateMark `toml:"-"`
	// HibernateRequests holds the open handoff requests of a hibernate, keyed
	// by session key, one per seat, so a role with several replicas signs off
	// all at once under one window. It is separate from ShiftRequests, which is
	// keyed by role name and read by the shift triggers. Status, persisted like
	// ShiftRequests, so a restart inside the window resumes each one.
	HibernateRequests map[string]ShiftRequest `toml:"-"`
	CreatedAt         time.Time
	// The library keys, empty on anything that names no definition.
	Company string `toml:"company,omitempty" json:",omitempty"`
	Recipes string `toml:"recipes,omitempty" json:",omitempty"`
}

// RetireRequest is one seat's pending retirement: when it was asked, for how
// long it may take, and where it was asked to write its handoff.
type RetireRequest struct {
	// Session is the key of the session asked.
	Session string
	// Role is the session's role, kept here because a dropped role is gone
	// from the team's roles by the time its seats are retired.
	Role string
	// RequestedAt is when the notice was sent, and Window how long the seat
	// has from then.
	RequestedAt time.Time
	Window      time.Duration
	// Path and Marker are the handoff file and its terminal line, empty when
	// the role declares no handoff: the window is then a plain grace.
	Path   string
	Marker string
	// NoticeUndelivered and DirError are as on ShiftRequest: why the notice
	// never reached the seat, and why the handoff directory could not be made.
	NoticeUndelivered string
	DirError          string
	// DirDev and DirIno identify the handoff directory as it was when marvel
	// asked, for handoff.put, as on ShiftRequest.
	DirDev uint64
	DirIno uint64
	// PutAt is when a handoff.put for this request was accepted.
	PutAt time.Time
}

// AsShiftRequest is the request in the shape handoff.put writes against: the
// same session, time and directory identity.
func (r RetireRequest) AsShiftRequest() ShiftRequest {
	return ShiftRequest{Session: r.Session, RequestedAt: r.RequestedAt, DirDev: r.DirDev, DirIno: r.DirIno}
}

// TeamPruning records which manifest source's prune marked a team, and when.
// Status, not spec, persisted with the team.
type TeamPruning struct {
	Source string
	At     time.Time
}

// TeamClaims is the owner record of a team: the manifest sources that applied
// it. Status, not spec, persisted with the team.
type TeamClaims struct {
	// Sources maps a manifest source ("<host>:<path>") to the time it last
	// applied this team.
	Sources map[string]time.Time
	// ReleasedBy is the source whose apply removed the last claim, and
	// ReleasedAt when. Set only when Sources becomes empty.
	ReleasedBy string
	ReleasedAt time.Time
}

// ConvergencePosture is a team's runtime stance on cold convergence toward its
// desired replica count (question-convergence-posture, aae-orc-rwiw). It is
// status, not spec: an operator never declares it in a manifest, the daemon
// sets it at start from what adoption found, and `marvel converge` flips it. It
// is JSON-persisted with the rest of the Team so `describe` can report it, but
// the daemon re-derives it from live presence on every start (see
// team.Controller.InitConvergencePosture), so a persisted value never
// authorizes a cold spawn on its own — the money-safety guarantee for
// aae-orc-cxdf, where a daemon start rehydrated stale desired state and spawned
// a fleet nobody asked for.
type ConvergencePosture string

const (
	// PostureHold withholds COLD convergence: a team with no live presence
	// does not spawn toward desired until an explicit converge. This is the
	// default — "hold at the start line" — and the zero value ("") normalizes
	// to it via Team.Posture, so a team record written before this field
	// existed reads as held.
	PostureHold ConvergencePosture = "hold"
	// PostureConverge spawns toward desired: the operator's go-line, and the
	// stance a team with surviving panes is given at start so its steady-state
	// maintenance (crash-loop restarts, replica top-ups) is never suppressed.
	PostureConverge ConvergencePosture = "converge"
)

// PostureSource records which writer last set a team's convergence posture
// (docs/design/resume-on-boot.md section 2.1, RB1). Status, not spec.
type PostureSource string

const (
	// PostureSourceOperator: apply, converge, hold or wake.
	PostureSourceOperator PostureSource = "operator"
	// PostureSourceStart: the start-time derivation from live panes.
	PostureSourceStart PostureSource = "start"
	// PostureSourceBoot: resume on boot. Declared by RB1; nothing writes it
	// until the boot decision lands. That writer (RB6) must clear
	// Team.PriorPosture, because it is a non-start writer (docs/design/
	// resume-on-boot.md section 2.1).
	PostureSourceBoot PostureSource = "boot"
)

// PriorPosture records a posture that a start-time derivation overwrote
// (RB2). A second start reads it, so a team that was running keeps that fact
// after a first cold start has written hold.
//
// A team written before RB1 has no posture source, so the record it leaves
// carries an empty Source. RB5 decides how to read that: a prior with an empty
// source is not an operator record and does not match one by name.
type PriorPosture struct {
	Posture ConvergencePosture `json:"posture"`
	Source  PostureSource      `json:"source"`
	SetAt   time.Time          `json:"set_at"`
}

// DesiredReplicas is how many seats of role r the team wants: the declared
// count, or 0 while the team is being pruned. Read desired through it, never
// from Replicas directly.
func (t *Team) DesiredReplicas(r *Role) int {
	if t.Pruning != nil {
		return 0
	}
	return r.Replicas
}

// Posture returns the team's convergence posture, normalizing the zero value
// (an unset field — a team record written before the field existed, or one the
// daemon has not yet initialized) to the safe default PostureHold. Only an
// explicit PostureConverge reads as converge; anything else holds. This
// asymmetry is deliberate: a garbled or absent value must never authorize a
// cold spawn.
func (t *Team) Posture() ConvergencePosture {
	if t.ConvergencePosture == PostureConverge {
		return PostureConverge
	}
	return PostureHold
}

// Endpoint is a stable name for a session role (service equivalent).
type Endpoint struct {
	Name      string `toml:"name"`
	Workspace string `toml:"workspace"`
	Team      string `toml:"team"`
}

// Host represents the local machine (node equivalent).
type Host struct {
	Name   string
	Status string
}

// Policy is a named Claude Code settings fragment marvel projects into a
// per-session file (the ConfigMap equivalent in the finding-024 model).
// It is the contract half only: Settings is written verbatim as JSON to
// the file the harness reads (permissions.allow/deny, hooks, and the rest
// of the Claude Code settings surface). Marvel owns the truth and does not
// interpret the contents. The sandbox half (a sandbox-tool profile) is a
// separate resource parked with aae-orc-10x; tamper-proofing the projected
// file is aae-orc-wbqi. Scoped to a workspace and referenced by a Role's
// Policy field.
type Policy struct {
	Name      string `toml:"name"`
	Workspace string `toml:"-"`
	// Version is an operator-facing label (e.g. "1.2"). Marvel does not
	// resolve on it today — it rides along for observability and future
	// pinning.
	Version string `toml:"version,omitempty"`
	// Settings is the Claude Code settings fragment, written verbatim as
	// JSON. It is map[string]any because marvel is a pass-through for a
	// third party's schema (Claude Code's), not an owner of it — pinning a
	// Go struct here would couple marvel's releases to Claude Code's
	// settings schema for no gain.
	Settings map[string]any `toml:"-"`
	// SettingsFile is a path to a JSON settings file read verbatim at each
	// projection, in place of Settings. Marvel interprets nothing in it.
	SettingsFile string    `toml:"-"`
	CreatedAt    time.Time `toml:"-"`
}

// CredentialKind is the closed set of credential kinds marvel can hold.
type CredentialKind string

const (
	// CredentialNATSNKeySeed is a NATS NKey seed for the bus. It is the first
	// and, today, only kind.
	CredentialNATSNKeySeed CredentialKind = "nats-nkey-seed"

	// CredentialSeatSecret is a value a seat receives at spawn when its role
	// declares the need (seat_secrets), such as the bd dolt password. The daemon
	// moves it from its own environment into memory at start. It never reaches
	// the get or list surface, is never revealed, and is handed to a pane only
	// through a FIFO that pane reads once (docs/design/seat-env-and-seat-secrets.md).
	CredentialSeatSecret CredentialKind = "seat-secret"
)

// CredentialKinds lists every credential kind marvel can hold. A test over
// this list fails until each new kind has a written carry decision in the
// daemon's reexec handoff (aae-orc-4h9xp).
func CredentialKinds() []CredentialKind {
	return []CredentialKind{CredentialNATSNKeySeed, CredentialSeatSecret}
}

// ValidCredentialKind reports whether k is a known credential kind.
func ValidCredentialKind(k CredentialKind) bool {
	return slices.Contains(CredentialKinds(), k)
}

// Credential is a bus credential the daemon holds for a broker or agent to
// consume, never for a session. It is transient: Persist is always false, so
// the bolt layer never writes it and a daemon restart drops it (the enroller
// pushes it again, brief 9 S4). Value is memory-only: it is never serialized
// (json:"-"), never logged, and is zeroed on delete, and revealing it over the
// wire is a separate local-socket-only path (brief 9 S3), never the
// get/describe surface. Custody stays inside the ADR-009 boundary, since the
// daemon can drop and re-request it: this is issuance, not third-party bearer
// custody.
type Credential struct {
	// Name is the credential's key, daemon-global (not workspace-scoped).
	Name string `json:"name"`
	// Kind is a closed set; nats-nkey-seed is the first and only today.
	Kind CredentialKind `json:"kind"`
	// Audience names who the credential is for, such as the hub or a cluster.
	Audience string `json:"audience,omitempty"`
	// Binding is a display of the hub grant this credential carries, for the
	// operator to read; marvel does not interpret it.
	Binding string `json:"binding,omitempty"`
	// IssuedAt is when the credential was put (UTC).
	IssuedAt time.Time `json:"issued_at"`
	// IssuedBy is the fingerprint of the key that pushed it.
	IssuedBy string `json:"issued_by,omitempty"`
	// Persist is always false: credentials are transient and never written to
	// bolt. The field records the invariant beside the data it governs.
	Persist bool `json:"persist"`
	// Value is the secret material, held in memory only. It is never
	// serialized (json:"-"), never logged, and is zeroed on delete. Reveal is
	// a separate local-socket-only path (brief 9 S3).
	Value []byte `json:"-"`
	// Bytes is the length of Value, for a bus seed only. A seed has a fixed
	// form, so its length says nothing about it. A seat secret can be a short
	// password, whose length narrows it, so it carries none. The read surface
	// fills the field from Value when it copies the record, and nothing stores
	// it.
	Bytes int `json:"bytes,omitempty"`
}

// Key returns the namespaced key for a resource.
func (w *Workspace) Key() string { return w.Name }
func (s *Session) Key() string   { return fmt.Sprintf("%s/%s", s.Workspace, s.Name) }

// AgeAt is the session's age at now with the time a fleet suspend held it
// still taken out. A negative PausedTotal counts as none, and the age is never
// below zero.
func (s *Session) AgeAt(now time.Time) time.Duration {
	age := now.Sub(s.CreatedAt)
	if s.PausedTotal > 0 {
		age -= s.PausedTotal
	}
	return max(age, 0)
}
func (t *Team) Key() string       { return fmt.Sprintf("%s/%s", t.Workspace, t.Name) }
func (e *Endpoint) Key() string   { return fmt.Sprintf("%s/%s", e.Workspace, e.Name) }
func (p *Policy) Key() string     { return fmt.Sprintf("%s/%s", p.Workspace, p.Name) }
func (c *Credential) Key() string { return c.Name }

// HarnessState is one watchdog verdict on a session's pane. State is
// "logged-out" only at high confidence; a low-confidence match is kept as
// "unknown" so describe can show it while HEALTH stays silent. Evidence is the
// matched pattern's fixed rows with each variable span masked; no captured row
// is stored anywhere (section 5).
type HarnessState struct {
	State          string `json:"state"`
	Confidence     string `json:"confidence"`
	Harness        string `json:"harness"`
	HarnessVersion string `json:"harness_version,omitempty"`
	PatternID      string `json:"pattern_id"`
	PatternVersion int    `json:"pattern_version"`
	PatternFor     string `json:"pattern_for,omitempty"`
	// Reason says why a parked seat is waiting: trust, permission, update or
	// other. It is set on the parked state only.
	Reason string `json:"reason,omitempty"`
	// Covered lists the harness versions that have at least one passing
	// pattern. It is set on the two coverage states only.
	Covered    []string  `json:"covered,omitempty"`
	PaneWidth  int       `json:"pane_width,omitempty"`
	Evidence   []string  `json:"evidence,omitempty"`
	CapturedAt time.Time `json:"captured_at"`
	// ContextAt is the session's WorkAt when this was seen (the name is kept for
	// stored records). A later WorkAt means the seat did work, which clears the state.
	ContextAt time.Time `json:"context_at,omitempty"`
	// Source says which reader set the state: HarnessSourcePane or
	// HarnessSourceTranscript. Empty reads as pane, so a record written before
	// the field existed stays what it was.
	Source string `json:"source,omitempty"`
}

// The readers that set a HarnessState.
const (
	HarnessSourcePane       = "pane"
	HarnessSourceTranscript = "transcript"
)

// HarnessStateLoggedOut is the state a matched logged-out screen sets.
const HarnessStateLoggedOut = "logged-out"

// HarnessStateParked is the state a matched prompt screen sets: the seat is
// waiting for a person at a trust, permission or update dialog. The watchdog
// only reads it; it never answers the prompt (docs/design/seat-bootstrap.md
// section 5b).
const HarnessStateParked = "parked"

// SessionSpend is the spend-only slice of a session's context reading: the
// cumulative output and prompt tokens and the output-token rate. The usage
// accountant writes it for a seat whose feed carries spend and no occupancy
// (a running-total feed such as codex's), where publishing a whole reading
// would stamp an occupancy source and a 0% level that were never measured.
type SessionSpend struct {
	Out          *int
	PromptTokens *int
	// Fresh, CacheRead and CacheWrite are SessionContext.SpendFresh,
	// SpendCacheRead and SpendCacheWrite.
	Fresh, CacheRead, CacheWrite *int
	// Partial is SessionContext.SpendPartial.
	Partial bool
	// Tail is SessionContext.SpendTail.
	Tail    *SpendTail
	OutRate asof.Cell[float64]
}

// The two coverage states say the watchdog could not have matched this seat
// (docs/design/watchdog-control-and-uncovered.md section 4). They carry no
// confidence and no evidence, and only the version becoming covered, or the
// session ending, clears them.
const (
	// HarnessStateUncovered means the harness has patterns, but none for the
	// seat's version.
	HarnessStateUncovered = "uncovered"
	// HarnessStateControlFailed means the seat's version has patterns and every
	// one of them failed its control.
	HarnessStateControlFailed = "control-failed"
)

// ActiveTicks is what the tick ring says about a session, as `get sessions`
// turns it into ACTIVE% (docs/design/get-sessions-output.md section 4.4). It is
// counts and the window they were counted under, never a percentage: the CLI
// divides when it prints. The daemon fills it on read, so a daemon restart,
// which empties the ring, leaves it zero and the cell a dash.
type ActiveTicks struct {
	// Active and Total are the ticks in the last fifteen minutes that found the
	// session not quiet, and all of them.
	Active int `json:"active"`
	Total  int `json:"total"`
	// Window is the quiet window the ticks were judged under: the role's
	// activity_timeout, else the cluster's watchdog.window, else the default.
	Window time.Duration `json:"window"`
	// Observable is false for a session marvel has no activity channel for.
	Observable bool `json:"observable"`
	// Full is true once the ring has watched for the whole fifteen minutes.
	Full bool `json:"full"`
	// At is the time of the newest tick counted.
	At time.Time `json:"at"`
}

// The ways marvel's --setting-sources reached a launch command (marvel#748).
const (
	SettingSourcesArgv      = "argv"
	SettingSourcesShellText = "shell-text"
	// SettingSourcesNotRecorded is what describe says of a session record that
	// carries sources and no delivery.
	SettingSourcesNotRecorded = "delivery not recorded"
)

// SpendTail is the transcript reader's place in a seat's file.
type SpendTail struct {
	Offset int64  `json:"offset"`
	Inode  uint64 `json:"inode"`
}

// RoleResumesOnBoot reports whether role r of this team resumes on boot, given
// whether its cluster has the setting on (docs/design/resume-on-boot.md section
// 2.5). A cluster set off is a hard lock. On a cluster that is on, the most
// specific level wins: the role's own value, else the team's, else on.
func (t *Team) RoleResumesOnBoot(r *Role, clusterOn bool) bool {
	if !clusterOn {
		return false
	}
	if r != nil && r.ResumeOnBoot != nil {
		return *r.ResumeOnBoot
	}
	if t.ResumeOnBoot != nil {
		return *t.ResumeOnBoot
	}
	return true
}

// ResumesOnBoot reports whether any role of the team resumes on boot. A team
// whose roles are all off, or that has no roles, stays held.
func (t *Team) ResumesOnBoot(clusterOn bool) bool {
	for i := range t.Roles {
		if t.RoleResumesOnBoot(&t.Roles[i], clusterOn) {
			return true
		}
	}
	return false
}
