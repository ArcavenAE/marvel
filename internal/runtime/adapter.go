// Package runtime provides adapter interfaces and implementations for
// launching BYOA agent sessions. Each adapter knows how to construct the
// execution environment (command, args, env vars) for a specific runtime
// (forestage, bare claude CLI, or any generic command).
//
// A constructed environment can leak. Measured on Crush v0.88.1
// (finding-020): its server serves the client's entire process
// environment on GET /v1/workspaces, 76 entries including a database
// password, to any client of a host-shared socket. Environment
// construction is marvel's one built enforcement locus, so a harness that
// republishes it turns the enforcement surface into a disclosure surface.
// Adapters put identity, paths and flags in the environment; secrets
// belong somewhere a harness cannot serialize.
//
// No Crush adapter exists yet. When one is written it needs
// CRUSH_DISABLE_PROVIDER_AUTO_UPDATE=1 unconditionally, because without
// it every spawned session rewrites the host-global provider cache, and
// CRUSH_GLOBAL_DATA does not contain that write. Relocating
// CRUSH_GLOBAL_DATA is safe (caches and model selections);
// CRUSH_GLOBAL_CONFIG is the operator's credential store and is not.
//
// It also needs a stated position on crushrc. Crush executes a project
// directory's .crushrc as bash at config load, ahead of any permission
// list, and marvel workspaces are checkouts of arbitrary repositories.
// Measured firing on `crush run` with no trust prompt (finding-020 §9).
//
// Identity stamping: baseEnv sets BEADS_ACTOR for every session, so a
// marvel-managed agent writes the beads tracker as itself rather than
// as the human default. The spawner stamps attribution because a
// harness cannot derive its own identity from inside the pane (orc
// finding-123; callbook findings 005 and 006). The per-session value
// also beats any machine-global BEADS_ACTOR the pane would inherit
// from the operator's shell, which is the point: per-agent identity
// over one shared name.
package runtime

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/seaturi"
)

// DefinitionLaunch is what a definition and recipe add to a launch.
type DefinitionLaunch struct {
	// Command is empty for the role's own.
	Command string
	Args    []string
	Env     map[string]string
	Unset   []string
	// PromptFile holds the one system prompt, MCPFile the servers; both are
	// marvel's own files. MCPFile is empty when the recipe declares none.
	PromptFile   string
	PromptSha256 string
	MCPFile      string
	StrictMCP    bool
}

// LaunchContext holds the information an adapter needs to construct the
// execution environment for a session.
type LaunchContext struct {
	// Definition is the launch a role's definition and recipe make, nil for
	// any other role. An adapter applies all of it or returns an error.
	Definition *DefinitionLaunch
	Session    *api.Session
	Role       *api.Role
	Team       *api.Team
	Workspace  *api.Workspace
	SocketPath string
	// Cluster is the first segment of the seat URI (aae-orc-2pss4): the daemon's
	// own cluster entry name.
	Cluster string
	// TokenFile is the file holding this launch's heartbeat token, set by the
	// session manager for an adapter that implements TokenFileCapable. Empty
	// means the token travels in the environment.
	TokenFile string
	// Events receives an event an adapter's seed step records, such as the
	// folder trust a codex seat was given. Nil is safe.
	Events events.Emitter
	// ViewsDir is the directory the session views live under
	// (<state>/views). Empty means no view can be present.
	ViewsDir string
	// BusURL, BusUser, and BusPassword come from the cluster's bus section
	// (brief 10 section 4, aae-orc-1qyo3). BusURL alone means an adopted
	// broker with no authorization; the shim then connects anonymously, as
	// it does today. User and password are the team credential the daemon
	// minted into the broker's authorization file; per-session users are a
	// follow-on on the same seam.
	BusURL string
	// CredentialHelper is the path of the helper a seat runs to get a
	// short-lived token from the credential broker. Empty when the cluster
	// runs no broker. It is a pointer: no token rides in the environment.
	CredentialHelper string
	BusUser          string
	BusPassword      string
	// BusPasswordFile is the private file holding BusPassword, set by the
	// session manager before the launch is built (as TokenFile is). When set
	// the environment carries this path in DIRECTOR_NATS_PASS_FILE and no
	// password value, so an adapter that names the environment's variables
	// (codex's env_vars) names the ones the seat will have.
	BusPasswordFile string
	// GlobalRole is the global role the role holds on this cluster, resolved
	// by config.ResolvedGlobalRole through the bus provider: "supervisor", or
	// empty for none. It rides to the seat as DIRECTOR_GLOBAL_ROLE.
	GlobalRole string
	// StreamPath is a sink the session manager created for this launch —
	// a FIFO the harness's structured output can be redirected into.
	// Empty means marvel is not observing this session's stream, either
	// because the adapter declined SupportsStream or because the manager
	// has no sink directory. An adapter that finds it empty must produce
	// a working command anyway.
	StreamPath string
	// HarnessSessionID is the session id marvel assigned this launch, for
	// an adapter that implements SessionIDAssigner. The session manager
	// mints it per launch and records it on the session before Prepare, so
	// the value the harness is told is the value marvel kept.
	//
	// Empty means this launch carries no assigned id, either because the
	// adapter does not implement SessionIDAssigner, or because it declined
	// for this launch, or because minting failed. An adapter that finds it
	// empty must produce a working command anyway, exactly as it does for
	// StreamPath.
	HarnessSessionID string
	// HarnessHomePath is the private state directory the session manager
	// created for this launch, for an adapter that implements
	// SessionHomeAssigner. Empty means this launch shares the operator's
	// own harness home, which is the behavior every session had before.
	// An adapter that finds it empty must produce a working command
	// anyway, exactly as it does for StreamPath.
	HarnessHomePath string
	// PolicyProjectionPath is the file the session manager wrote this
	// session's projected Claude Code settings fragment to (see
	// finding-024). It is non-empty only when the role references a policy
	// AND the adapter reported ProjectionFor().Supported. Prepare appends
	// the adapter's own read-flag pointing at it (claude: a top-level
	// --settings; forestage: --settings in the claude passthrough). Empty
	// means no projection for this launch and Prepare injects nothing.
	PolicyProjectionPath string
	// Placement is the placement the manager resolved for this launch
	// (api.ResolvePlacement over the workspace's word and the harness's
	// recommendation), set before Prepare. Empty means the manager could not
	// resolve one, which an adapter that cares about containment reads as
	// unsandboxed.
	Placement api.Placement
	// SandboxProfile is the path of the sandbox-exec profile this launch runs
	// under, empty for none. The manager sets it before Prepare. An adapter that
	// finds both Placement not container and SandboxProfile empty treats the
	// launch as unsandboxed, so a field nothing set refuses rather than
	// launches (goose-adapter-v1.1.md section 6, decision 2).
	SandboxProfile string
}

