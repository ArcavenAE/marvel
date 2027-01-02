package daemonrpc

import (
	"time"

	"github.com/arcavenae/marvel/internal/events"
)

// The requests the daemon decodes, one type for each method that takes params.
// A client builds them and the daemon decodes them, so both name the same
// fields; the json tags are the wire, and a golden fixture under
// testdata/rpc pins each one (I-458 row 6).

// LogsParams asks for the tail of the daemon's in-memory log ring.
type LogsParams struct {
	N int `json:"n"` // number of lines; 0 or negative = unbounded (whole buffer)
}

// EventsParams asks for a filtered tail of the daemon's structured event ring.
type EventsParams struct {
	N           int    `json:"n"` // number of events; <=0 returns the whole ring
	Workspace   string `json:"workspace,omitempty"`
	Team        string `json:"team,omitempty"`
	Role        string `json:"role,omitempty"`
	Session     string `json:"session,omitempty"`
	Kind        string `json:"kind,omitempty"`
	MinSeverity string `json:"min_severity,omitempty"` // "" or "warning"
	// SinceSeq returns only events with Seq strictly greater than this
	// value, the follow-mode resume cursor. Zero means no cursor.
	SinceSeq uint64 `json:"since_seq,omitempty"`
}

// ApplyParams carries a manifest to apply.
type ApplyParams struct {
	ManifestData []byte `json:"manifest_data"`
	// WorkspaceRoot is the absolute root marvel work resolved from the
	// manifest file's directory. When present it replaces the manifest's own
	// root, so the manifest bytes are posted untouched
	// (docs/design/session-working-directory.md, decisions 2 and 3).
	WorkspaceRoot string `json:"workspace_root,omitempty"`
	// ManifestSource names where the manifest was applied from,
	// "<host>:<path>". The apply records it as the claim on every team the
	// file names; an older client sends none, and those teams take nil claims
	// (docs/design/work-prune.md section 3).
	ManifestSource string `json:"manifest_source,omitempty"`
	// Prune asks the apply to remove the teams this source put there and no
	// longer names, as the prune set computed after the apply stands
	// (docs/design/work-prune.md section 5).
	Prune bool `json:"prune,omitempty"`
}

// GetParams names the resource type to list.
type GetParams struct {
	ResourceType string `json:"resource_type"`
	// Composer asks for the COMPOSER column, which reads each seat's pane.
	Composer bool `json:"composer,omitempty"`
	// Account and SinceSeconds narrow get account-readings: Account keeps the
	// accounts whose key text contains it, SinceSeconds the readings no older
	// than that many seconds. Other resource types ignore both.
	Account      string `json:"account,omitempty"`
	SinceSeconds int64  `json:"since_seconds,omitempty"`
}

// DescribeParams names one resource to describe.
type DescribeParams struct {
	ResourceType string `json:"resource_type"`
	Name         string `json:"name"`
}

// DeleteParams names one resource to delete.
type DeleteParams struct {
	ResourceType string `json:"resource_type"`
	Name         string `json:"name"`
}

// ScaleParams sets one role's replica count.
type ScaleParams struct {
	TeamKey  string `json:"team_key"`
	Role     string `json:"role"`
	Replicas int    `json:"replicas"`
}

// ConvergeParams selects which team(s) to move and which way. An empty TeamKey
// targets every team (the daemon-wide go-line). Hold flips the posture the
// other way, back to the start line, for a future majordomo or an operator
// re-arming a team; the CLI exposes only the converge direction.
type ConvergeParams struct {
	TeamKey string `json:"team_key,omitempty"`
	Hold    bool   `json:"hold,omitempty"`
}

// RunParams starts a one-off session.
type RunParams struct {
	Workspace      string   `json:"workspace"`
	Team           string   `json:"team"`
	Role           string   `json:"role"`
	RuntimeCommand string   `json:"runtime_command"`
	RuntimeArgs    []string `json:"runtime_args"`
	Script         string   `json:"script"`
	// WorkDir is where the session runs, absolute, from marvel run --workdir or
	// the caller's cwd. WorkDirDefault says the caller did not name it.
	WorkDir        string `json:"workdir,omitempty"`
	WorkDirDefault bool   `json:"workdir_default,omitempty"`
	// Mode is "headless" or empty (interactive). Prompt is the request a
	// headless run carries. Env is merged over the constructed environment.
	// Name fixes the session name, so the key is predictable; empty keeps the
	// clock-derived name.
	Mode   string            `json:"mode,omitempty"`
	Prompt string            `json:"prompt,omitempty"`
	Env    map[string]string `json:"env,omitempty"`
	Name   string            `json:"name,omitempty"`
	// Task is the task key the session works on (a bd id or an ask id).
	Task string `json:"task,omitempty"`
}