// ProjectionTarget is an adapter's answer to "where does this session's
// projected policy settings file go, and can this harness read one?".
// The session manager calls ProjectionFor at spawn and on every live
// re-projection; it writes Settings JSON to Path only when Supported.
type ProjectionTarget struct {
	// Supported reports whether this harness reads a settings fragment
	// from a path marvel chooses. False for harnesses that do not (codex,
	// opencode, generic today); marvel then logs the referenced policy as
	// advisory for that runtime rather than dropping it silently.
	//
	// The bar is deliberately "accepts a settings path as a launch
	// argument", not "has a settings file". A harness with a config file
	// but no way to be handed one can only be configured by writing into
	// the user's own config directory, where the blast radius is their
	// interactive use of that tool in every project and it outlives
	// marvel's uninstall. Returning false and logging the policy as
	// advisory is the correct answer for that harness.
	Supported bool
	// Path is the file marvel writes the resolved settings fragment to.
	// Set only when Supported, and it must be inside the dir passed to
	// ProjectionFor; the session manager refuses a path outside it.
	Path string
}

// SessionHomeSpec is an adapter's answer to "does this harness keep its
// whole mutable state under one relocatable directory, and what is needed
// in a private one for the harness to work?".
type SessionHomeSpec struct {
	// PerLogin keeps a home to one seat and one login directory (Source): the
	// session manager uses it again only as long as it is as marvel left it,
	// and always makes the LinkIn links.
	PerLogin bool
	// Fresh gives every launch a new home that nothing earlier has written to.
	// The home recorded for the session is not used again. It stays on disk, and
	// the home sweep keeps a used one as kept-history.
	Fresh bool
	// EnvVar is the environment variable that relocates the state tree,
	// e.g. CODEX_HOME. The adapter sets it in Prepare; naming it here lets
	// the manager report which lever it is honouring.
	EnvVar string
	// Source is the operator's own harness home, which a private home is
	// seeded from. Empty means nothing is seeded.
	Source string
	// LinkIn names entries under Source that the private home cannot work
	// without, and that are SYMLINKED rather than copied. Credentials are
	// the reason that distinction is written into the type: codex keeps
	// auth.json under its home, so a private home with no link to it is a
	// session that cannot authenticate. A symlink leaves the credential
	// the operator's, in their file, under their permissions, revoked by
	// deleting the original; a copy would make marvel a second holder of
	// bearer authority at a third party, which SOUL section 3 and ADR-009
	// place outside the custody boundary.
	//
	// The link is made even when the entry does not exist under Source yet:
	// an operator who has not logged that harness in yet is not a spawn
	// failure, they are a session that will report it themselves.
	// Only a PerLogin home gets these links; on any other they are ignored.
	LinkIn []string
	// Seed writes the files marvel AUTHORS into the private home, after the
	// links are in place. It is the positive allowlist beside LinkIn: a
	// harness whose config file mixes settings a session needs with the
	// operator's own trust decisions and identity cannot have that file
	// linked in, so marvel writes a file of its own instead, naming each
	// key it sets and nothing else (marvel#308). Nil means nothing is
	// written. An error is logged and the session still launches, unless
	// SeedRequired is set.
	Seed func(dir string) error
	// SeedRequired makes a Seed error hold the spawn. It is set where the
	// seeded files carry the seat's rules (goose's permission file), so a
	// seat is never started without them.
	SeedRequired bool
	// Socket names, relative to the home, the unix socket the harness opens
	// under it, if any. The manager checks the resolved path against the
	// sun_path limit at spawn and logs a path that would not fit, because
	// the harness's own failure names neither marvel nor the fix. Empty
	// means the harness opens none.
	Socket string
}

// SessionHomeAssigner is the optional containment contract. An adapter
// implements it when its harness keeps its entire mutable state under one
// directory that an environment variable relocates, so marvel can give a
// session a private one.
//
// This is the container half of "marvel assigns identity rather than
// discovering it" (aae-orc-ca7y), and it is the answer for a harness that
// offers no session-id pin. It does not name the session; it names the
// PLACE, which makes the session's own artifacts the only ones there.
// Measured on codex 0.153.4: a private CODEX_HOME holds exactly one
// rollout for the session that ran under it, so the pane-to-rollout
// binding is a path marvel chose rather than a file it has to hunt for.
//
// Optional for the same reason SessionIDAssigner is: a harness that
// scatters state, or that has no such lever, must not be handed a private
// directory it will half-use.
type SessionHomeAssigner interface {
	// SessionHome reports how to give this launch a private state home.
	// ok is false when this launch should share the operator's own home,
	// which is the pre-existing behavior for every runtime.
	SessionHome(ctx *LaunchContext) (spec SessionHomeSpec, ok bool)
}

// SessionIDAssigner is the optional identity contract. An adapter
// implements it when its harness accepts a session identifier chosen by
// the caller, which lets marvel NAME the session it is about to start
// rather than hunt for it afterwards (aae-orc-ca7y).
//
// It is an optional interface rather than a flag on Adapter for the same
// reason StreamCapable and StatuslineFeeder are: most of the roster offers
// no id pin, and a field every adapter had to answer would invite marvel
// to mint an id no harness is ever told, recording on the session an
// identity that does not exist anywhere else. Not implementing it is the
// correct answer for a harness that cannot be named, and it leaves that
// session exactly as it is today.
//
// The bar is "accepts an id as a launch argument and uses it", not "has a
// session id". codex mints its own and exposes CODEX_THREAD_ID to
// children, which reads like a pin and is not one: it is a value codex
// SETS, not one it reads (aae-orc-ca7y, measured twice). An adapter for a
// harness like that belongs on the container-assignment path instead, and
// must not implement this.
type SessionIDAssigner interface {
	// AssignsSessionID reports whether this launch can carry a
	// marvel-assigned session id. It is asked per launch, not once per
	// adapter, so a harness whose pin depends on mode or on the caller's
	// own args can decline the launches it cannot name.
	AssignsSessionID(ctx *LaunchContext) bool
}

// TokenFileCapable is implemented by an adapter whose harness may publish its
// own environment, as a Crush server started with CRUSH_CLIENT_SERVER=1 does
// (finding-033 section 7b). The session manager then writes the heartbeat
// token to a private file and the launch carries the file's path instead of
// the token. An adapter that does not implement it, or returns false, keeps
// the token in the environment.
type TokenFileCapable interface {
	DeliversTokenByFile() bool
}

// HandoffToolOfferer is implemented by an adapter whose harness can be given
// the submit_handoff MCP tool (docs/design/read-only-seat-handoff.md): it has a
// seeder that renders the marvel-handoff entry, or a channel the role's own
// environment declares. apply refuses handoff_via = "tool" for a harness that
// does not implement it, or returns false.
type HandoffToolOfferer interface {
	OffersHandoffTool() bool
}

// StatuslineFeeder is the optional half of the projection contract. An
// adapter implements it when its harness can express marvel's context
// feed as keys in its own settings schema, and the session manager asks
// the adapter for those keys rather than assuming any one harness's.
//
// Splitting it from Adapter keeps two things apart that a single
// Supported flag ran together: whether a harness reads a projected
// settings file at all, and whether it has somewhere to put a CTX% hook.
// A harness can do the first without the second, and an adapter that does
// not implement this gets no feed keys rather than another harness's.
type StatuslineFeeder interface {
	// StatuslineFeed renders the context feed in this harness's own
	// settings schema. command is the full shell command the hook must
	// run. The manager merges the returned keys into the projected
	// settings only where the policy has not already defined them, so a
	// policy always wins over the feed.
	StatuslineFeed(command string) map[string]any
}