// ShiftParams asks for a rolling shift of a team.
type ShiftParams struct {
	TeamKey string `json:"team_key"`
	Role    string `json:"role,omitempty"`
	// Session replaces this one seat, leaving its siblings running
	// (docs/design/per-seat-replace.md D10). It excludes Role.
	Session string `json:"session,omitempty"`
	// NoHandoff shifts without asking the seat for the handoff its role
	// declares (marvel#1447).
	NoHandoff bool `json:"no_handoff,omitempty"`
}

// ResetHealthParams clears one role's crash-loop state (RestartCount and
// backoff) without deleting the team. See aae-orc-fv3h.
type ResetHealthParams struct {
	TeamKey string `json:"team_key"` // workspace/team
	Role    string `json:"role"`
}

// InjectParams sends keystrokes to a session's pane (executive privilege).
type InjectParams struct {
	SessionKey string `json:"session_key"`
	Text       string `json:"text"`
	Literal    bool   `json:"literal"`
	Enter      bool   `json:"enter"`
	// Injector is what the CLI declares about itself: the seat it runs in
	// and the user. It is a claim, not a proof; the daemon records it beside
	// the transport it saw itself.
	Injector Injector `json:"injector,omitempty"`
	// Verify reads the composer after the keys are sent and reports whether
	// the effect was seen. Off by default.
	Verify bool `json:"verify,omitempty"`
	// Clear discards a staged draft before the text is sent, only where the
	// harness's composer is known and a clear is safe.
	Clear bool `json:"clear,omitempty"`
	// SettleMS is how long verification waits for a redraw. Zero means the
	// default.
	SettleMS int `json:"settle_ms,omitempty"`
	// AllowBareDigit lifts one refusal: text starting with 1, 2 or 3 sent to a claude pane the
	// capture cannot rule a usage-limit menu out of (marvel#559 part b). It does
	// not lift the refusal on a menu the matcher finds.
	AllowBareDigit bool `json:"allow_bare_digit,omitempty"`
	// Ring marks the inject as a ring: it writes the session's ring claim
	// before the keys go in and is refused while another ring holds it
	// (docs/design/marvel-watcher.md, section 11.2). Off by default; an inject
	// without it ignores the claim.
	Ring bool `json:"ring,omitempty"`
}

// CaptureParams reads a session's pane content.
type CaptureParams struct {
	SessionKey string `json:"session_key"`
	Start      *int   `json:"start,omitempty"`
	End        *int   `json:"end,omitempty"`
	// Repaint asks the program in the pane to redraw before the read, by
	// widening the pane's terminal one column and restoring it. Off by
	// default: a plain capture is what was last painted.
	Repaint bool `json:"repaint,omitempty"`
	// SettleMS is how long the nudge is held, and then how long to wait for the
	// restore's redraw before reading. Zero means the default.
	SettleMS int `json:"settle_ms,omitempty"`
	// Escapes keeps the pane's escape sequences (capture-pane -e), so a reader
	// can tell dim text from typed text. Off by default: the output is what it
	// was.
	Escapes bool `json:"escapes,omitempty"`
	// Composer returns the composer state the session's reader gives, beside
	// the content. It types nothing. Like Repaint it nudges the pane's size,
	// because reading the composer repaints first.
	Composer bool `json:"composer,omitempty"`
}

// StopParams selects how the daemon stops.
type StopParams struct {
	// Teardown selects agent destruction over detach: delete every
	// session and kill every workspace tmux session before exiting.
	// Default (false) detaches: agents keep running and the next
	// daemon start adopts them.
	Teardown bool `json:"teardown,omitempty"`
	// KeepBus leaves a managed nats-server running when the daemon exits,
	// so the next daemon adopts it and the agents' bus connections hold.
	// Ignored with Teardown, which ends the bus with everything else.
	KeepBus bool `json:"keep_bus,omitempty"`
}

// BackendVerifyParams names one session to verify, or every session when
// blank.
type BackendVerifyParams struct {
	Session string `json:"session"`
}

type CredentialPutParams struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Audience string `json:"audience,omitempty"`
	Binding  string `json:"binding,omitempty"`
	// Value is the secret material. It rides the local unix socket or an
	// SSH-encrypted mrvl:// channel; it is stored in memory, then zeroed here
	// once the store holds its own copy, and never logged.
	Value []byte `json:"value"`
}

type CredentialNameParams struct {
	Name string `json:"name"`
}