// LaunchResult is what the adapter returns: the fully resolved command,
// arguments, and environment variables ready for the tmux driver.
type LaunchResult struct {
	Command string
	Env     map[string]string
	// SettingSources is the value the adapter passed as --setting-sources,
	// empty when it passed none.
	SettingSources string
	// SettingSourcesDelivery is api.SettingSourcesArgv when the command was
	// readable and the flag is in its arguments, api.SettingSourcesShellText
	// when marvel appended it to shell text, and empty when none was passed.
	SettingSourcesDelivery string
	// SystemPromptSha256 is the hex sha256 of the --append-system-prompt text
	// the launch carried, when marvel passed it or could read it from the
	// role's args. Empty otherwise. It never holds the text.
	SystemPromptSha256 string
	// Stream is set only when the adapter actually wired its harness's
	// structured output into LaunchContext.StreamPath. Nil means the
	// session produces no parseable stream and is observed by
	// capture-pane alone.
	Stream *StreamSpec
	// FirstPrompt records which first message this launch carried
	// (docs/design/interactive-first-prompt.md D7).
	FirstPrompt FirstPrompt
}

// FirstPrompt is which first message a launch carried: where it came from and
// how many bytes it was. It never holds the text.
type FirstPrompt struct {
	Source string
	Bytes  int
	// Sha256 is the hex sha256 of the exact bytes passed, empty when none was.
	Sha256 string
}

// The sources a launch's first message can have (design D7).
const (
	// FirstPromptNone: marvel passed no first message.
	FirstPromptNone = "none"
	// FirstPromptRole: the role's own runtime.prompt.
	FirstPromptRole = "role"
	// FirstPromptSuccessor: marvel's fixed successor message alone.
	FirstPromptSuccessor = "successor"
	// FirstPromptSuccessorRole: the successor message, then the role's prompt.
	FirstPromptSuccessorRole = "successor+role"
	// FirstPromptWrapperEnv: the command is a wrapper, so the text went in
	// MARVEL_FIRST_PROMPT and not on the command line.
	FirstPromptWrapperEnv = "wrapper-env"
	// FirstPromptSkippedResume: a resume form that cannot take a message.
	FirstPromptSkippedResume = "skipped-resume"
)

// Adapter knows how to prepare the execution environment for a specific
// runtime type. Adapters are stateless — all session-specific state is
// in the LaunchContext.
type Adapter interface {
	// Name returns the adapter identifier (e.g., "forestage", "claude", "generic").
	Name() string

	// Prepare constructs the command, args, and environment for launching
	// a session. The returned command string is passed to tmux new-window.
	Prepare(ctx *LaunchContext) (*LaunchResult, error)

	// ProjectionFor reports where marvel writes this session's projected
	// Claude Code settings fragment and whether the harness can read one.
	// dir is the manager-owned directory projected files live under. The
	// session manager calls this at spawn (before Prepare) and on every
	// live re-projection, so the answer must depend only on the runtime
	// and the launch identity, never on prior Prepare state. A harness
	// with no settings surface returns Supported=false.
	ProjectionFor(ctx *LaunchContext, dir string) ProjectionTarget
}

// SubmitMode is how a message is sent to a harness's composer.
type SubmitMode string

// SubmitPasteEnter is a bracketed paste of the text, then Enter.
const SubmitPasteEnter SubmitMode = "paste-enter"

// ComposerContract is what marvel knows about driving one harness's input
// composer, each line from a measurement named in Source. The zero value is no
// contract: an adapter that has not been measured says nothing, and marvel
// treats it as unknown.
type ComposerContract struct {
	// Submit is how a message is sent. Empty means not measured.
	Submit SubmitMode
	// ClearKey is the one tmux key that discards a staged draft, sent once and
	// only after a reader has seen text in an idle composer. Empty means no
	// safe key is known.
	ClearKey string
	// ClearExitsWhenEmpty is true where ClearKey on an empty composer ends the
	// harness, so a clear is never sent on a misread.
	ClearExitsWhenEmpty bool
	// ClearExitsMidTurn is true where ClearKey during a turn ends the harness
	// instead of interrupting it.
	ClearExitsMidTurn bool
	// ClearSavesDraft is true where a cleared draft is written to the harness's
	// own history, so clearing is not a secret-erase.
	ClearSavesDraft bool
	// InterruptKeys are the keys, in order, that stop a running turn.
	InterruptKeys []string
	// Source cites the measurement behind each line, keyed submit, clear and
	// interrupt, with the harness version it was measured on.
	Source map[string]string
}

// ComposerCapable is implemented by an adapter that carries a measured
// composer contract, the way StreamCapable marks a harness with a stream.
type ComposerCapable interface {
	Composer() ComposerContract
}

var (
	_ ComposerCapable = (*Claude)(nil)
	_ ComposerCapable = (*Codex)(nil)
	_ ComposerCapable = (*OpenCode)(nil)
)

// ComposerFor returns the composer contract of a runtime, or the zero contract
// when its adapter has none.
func (r *Registry) ComposerFor(runtimeName string) ComposerContract {
	// The harness is the program, so a path or a wrapper directory does not hide
	// it (the composer reader finds it the same way).
	if c, ok := r.Resolve(filepath.Base(strings.TrimSpace(runtimeName))).(ComposerCapable); ok {
		return c.Composer()
	}
	return ComposerContract{}
}

// Registry maps runtime names to adapters.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
	fallback Adapter
}

// NewRegistry creates a registry with the standard adapters pre-registered.
func NewRegistry() *Registry {
	r := &Registry{
		adapters: make(map[string]Adapter),
		fallback: &Generic{},
	}
	r.Register(&Forestage{})
	r.Register(&Claude{})
	r.Register(&Codex{})
	r.Register(&OpenCode{})
	r.Register(&Goose{})
	r.Register(&Freehand{})
	r.Register(&Simulator{})
	r.Register(&Generic{})
	return r
}

// Register adds an adapter to the registry.
func (r *Registry) Register(a Adapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adapters[a.Name()] = a
}

// Resolve finds the adapter for a runtime name. Falls back to the generic
// adapter for unknown runtimes — marvel manages any process in a tmux pane.
func (r *Registry) Resolve(runtimeName string) Adapter {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if a, ok := r.adapters[runtimeName]; ok {
		return a
	}
	return r.fallback
}

// baseEnv returns the environment variables common to all adapters: the
// values marvel constructs, then the role's declared env merged over them.
// seatURIEnv carries the full seat URI to the harness (the director shim reads it).
const seatURIEnv = "MARVEL_SEAT_URI"

// logSeat is where the adapter reports a seat-URI mint decision.
var logSeat = log.Printf

func baseEnv(ctx *LaunchContext) map[string]string {
	return mergeRoleEnv(ctx, constructedEnv(ctx))
}

// constructedEnv returns the values marvel itself stamps into every
// session, before any role override. It is its own function because the
// set of names is also a contract: a harness that does not pass its
// environment on to its tool children (codex, for MCP servers) has to be
// told which names to forward, and this is that list.
// seatURI is the seat's slot URI, cut by seaturi from the fleet and cluster the
// daemon read, the session's workspace, team and role, and the replica index.
// The slot carries no generation, so the value is the same across a shift. It
// reports false, and logs one line saying why, when there is no
// cluster name or the builder rejects the string: no URI is minted and nothing is
// defaulted (aae-orc-2pss4). legacy is only named in the log line. The same
// string is BEADS_ACTOR and MARVEL_SEAT_URI.
func seatURI(ctx *LaunchContext, legacy string, quiet bool) (string, bool) {
	logSeat := logSeat
	if quiet {
		logSeat = func(string, ...any) {}
	}
	if ctx.Cluster == "" {
		logSeat("session %s: no seat URI minted, BEADS_ACTOR stays %s: the daemon has no cluster entry name", ctx.Session.Name, legacy)
		return "", false
	}
	index, err := replicaIndex(ctx)
	if err != nil {
		logSeat("session %s: no seat URI minted, BEADS_ACTOR stays %s: %v", ctx.Session.Name, legacy, err)
		return "", false
	}
	uri, err := seaturi.Build(seaturi.Seat{
		Cluster: ctx.Cluster, Workspace: ctx.Workspace.Name,
		Team: ctx.Team.Name, Role: ctx.Role.Name, Index: index,
	})
	if err != nil {
		logSeat("session %s: no seat URI minted, BEADS_ACTOR stays %s: %v", ctx.Session.Name, legacy, err)
		return "", false
	}
	return uri, true
}