// HibernateParams is the request. Teams names the teams, All takes every team,
// Backend and ExceptBackend select roles by label, End names one seat to end
// without a handoff, DryRun counts what would be signed off, and Status reads
// where each team stands.
type HibernateParams struct {
	Teams         []string `json:"teams,omitempty"`
	All           bool     `json:"all,omitempty"`
	Backend       []string `json:"backend,omitempty"`
	ExceptBackend []string `json:"except_backend,omitempty"`
	End           string   `json:"end,omitempty"`
	DryRun        bool     `json:"dry_run,omitempty"`
	Status        bool     `json:"status,omitempty"`
}

// WakeParams is the wake request.
type WakeParams struct {
	Teams      []string `json:"teams,omitempty"`
	All        bool     `json:"all,omitempty"`
	SkipChecks []string `json:"skip_checks,omitempty"`
	Order      []string `json:"order,omitempty"`
}

// SuspendParams is what the CLI sends with suspend: its own pid, so the
// collector leaves it and its ancestors out.
type SuspendParams struct {
	CLIPid int `json:"cli_pid"`
}

type ViewRefreshParams struct {
	Session string `json:"session"`
	Name    string `json:"name"`
}

// ReexecParams is what `reexec` may carry. ExecPath names the binary to exec
// instead of the daemon's own path, which is how an upgrade under an install
// that keeps each version in its own directory (mise) reaches the new build:
// the client that was just installed names itself (marvel#592).
type ReexecParams struct {
	ExecPath string `json:"exec_path,omitempty"`
}

// ExposureVerbParams names one slot and one function, the shape of all three
// exposure verbs. Paths and Caster belong to add; Reason to void (marvel#945).
type ExposureVerbParams struct {
	Workspace string   `json:"workspace"`
	Team      string   `json:"team"`
	Role      string   `json:"role"`
	Function  string   `json:"function"`
	Paths     []string `json:"paths,omitempty"`
	Caster    string   `json:"caster,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// BusAuditParams names the record `marvel bus audit` reads.
type BusAuditParams struct {
	Seq uint64 `json:"seq"`
}

// Injector is the caller's own account of who it is.
type Injector struct {
	Session string `json:"session,omitempty"`
	User    string `json:"user,omitempty"`
}

// Filter is the event filter the params ask for.
func (p EventsParams) Filter() events.Filter {
	return events.Filter{
		Workspace:   p.Workspace,
		Team:        p.Team,
		Role:        p.Role,
		Session:     p.Session,
		Kind:        events.Kind(p.Kind),
		MinSeverity: events.Severity(p.MinSeverity),
		SinceSeq:    p.SinceSeq,
	}
}

// The results the daemon returns that the CLI decodes, where they carry only
// plain fields.

type LogsResult struct {
	Lines []string `json:"lines"`
}

// CredentialRevealResult carries a revealed secret value back to the local
// caller. Value marshals as base64 (encoding/json's []byte behavior), so it is
// binary-safe; the CLI decodes it and writes the raw bytes to stdout.
type CredentialRevealResult struct {
	Value []byte `json:"value"`
}

// SuspendResult is the answer to a suspend that held.
type SuspendResult struct {
	Suspended bool  `json:"suspended"`
	Seats     int   `json:"seats"`
	Gone      []int `json:"gone,omitempty"`
}

// ResumeResult is the answer to a resume that sent every SIGCONT. Gone are
// recorded pids whose process had exited or been replaced; StillStopped are
// pids that read stopped after their SIGCONT. Either makes the CLI exit
// partial, and neither keeps the record (design section 6: a seat that fails
// after resume is reported, never restarted).
type ResumeResult struct {
	Resumed      bool  `json:"resumed"`
	Gone         []int `json:"gone,omitempty"`
	StillStopped []int `json:"still_stopped,omitempty"`
}

// FailoverParams is the failover hold, release and clear request. Policy is
// "workspace/name". Account names an account instead of a policy, for hold and
// release. By is who set it, shown in get failovers.
type FailoverParams struct {
	Policy  string `json:"policy,omitempty"`
	Account string `json:"account,omitempty"`
	By      string `json:"by,omitempty"`
}

// Refusal codes carried in Response.Code.
const (
	CodeHeartbeatUnauthorized = "unauthorized"
	CodeHeartbeatRevoked      = "revoked"
	CodeHeartbeatStale        = "stale"
)

// SessionRevokeParams names the session whose token is revoked.
type SessionRevokeParams struct {
	SessionKey string `json:"session_key"`
}

// SessionRevokeResult is what a revoke reports. It never carries a token.
type SessionRevokeResult struct {
	SessionKey string    `json:"session_key"`
	Team       string    `json:"team"`
	IssuedAt   time.Time `json:"issued_at"`
	Generation int64     `json:"generation"`
	// State is the session's state at the revoke. NoReplace is why a shift
	// would not replace the seat, empty when it would.
	State     string `json:"state,omitempty"`
	NoReplace string `json:"no_replace,omitempty"`
}