// replicaIndex reads the index off a session name of the form
// <team>-<role>-g<generation>-<index>. A name of any other shape, such as a
// held replica, is not a slot and has no index.
func replicaIndex(ctx *LaunchContext) (int, error) {
	prefix := ctx.Team.Name + "-" + ctx.Role.Name + "-g"
	rest, ok := strings.CutPrefix(ctx.Session.Name, prefix)
	if !ok {
		return 0, fmt.Errorf("session name %q does not start with %q", ctx.Session.Name, prefix)
	}
	gen, idx, ok := strings.Cut(rest, "-")
	if !ok || !allDigits(gen) || !allDigits(idx) {
		return 0, fmt.Errorf("session name %q is not <team>-<role>-g<generation>-<index>", ctx.Session.Name)
	}
	n, err := strconv.Atoi(idx)
	if err != nil {
		return 0, fmt.Errorf("session name %q: index: %w", ctx.Session.Name, err)
	}
	return n, nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// SeatEnv is the environment marvel itself constructs for a seat, for a caller
// that needs the seat's names and bus settings before its launch.
func SeatEnv(ctx *LaunchContext) map[string]string {
	return constructedEnvQuiet(ctx, true)
}

func constructedEnv(ctx *LaunchContext) map[string]string {
	return constructedEnvQuiet(ctx, false)
}

// constructedEnvQuiet is constructedEnv with the seat-URI refusal line
// optionally suppressed, for a caller that only reads the variable names while
// the launch itself reports the refusal.
func constructedEnvQuiet(ctx *LaunchContext, quiet bool) map[string]string {
	actor := "marvel/" + ctx.Workspace.Name + "/" + ctx.Session.Name
	uri, haveURI := seatURI(ctx, actor, quiet)
	if haveURI {
		actor = uri
	}
	env := map[string]string{
		"MARVEL_SESSION":   ctx.Session.Name,
		"MARVEL_ROLE":      ctx.Role.Name,
		"MARVEL_TEAM":      ctx.Team.Name,
		"MARVEL_WORKSPACE": ctx.Workspace.Name,
		// DIRECTOR_AGENT_ID is the bus id the director-mcp shim reads. This
		// is the R-84 S0 fallback: the computed session name is deterministic
		// and unique per session, so a session reaches the bus with a working
		// id and no manifest surface. A declared name is the FORWARD identity,
		// and it wins here through the same override seam BEADS_ACTOR uses
		// below. The value tracks the session across an index change, so a
		// shift or restart mints a new id by design; a stable operator-chosen
		// id belongs to the FORWARD declared-name path.
		"DIRECTOR_AGENT_ID": ctx.Session.Name,
		// The rest of the bus address. The shim defaults both to
		// "default", which puts a seat outside its team user's
		// permissions (agent.<workspace>.<team>.>), so a seat whose
		// launcher did not set them by hand never reached its own
		// subjects (aae-orc-z5wuq, marvel finding-051 step 5).
		"DIRECTOR_TEAM":      ctx.Team.Name,
		"DIRECTOR_WORKSPACE": ctx.Workspace.Name,
		// The same identity, stamped for the beads tracker. Session
		// names are <team>-<role>-g<generation>-<index>, so the value
		// is deterministic and unique per agent session. The map is
		// the override seam: an adapter, or a future manifest env
		// surface, that sets its own value after baseEnv returns wins.
		// The rig column is deliberately not set here; its semantics
		// are gated on the bd HEAD survey (aae-orc-usohe).
		"BEADS_ACTOR": actor,
	}
	// A successor's lineage (marvel#437, design D5 item 4). Set only when it
	// has a value, so absence tells a first spawn from a successor whose
	// predecessor wrote nothing.
	if haveURI {
		env[seatURIEnv] = uri
	}
	// The cluster half of the bus address (declared-cadence V6), so a
	// marvel-native launch names its cluster without a cast script. The cluster
	// is the daemon's entry name and is left unset when there is none, as the
	// seat URI is. marvel does not set DIRECTOR_ROLE: in director's shim it is
	// role membership, which a role opts into through its own runtime.env.
	if ctx.Cluster != "" {
		env["DIRECTOR_CLUSTER"] = ctx.Cluster
	}
	if ctx.Session.Predecessor != "" {
		env[api.PredecessorEnv] = ctx.Session.Predecessor
	}
	if ctx.Session.DirectorStart != "" {
		env[api.DirectorStartEnv] = ctx.Session.DirectorStart
	}
	if !ctx.Session.HandoffRequestedAt.IsZero() {
		env[api.HandoffRequestedAtEnv] = ctx.Session.HandoffRequestedAt.UTC().Format(time.RFC3339)
	}
	// The file marvel watches for this role's handoff, so a seat that writes on
	// its own threshold before any notice finds the right one. Left out when the
	// role declares none or the path cannot be resolved: never relative or
	// half-filled. Only this adapter path carries it; a launch through the
	// session manager's direct command has no role policy.
	if ctx.Role != nil && ctx.Role.Shift != nil && ctx.Role.Shift.Handoff != "" {
		if p, err := api.ExpandHandoffPath(ctx.Role.Shift.Handoff, ctx.Session.Name); err == nil {
			env[api.HandoffPathEnv] = p
		}
	}
	if ctx.BusURL != "" {
		// The bus is cluster topology, so it rides from the cluster config
		// the way MARVEL_SOCKET does, and a manifest names no broker.
		env["NATS_URL"] = ctx.BusURL
		if ctx.BusUser != "" {
			env["DIRECTOR_NATS_USER"] = ctx.BusUser
			switch {
			case ctx.BusPasswordFile != "":
				env["DIRECTOR_NATS_PASS_FILE"] = ctx.BusPasswordFile
			case ctx.BusPassword != "":
				env["DIRECTOR_NATS_PASS"] = ctx.BusPassword
			}
		}
		// The resolved global role, so director's launcher reads the
		// declaration and not the role name. Set only when the role holds the
		// tier on this cluster; a seat already running keeps the environment
		// it started with until it is respawned.
		if ctx.GlobalRole != "" {
			env["DIRECTOR_GLOBAL_ROLE"] = ctx.GlobalRole
		}
	}
	if ctx.CredentialHelper != "" {
		env[api.CredentialHelperEnv] = ctx.CredentialHelper
	}
	if ctx.SocketPath != "" {
		env["MARVEL_SOCKET"] = ctx.SocketPath
		// The layout root rides beside the socket, so a marvel command the
		// seat runs resolves its config and keys against the daemon's root.
		// Only a root other than the default is handed on.
		if h := paths.NonDefaultHome(); h != "" {
			env[paths.HomeEnv] = h
		}
		// The socket is what makes a heartbeat possible, so the token
		// travels with it and a session that cannot reach the daemon
		// carries no secret. This is enforcement locus 1: marvel
		// constructs the environment, and what the agent can prove about
		// itself is what marvel put there.
		//
		// A harness that may publish its own environment gets the path of a
		// file instead (TokenFile), so the secret is not in what it
		// publishes.
		switch {
		case ctx.TokenFile != "":
			env[api.HeartbeatTokenFileEnv] = ctx.TokenFile
		case ctx.Session.HeartbeatToken != "":
			env[api.HeartbeatTokenEnv] = ctx.Session.HeartbeatToken
		}
	}
	// The declared placement, for wrappers and hooks that want it without
	// inspecting the pane. Informational, never a second source: the pane
	// starts in this directory (design decision 5).
	if ctx.Session.WorkDir != "" {
		env["MARVEL_WORKDIR"] = ctx.Session.WorkDir
	}
	addViewEnv(ctx, env)
	return env
}

// mergeRoleEnv merges the role's declared env over the constructed values.
func mergeRoleEnv(ctx *LaunchContext, env map[string]string) map[string]string {
	// The per-role manifest Env is the override seam (Layer B): it is merged
	// LAST so a declared value wins over marvel's constructed defaults, which
	// is what the BEADS_ACTOR comment above promises a "future manifest env
	// surface". This is the per-role backend declaration
	// (design-backend-swaps.md); it is advisory against a settings-managed
	// host, so the reliable enforcement is the --settings overlay.
	//
	// Three classes never pass, because none is a value seam:
	//
	//   1. The credentials that decide WHO this session is. The heartbeat
	//      token and the broker user and password are how marvel and the bus
	//      establish that a session is the agent it claims to be. A manifest
	//      field able to set them is not an override, it is a privilege
	//      escalation: a role could write presence under another agent's
	//      address and have every message attributed to it. This is
	//      enforcement locus 1, named above, so it cannot be a passthrough.
	//   2. A literal bearer. A constructed environment is readable by
	//      anything the harness republishes (finding-020), which makes it the
	//      most exposed surface marvel owns, and ADR-009 puts third-party
	//      authority outside the custody line entirely.
	//
	//   3. Where the session reaches marvel: NATS_URL, MARVEL_SOCKET and the
	//      marvel home. They come from the cluster config and the daemon's
	//      layout, and a role able to replace one could aim the credentials in
	//      1 at a listener of its choosing (roleEnvTopologyKeys).
	//
	// Everything else a role declares still wins, including the identity
	// values it is merely inadvisable to change, because the operator owns
	// that choice. It is logged so that a wrong identity on the bus is
	// traceable to the manifest that caused it rather than being invisible.
	// Only the KEY is ever logged; a refused value is never echoed.
	MergeDeclaredEnv(env, ctx.Session.Name, "role env", ctx.Role.Runtime.Env)

	// The session's own env is what marvel run --env records, and a run into a
	// team that has the named role reaches here with a role that declares none
	// of it (marvel#1450). It passes the same refusals. A seat the controller
	// spawned carries its role's env on the session too, so a value the role
	// already supplied is not applied, or warned about, twice.
	declared := make(map[string]string, len(ctx.Session.Runtime.Env))
	for k, v := range ctx.Session.Runtime.Env {
		if rv, ok := ctx.Role.Runtime.Env[k]; ok && rv == v {
			continue
		}
		declared[k] = v
	}
	MergeDeclaredEnv(env, ctx.Session.Name, "run env", declared)
	return env
}

// MergeDeclaredEnv merges operator-declared variables over the constructed ones,
// refusing the keys marvel owns (see mergeRoleEnv for the three classes). what
// names the source in the warnings, "role env" or "run env". Only the key is
// ever logged; a refused value is never echoed.
func MergeDeclaredEnv(env map[string]string, session, what string, declared map[string]string) {
	for k, v := range declared {
		switch {
		case !api.IsEnvName(k):
			log.Printf("warning: session %s: %s key starting %q refused, it is not a variable name", session, what, api.EnvNameLead(k))
			continue
		case roleEnvRefused(k):
			log.Printf("warning: session %s: %s %q refused, marvel owns the credentials that prove a session's identity", session, what, k)
			continue
		case roleEnvTopologyRefused(k):
			log.Printf("warning: session %s: %s %q refused, marvel owns where a session reaches the bus and the daemon", session, what, k)
			continue
		case api.BackendBearerEnv(k):
			log.Printf("warning: session %s: %s %q refused, it carries a literal credential; declare a helper pointer instead (ADR-009)", session, what, k)
			continue
		}
		if _, constructed := env[k]; constructed {
			log.Printf("warning: session %s: %s %q overrides a marvel-constructed value", session, what, k)
		}
		env[k] = v
	}
}

// roleEnvRefused reports whether a role-declared env key is one of the six
// credentials marvel or the broker checks to decide whether a session is who it
// says it is. A role cannot point its seat at another credential helper: the
// pointer picks the program that receives a bearer token. Narrowing a seat's
// token, if a role needs it, is a scope the daemon's helper passes in the
// request, not a different pointer. There is no legitimate manifest reason to
// set one, which is why the answer is refusal rather than a warning: the
// failure it enables is silent. The list is api.CredentialKeys, which a
// company recipe is read against too.
func roleEnvRefused(k string) bool {
	return slices.Contains(api.CredentialKeys(), k)
}

// roleEnvTopologyKeys are the three variables that say where a seat presents
// the bus and daemon credentials marvel gives it: the broker URL, the daemon
// socket and the marvel home. They come from the cluster config and the
// daemon's own layout, never from a manifest. A role able to replace one could
// point its seat at a listener of its choosing and so collect the broker and
// heartbeat credentials without reading daemon state (aae-orc-kx73y). They are
// not part of api.CredentialKeys, which is pinned at the six identity
// credentials and read by the company recipe decoder as well.
var roleEnvTopologyKeys = []string{"NATS_URL", "MARVEL_SOCKET", paths.HomeEnv}

// roleEnvTopologyRefused reports whether a role-declared env key is one of
// roleEnvTopologyKeys. It is refused whether or not marvel built a value for
// the key on this launch: the key is marvel's to set, not the role's.
func roleEnvTopologyRefused(k string) bool {
	return slices.Contains(roleEnvTopologyKeys, k)
}

// buildCommand joins a binary and its args into the single command string
// that tmux new-window expects.
func buildCommand(binary string, args []string) string {
	cmd := binary
	for _, arg := range args {
		cmd += " " + shellQuote(arg)
	}
	return cmd
}

// shellQuote wraps an argument in single quotes unconditionally, escaping
// embedded single quotes. An empty string becomes a pair of quotes.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// settingsProjectionPath is the per-session projected settings file for
// adapters that read a Claude Code settings fragment (claude, forestage).
// One shape, shared, so the two supporting adapters agree on where the
// manager writes and re-writes the file. Session keys contain a slash
// (workspace/name); it is folded to a dash so the key is one path segment.
func settingsProjectionPath(dir, sessionKey string) string {
	name := strings.ReplaceAll(sessionKey, "/", "-") + ".settings.json"
	return filepath.Join(dir, name)
}

// resolveCommand returns the command to execute. If Runtime.Command is set,
// use it. Otherwise fall back to the runtime name (image) as the binary name.
func resolveCommand(rt *api.Runtime) string {
	if rt.Command != "" {
		return rt.Command
	}
	return rt.Name
}

// redirectStdout appends a stdout redirection to a command string. Safe
// because tmux runs a single-argument shell-command through `sh -c`,
// which is the same property buildCommand's quoting already relies on.
// stderr deliberately stays in the pane: it is the operator's window
// into a harness that failed before it produced any structured output.
func redirectStdout(cmd, path string) string {
	return cmd + " > " + shellQuote(path)
}

// redirectStdin appends a stdin redirection to a command string. A harness
// launched in a tmux pane inherits the pane's tty as stdin; a harness that
// reads stdin (codex exec appends piped stdin to its prompt, opencode run
// likewise) blocks forever on a tty nobody types into. Redirecting from
// /dev/null closes that mouth. Applied before redirectStdout so the two
// compose as `cmd < /dev/null > sink`.
func redirectStdin(cmd, path string) string {
	return cmd + " < " + shellQuote(path)
}

// ErrNoCommand is returned when a runtime has no command or image specified.
var ErrNoCommand = fmt.Errorf("runtime has no command or image")

// ErrNoPrompt is returned when a headless launch carries no prompt. A
// prompt-less headless harness reads stdin and hangs on a pane tty
// nobody is typing into, so this is a manifest error, not a default.
var ErrNoPrompt = fmt.Errorf("headless runtime has no prompt")

// ForegroundRule is the optional gate of the harness-state watchdog
// (docs/design/harness-state-watchdog-p1.md section 3). An adapter implements
// it when it can say, from the pane's current command alone, whether its
// harness is the process in front. An adapter without one is never a
// candidate for the watchdog: marvel does not guess a harness from pane text.
type ForegroundRule interface {
	// Foreground reports whether paneCommand is this harness in front, and
	// the harness version the command carries, "" when it carries none.
	Foreground(paneCommand string) (harnessVersion string, ok bool)
}

// addViewEnv sets MARVEL_VIEW_<NAME> for each view the role declares, to the
// view's cur path under the session's views directory. It sets the variable
// only when that path exists: until a view is built a seat gets no path to
// read (docs/design/readonly-view.md section 7, first build at spawn).
func addViewEnv(ctx *LaunchContext, env map[string]string) {
	if ctx.ViewsDir == "" || ctx.Role == nil {
		return
	}
	for _, v := range ctx.Role.Views {
		cur := filepath.Join(ctx.ViewsDir, ctx.Session.Key(), v.Name, "cur")
		if _, err := os.Lstat(cur); err == nil {
			env[api.ViewEnvName(v.Name)] = cur
		}
	}
}
