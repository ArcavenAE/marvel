// Package daemon provides the marvel daemon — a long-running process
// that manages sessions via tmux and serves CLI requests over Unix sockets,
// SSH tunnels, or (for advanced use) bare TCP sockets.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/bootid"
	"github.com/arcavenae/marvel/internal/broker"
	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/composer"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/hostvitals"
	"github.com/arcavenae/marvel/internal/limitmenu"
	"github.com/arcavenae/marvel/internal/logbuf"
	"github.com/arcavenae/marvel/internal/mail"
	"github.com/arcavenae/marvel/internal/panemenu"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/pidfile"
	"github.com/arcavenae/marvel/internal/procargs"
	"github.com/arcavenae/marvel/internal/procstat"
	"github.com/arcavenae/marvel/internal/seatenv"
	"github.com/arcavenae/marvel/internal/service"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/suspend"
	"github.com/arcavenae/marvel/internal/team"
	"github.com/arcavenae/marvel/internal/timing"
	"github.com/arcavenae/marvel/internal/tmux"
	"github.com/arcavenae/marvel/internal/usage"
	"github.com/arcavenae/marvel/internal/view"
	"github.com/arcavenae/marvel/internal/watcher"
)

const (
	// The default socket path used to be declared here as well as in
	// internal/config, both as the literal /tmp/marvel.sock. This one
	// had no callers, which is the whole hazard: a second declaration
	// of a value like this survives a fix to the first and comes back
	// the moment someone reaches for the nearest constant. The single
	// resolution point is now config.ResolveSocket.

	// DefaultMRVLPort is the default port for the mrvl:// protocol. It lives
	// in daemonrpc, which dials it; the daemon's listener reads it here.
	DefaultMRVLPort = daemonrpc.DefaultMRVLPort
	// ReconcileInterval is how often the team controller reconciles.
	ReconcileInterval = 2 * time.Second
	// MetricsInterval is how often the process sampler rolls up CPU and
	// memory over each session's pid subtree. Slower than
	// ReconcileInterval on purpose: a pass reads the whole process table,
	// and the numbers inform an operator rather than a control decision.
	MetricsInterval = 5 * time.Second
)

// DefaultLogBufferLines is the default ring-buffer depth for the
// daemon's in-memory log tail. About 10k lines ≈ 1–2 MB at typical
// daemon verbosity.
const DefaultLogBufferLines = 10000

// Daemon is the marvel daemon.
type Daemon struct {
	// refuseUnknownKeys makes an apply reject a team file with a key this
	// release does not know. Off means report.
	refuseUnknownKeys bool
	keychainProbeState
	// timing holds the timing histograms and the overrun throttle.
	timing *timing.Registry
	// adoptingSince is the unix-nano time the listener began serving ahead of
	// start-time adoption, and zero once adoption has finished. While it is set,
	// dispatchAs answers only the methods in startingAllows.
	adoptingSince atomic.Int64

	// bootCluster is the cluster entry for this daemon's socket, read at start
	// for the resume-on-boot setting; nil reads as the defaults (on, 7 days).
	bootCluster *config.Cluster

	// exit replaces os.Exit after a stop request, for tests.
	exit func(int)

	// runGOOS and runSandboxExec are the host facts run.sandboxed checks before
	// it starts anything; empty means runtime.GOOS and /usr/bin/sandbox-exec.
	// Tests set them.
	runGOOS, runSandboxExec string
	// runExec starts a composed run; nil means runChild. Tests replace it.
	runExec func(ctx context.Context, argv []string, dir string, env []string, timeout time.Duration, maxOut int) (api.RunSandboxedResult, error)

	// views follows each seat's read-only views (marvel#609).
	views *view.Keeper

	// registerDir is where the register's pull file is written each pass.
	// Empty when the layout cannot be resolved, which turns the pass off.
	registerDir string

	// The watcher (docs/design/watcher-mail-age-first-slice.md). watch is nil
	// while none runs; watchMode is the configured mode and watchCode the
	// register code every mail cell reads while no watcher runs.
	watch     *watcher.Watcher
	watchMode string
	watchCode string
	// watcherReader, watcherNow and watcherInterval are seams a test sets;
	// openJS dials the managed broker.
	watcherReader mail.MailReader
	watchConn     *busMail
	watcherNow    func() time.Time
	// uptimeNow is the time since the host booted, sleep included. A test sets
	// it to let real time pass while the wall clock says otherwise.
	uptimeNow       func() time.Duration
	watcherInterval time.Duration
	openJS          func(ctx context.Context, url, user, password string) (bus.JetStream, func(), error)
	// scheduleHistoryMax is the cluster's ceiling on a scheduled role's
	// schedule.history; zero means the default.
	scheduleHistoryMax int
	build              Build
	startedAt          time.Time
	store              *api.Store
	broker             *broker.Broker
	sessMgr            *session.Manager
	// seatSecretVars maps a need to the variable it fills, from the cluster's
	// seat_env.secrets; the values are in the store, never here.
	seatSecretMu sync.Mutex
	// seatStrip tracks the background strip of the tmux server environment, so a
	// test can wait for it.
	seatStrip sync.WaitGroup
	// logger is where the seat env and seat secret code writes its log lines.
	// Nil means the process-wide logger. A test sets its own, so a line written
	// late by the strip goroutine cannot reach another test's log.
	logger *log.Logger
	// seatStripBound is how long a seat spawn waits for the strip; zero is the
	// default in spawnGate.
	seatStripBound time.Duration
	seatStripDone  chan struct{}
	seatStripLate  bool
	seatSecretVars map[string]string
	teamCtrl       *team.Controller
	// cp serves file.put and file.get (docs/design/marvel-cp.md). Start builds
	// it from cpWiring; a daemon with none refuses both methods. Its audit file
	// is not closed at shutdown, since a request handler can still be between a
	// put's intent line and its outcome line.
	cp       *cpService
	cpWiring CPWiring
	driver   *tmux.Driver

	// vitals is the host vitals sampler. It is built off unless the cluster
	// config turns it on, and metricsPass drives it every VitalsEvery passes.
	vitals     *hostvitals.Sampler
	vitalsPass int
	// readTable reads the process table once, for a vitals pass on which the
	// metrics pass read none (no seat has a pid). It is nil until the sampler
	// is built, and a nil reader leaves the process vitals a gap.
	readTable func() ([]procstat.Proc, error)
	// readMarker reads a process's marvel marker for the orphan vital.
	readMarker func(pid int) (procargs.Marker, error)

	// readHostName reads the computer's name for the reply envelope. It is a
	// field so a test does not depend on the machine it runs on.
	readHostName func() (string, error)

	// readBootID reads the hashed boot id that host.vitals sends, "" for none.
	// bootID keeps the first good read; bootMu guards it.
	readBootID func() string
	bootMu     sync.Mutex
	bootID     string

	// composerClient reports whether a workspace is a client one, whose
	// panes the COMPOSER column never reads, or an error when its manifest
	// cannot be read. New sets the workspace scope; nil captures nothing.
	composerClient func(workspace string) (bool, error)
	listener       net.Listener
	sshServer      atomic.Pointer[SSHServer]
	// suspendRec is the live fleet-suspend record, nil when running; see
	// suspend.go. suspendMirror is its file beside the socket, "" for a
	// TCP listener.
	suspendRec    atomic.Pointer[suspend.Record]
	suspendMirror string
	// resumeMirror is the resume journal's JSON mirror beside the socket, ""
	// for a TCP listener; see resume_journal.go.
	resumeMirror string
	// resumeMu serializes the journal read and mirror write in
	// rewriteResumeMirror.
	resumeMu sync.Mutex
	// suspendHeld is set when Start found a suspended record and served
	// without adopting: every tmux call waits for resume, and only the
	// methods that answer while starting are served (SR-E).
	suspendHeld atomic.Bool
	// revealAllowed is whether credential.reveal is answered: off until the
	// cluster's allow_credential_reveal switch is read at start.
	revealAllowed atomic.Bool

	// attachAllowed is whether the mrvl:// listener serves a terminal: off
	// until the cluster's allow_remote_attach switch is read at start.
	attachAllowed atomic.Bool
	// freezer stops and resumes recorded processes; nil means suspend.New().
	freezer *suspend.Freezer
	// suspendMu serializes suspend and resume. collectorFor builds the pid
	// collector for a suspend asked by the CLI process cliPid; nil means the
	// production one. adopt runs the adoption and loop start that a held start
	// skipped; Start sets it. loopsStarted is set once the loops run, so a
	// resume on a daemon that suspended while running does not start them
	// again. suspendNow is the clock for the pause; nil means time.Now.
	suspendMu    sync.Mutex
	collectorFor func(cliPid int) *suspend.Collector
	adopt        func() error
	loopsStarted atomic.Bool
	suspendNow   func() time.Time
	// suspendUnsettled is why the stored record could not be read or parsed at
	// start, nil when it could. While set, the record is neither running nor
	// suspended: the mirror stays and a start that adopts must hold.
	suspendUnsettled atomic.Pointer[string]
	// ctx is the run context set by Start; cancel ends it. Long-lived
	// connection handlers (events.watch) select on ctx.Done so a
	// shutdown does not wait on a client that never hangs up. Nil until
	// Start, which is the case for tests that call handlers directly;
	// stopping() turns nil into a channel that never fires.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// Path of the pid file to create on Start and remove on Stop.
	// Empty = no pid file.
	pidFile string

	// Advisory lock on the control socket path, held from Start to
	// shutdown. Nil for TCP listeners, which have their own kernel-level
	// exclusion.
	socketLock *socketLock

	// watchdog is the harness-state watchdog startWatchdog built, kept so a test
	// can see how it was wired. Nil until the daemon starts it.
	watchdog *watchdog

	// Path of the root lock to take on Start. Empty = no root lock.
	rootLockPath string

	// Advisory lock on the marvel root, held from the first act of Start to
	// shutdown. Nil when rootLockPath is empty.
	rootLock *socketLock

	// reclaim makes the startup reconcile destroy marvel-* tmux state
	// this daemon does not own, instead of leaving it running. Off by
	// default; `marvel daemon --reclaim` is the deliberate act.
	reclaim bool

	// home is the layout home this daemon is rooted at (~/.marvel),
	// stamped onto every response. Empty when the home directory cannot
	// be resolved, which is the same condition under which nothing else
	// in the layout works either; the field is then simply absent from
	// the wire and the client has nothing to compare.
	home string

	// buildStamp is build encoded once as JSON, stamped onto every response
	// beside home so the client can warn on any verb when the builds differ.
	buildStamp json.RawMessage
	// cluster is the name the daemon's config gives the cluster it serves,
	// set at start by identifyCluster. Empty when the config names none.
	cluster string
	// bus keeps a managed local broker's rendered configuration current
	// with the applied teams (brief 10, aae-orc-e9g8i). Nil when this
	// daemon's cluster has no managed bus section.
	bus *bus.Manager
	// lifecycle drives the managed broker as a child of this daemon; nil when
	// the cluster has no managed bus. keepBus asks shutdown to leave it running
	// for the next daemon to adopt (reexec, `marvel stop --keep-bus`).
	lifecycle service.Lifecycle
	keepBus   bool
	// services holds every attached entry by name (MS-8 (a), (h)). The bus
	// entry's Lifecycle is the same value as d.lifecycle, never a second one.
	services map[string]attachedService

	// In-memory ring of the most recent log lines. Always non-nil.
	logs *logbuf.Buffer

	// In-memory ring of structured state-transition events.
	// Always non-nil.
	events *events.Ring

	// Heartbeat auth notices repeat at the offending process's tick rate
	// and never stop on their own, because nothing reaps an orphan. One
	// line per refusal buried a daemon log in a live incident
	// (aae-orc-k58k: 44 refusals in 90s from two orphans at a 2s tick).
	// Throttled per (kind, session) so the condition still announces
	// itself immediately and then stays quiet, reporting how many it
	// swallowed when it next speaks.
	hbAuthMu sync.Mutex
	hbAuth   map[string]*heartbeatAuthNotice
	// refusalMu guards refusalTotals, the count of no-token refusals by cause
	// since this daemon started (refusal.go). Lazily made, so a zero Daemon works.
	refusalMu     sync.Mutex
	refusalTotals map[string]int

	// orphans accumulates stale-token heartbeat refusals into queryable
	// inventory: the positive, self-announcing orphan signal (aae-orc-m4of,
	// k58k). Always non-nil. Marvel reports orphans, it never kills them.
	orphans *orphanRegistry

	// Per-session context and token accountant, fed by the adapter
	// streams through the session manager. Always non-nil.
	usage *usage.Accountant
	// accounts holds the newest rate-limit reading per account, in memory.
	// It is not keyed to a session and is not the heartbeat's data.
	accounts *api.AccountReadings
	// accountSeries keeps the stamped history of those readings, in memory,
	// bounded by a retention and a per-window cap. Always non-nil.
	accountSeries *api.AccountSeries
	// accountWarn reports an account window reaching the cluster's warning
	// level, once per window (marvel#1340).
	accountWarn *accountWarner
	// failoverEval evaluates the failover policies and records the decisions
	// (aae-orc-s4gir). It moves nothing.
	failoverEval *failoverEvaluator
	failoverRun  *failoverRunner
	// failoverDir is Options.FailoverDir.
	failoverDir string
	// accountEvents emits the account window events (aae-orc-pugqi).
	accountEvents     *accountEvents
	accountEventsMu   sync.Mutex
	accountEventsLast time.Time
	// logins is the login expiry service, nil until the daemon builds it
	// (docs/design/native-checks.md section 2).
	logins           *loginService
	accountWarnLevel int // 0 when the cluster turned the warning off
	// limitMenu holds the captured limit-menu samples, the one list the inject
	// refusal (its Menus) and the pane-menu source and limit action read. Production
	// ships none (limitmenu: no sample, no match), so nothing is refused, no extra
	// capture is taken and the source sets nothing until P-UL7 supplies one. Set
	// once, by shippedLimitMenus in the constructor; tests set Menus directly.
	// paneMenu is
	// built from it on first use and held as an Evaluate-only value: the daemon
	// cannot address the source's fields (its capture, its hooks) after the one
	// constructor in panemenu.go has built it, and it keeps no handle on the
	// limit action at all. hostLocation is a test seam: nil means the host's own
	// zone.
	limitMenu    panemenu.Samples
	paneMenu     panemenu.Evaluator
	paneMenuOnce sync.Once
	// paneReads is the pane-read cache behind the COMPOSER and PANE columns.
	paneReads paneCache
	// paneOverride replaces the tmux driver as the pane source for the pane
	// columns. Only tests set it, so the tick and a query can run without tmux.
	paneOverride composerPane
	hostLocation *time.Location
	// paneListBad is true while the register's pane listing is unusable, so
	// the log says when that starts and stops and not on each read.
	paneListBad atomic.Bool

	// metricsWarn keeps a sampler that cannot read the process table
	// from writing the same line every interval for the life of the
	// daemon.
	metricsWarn sync.Once

	// selfExec resolves the path to the running marvel binary. Defaults to
	// selfExecPath; a test names another path, or a failure, through it.
	selfExec func() (string, error)
	// afterRootLock is Options.AfterRootLock. fallback is what it returned.
	afterRootLock func() (fallback string, err error)
	fallback      string

	// accountSeriesDir and accountSeriesRetention are Options.AccountSeriesDir
	// and Options.AccountSeriesRetention. Start attaches the series to the
	// directory once it holds the root lock.
	accountSeriesDir       string
	accountSeriesRetention time.Duration

	// reexec replaces the process image. Defaults to syscall.Exec; tests
	// override it to assert the pre-exec contract without actually
	// handing the process over.
	reexec func(argv0 string, argv []string, envv []string) error
	// handoffProbe asks the exec target whether it can read the credential
	// handoff (reexec_handoff.go); nil probes the target binary itself.
	// handoffMu guards pendingHandoff (prepared by handleReexec so the response
	// can name the outcome) and lastHandoff (the attempt a reexec ran, which
	// shutdown reads to avoid calling a carried credential dropped).
	handoffProbe   func(exe string) error
	handoffMu      sync.Mutex
	pendingHandoff *reexecHandoff
	lastHandoff    *reexecHandoff
	// leafLossCause is why this daemon may start without a leaf credential its
	// broker holds, as far as it can see ("handoff unread"); empty otherwise.
	leafLossCause string
}

// Options configures optional daemon behavior. Zero value disables
// everything optional (matches legacy behavior).
type Options struct {
	// RootLock, when non-empty, is the path of the lock that makes one
	// marvel root one daemon, <root>/run/daemon.lock. Start takes it first,
	// before any other guard, and holds it until the daemon stops. Empty
	// means no lock, as PidFile does, which keeps daemons built directly in
	// tests out of it. cmd/marvel always sets it, from the layout.
	RootLock string
	// AfterRootLock, when non-nil, is called once, right after Start has
	// taken RootLock and before any other guard. It is the seam for keeping a
	// copy of the running build to fall back to (the zero-downtime upgrade
	// chain): the string it returns is the fallback this daemon hands to its
	// own successor. A daemon that did not get the lock never calls it, and a
	// hook that fails is logged and does not stop the start. Nil means none.
	AfterRootLock func() (fallback string, err error)
	// PidFile, when non-empty, is written with the daemon's PID on
	// Start and removed on Stop. If the file already exists and
	// points at a live process, Start refuses with an error.
	PidFile string
	// LogBuffer, when non-nil, is the in-memory log ring the daemon
	// tees its log stream through. When nil, New allocates one at
	// DefaultLogBufferLines. Tests may pre-allocate to inspect.
	LogBuffer *logbuf.Buffer
	// Events, when non-nil, is the structured event ring. When nil,
	// New allocates one at events.DefaultCapacity. Tests may pre-
	// allocate to inspect emitted events.
	Events *events.Ring
	// StateBolt, when non-empty, is the path to the bbolt L2 file the
	// daemon uses for durable state. NewWithOptions calls Store.OpenBolt
	// at this path, rehydrating any existing records into memory. Empty
	// disables persistence (in-memory only) — daemon restart loses
	// state and AdoptOrKill degenerates to kill-all. The CLI defaults
	// this to layout.DaemonBolt() (~/.marvel/state/marvel.bolt).
	// See orc finding-050 / aae-orc-k4e4.
	StateBolt string
	// LegacyCwd is the directory the v1 to v2 store migration stamps on
	// every team that had no root, so it keeps its place. Empty means the
	// daemon's working directory at that start. It matters once: the stamp is
	// written on the first start after the upgrade and never re-read.
	LegacyCwd string
	// ShiftTimeout bounds how long a single shift may run before the team
	// controller declares it stuck, aborts it, and rolls back with a
	// team.shift-timed-out event. Zero keeps the controller's built-in
	// 10-minute default. Exposed so an operator can tune it (and demo the
	// timeout without a 10-minute wait) via the daemon's --shift-timeout
	// flag or MARVEL_SHIFT_TIMEOUT. See aae-orc-sape / ArcavenAE/marvel#88.
	ShiftTimeout time.Duration
	// AccountSeriesDir, when non-empty, is the directory the account series
	// keeps its day files in (one JSONL file per UTC day). The daemon reads the
	// last eight days back when it starts, so quota readings survive a restart.
	// Empty keeps the series in memory only, as tests that build a daemon
	// directly do. The CLI sets it to <home>/state/account-series.
	AccountSeriesDir string
	// FailoverDir, when non-empty, is where the failover decision and proposal
	// logs are kept (marvel home failover/). Empty keeps them in memory.
	FailoverDir string
	// AccountSeriesRetention is how long a day file is kept. Zero or less means
	// api.DefaultPersistRetention, 90 days.
	AccountSeriesRetention time.Duration
	// Reclaim makes the startup reconcile pass destroy marvel-* tmux
	// state this daemon does not own, rather than leaving it running and
	// reporting it. The zero value is the ratified default (leave alone).
	// Exposed as `marvel daemon --reclaim` for the operator who knows the
	// host is theirs and wants it clean. See aae-orc-kvcs.
	Reclaim bool
	// ContextLimits, when non-nil, replaces the shipped model-to-window
	// table the usage accountant resolves denominators against. Tests set
	// it so a fixture's model does not have to be a real shipped entry.
	ContextLimits usage.Table
	// Build is the build this daemon reports over MethodVersion and in its
	// startup log line. The CLI stamps it from its own -ldflags values.
	Build Build
	// CP wires file.put and file.get. The CLI sets it from the layout.
	CP CPWiring
}

// New creates a new daemon with default options.
func New() (*Daemon, error) {
	return NewWithOptions(Options{})
}

// NewWithOptions creates a new daemon with the given options.
func NewWithOptions(opts Options) (*Daemon, error) {
	// First, before any other descriptor is opened and before any child is
	// spawned: the credentials a departing daemon carried across its reexec
	// (reexec_handoff.go). They go into the store below, before attachBus.
	carried, handoff := receiveReexecHandoff()
	// Before anything is exec'd: a daemon started from a Claude Code session
	// carries that session's messaging credential and identity, and reexec,
	// services and tmux would otherwise pass them on (marvel#381).
	scrubbed, serr := seatenv.UnsetInheritedSessionEnv()
	if serr != nil {
		return nil, fmt.Errorf("scrub inherited session env: %w", serr)
	}

	driver, err := tmux.NewDriver()
	if err != nil {
		return nil, fmt.Errorf("init tmux driver: %w", err)
	}

	// The first line an operator reads after a restart or a reexec: which build
	// this process is. startedAt changes on a reexec and the pid does not, so
	// the two together show that a reexec happened (marvel#497).
	log.Printf("marvel daemon %s", opts.Build.Describe(os.Getpid()))

	store := api.NewStore()
	leafLossCause := ""
	switch handoff.State {
	case handoffRead:
		for i := range carried {
			if cerr := store.CreateCredential(&carried[i]); cerr != nil {
				log.Printf("reexec handoff: could not restore credential %q: %v", carried[i].Name, cerr)
			}
			for j := range carried[i].Value {
				carried[i].Value[j] = 0
			}
		}
		log.Printf("reexec handoff: received %d transient credential(s)", len(carried))
	case handoffUnread:
		leafLossCause = causeUnreadText
		log.Printf("reexec handoff: %s: %v; the transient credentials are not restored, push them again", causeUnreadText, handoff.Err)
	}
	if opts.StateBolt != "" {
		if oerr := store.OpenBoltWithOptions(opts.StateBolt, api.BoltOptions{LegacyCwd: opts.LegacyCwd}); oerr != nil {
			return nil, fmt.Errorf("open state bolt at %s: %w", opts.StateBolt, oerr)
		}
		log.Printf("daemon state file: %s (resource_version=%d)", opts.StateBolt, store.ResourceVersion())
	}
	sessMgr := session.NewManager(store, driver)
	// On macOS every seat starts under the deny of the privacy folders and
	// network volumes, with no setting; a role opts out with tcc_deny = false.
	sessMgr.TCCDeny = true
	sessMgr.Libraries = NewLibraryHost()
	teamCtrl := team.NewController(store, sessMgr)
	// Zero leaves the controller on its built-in default (10 minutes);
	// a nonzero value from --shift-timeout / MARVEL_SHIFT_TIMEOUT overrides.
	teamCtrl.ShiftTimeout = opts.ShiftTimeout
	teamCtrl.SetClusterQuietWindow(configuredQuietWindow())
	// Must follow OpenBolt: the controller reads its crash-loop state
	// out of the same bolt file. Before this, a role frozen at
	// MaxRestarts respawned on the first reconcile tick after restart.
	// See aae-orc-qdew.
	if rerr := teamCtrl.RehydrateRoleHealth(); rerr != nil {
		return nil, fmt.Errorf("rehydrate role health: %w", rerr)
	}

	buf := opts.LogBuffer
	if buf == nil {
		buf = logbuf.New(DefaultLogBufferLines)
	}

	evRing := opts.Events
	if evRing == nil {
		evRing = events.NewRing(events.DefaultCapacity)
	}
	evRing.SetTaskResolver(store.TaskOf)
	sessMgr.Events = evRing
	teamCtrl.Events = evRing
	tm := timing.NewRegistry(evRing, time.Now)
	tm.UseProvisionalBudgets()
	driver.SetTiming(tm)
	teamCtrl.Timing = tm
	store.SetTiming(tm)
	// The migration committed before this point; announce what it stamped,
	// once, so an operator can see which teams were pinned to the old
	// directory and declare a root for them.
	for _, st := range store.LegacyStamps() {
		ws, name, _ := strings.Cut(st.TeamKey, "/")
		msg := "placement: legacy daemon cwd " + st.Dir + "; declare a root"
		if linkedWorktree(st.Dir) {
			// Warn, never refuse: the stamp is correct today. But new-window -c
			// on a directory that has since been removed exits 0 and starts the
			// seat in $HOME, with a different cwd and a different trust
			// decision, so the operator should know what the stamp rests on.
			msg += "; this directory is a linked git worktree, and if it is removed the seats will silently start in $HOME"
		}
		log.Printf("daemon: team %s: %s", st.TeamKey, msg)
		events.Emit(evRing, events.Event{
			Kind:      events.KindPlacementLegacyStamped,
			Severity:  events.SeverityWarning,
			Workspace: ws,
			Team:      name,
			Message:   msg,
		})
	}
	// Rows the name rule left out when the store was read back: one event each,
	// beside the log line the store already wrote.
	for _, row := range store.RehydrateSkipped() {
		events.Emit(evRing, events.Event{
			Kind:     events.KindStoreRowSkipped,
			Severity: events.SeverityWarning,
			Message:  row,
		})
	}
	reportInvalidReplicas(store, evRing)
	if len(scrubbed) > 0 {
		msg := "removed inherited session variables: " + strings.Join(scrubbed, ", ")
		log.Printf("daemon: %s", msg)
		events.Emit(evRing, events.Event{
			Kind:     events.KindDaemonEnvScrubbed,
			Severity: events.SeverityWarning,
			Message:  msg,
		})
	}

	// The usage accountant is event-driven, so it needs no goroutine and
	// no interval of its own. *api.Store satisfies its Sink directly.
	limits := opts.ContextLimits
	if limits == nil {
		limits = usage.DefaultTable()
	}
	// One resolver, shared between the accountant and the heartbeat path,
	// so a window learned on either (Claude declares its own in-stream) is
	// visible to the other. The heartbeat path reaches it through the
	// store's injected ContextLimitResolveFunc, whose usage-free signature
	// keeps internal/api from importing internal/usage. See aae-orc-38yr.
	resolver := usage.NewResolver(limits)
	acct := usage.New(store, resolver, usage.WithEvents(evRing))
	sessMgr.Usage = acct
	store.SetContextLimitResolver(func(workspace, harness, model string, args []string, manifestLimit, feedLimit int, redirection api.BackendRedirection) (int, string) {
		limit, src, _ := resolver.Resolve(usage.Request{
			Workspace:     workspace,
			Harness:       harness,
			StreamModel:   model,
			RuntimeArgs:   args,
			ManifestLimit: manifestLimit,
			FeedLimit:     feedLimit,
			Redirection:   redirection,
		})
		return limit, string(src)
	})

	// Resolved once at construction rather than per response: the home
	// cannot change under a running daemon, and a failure here is not
	// worth refusing to start over. An empty home means the field is
	// absent on the wire.
	var home string
	if layout, lerr := paths.Default(); lerr == nil {
		home = layout.Home
	}

	d := &Daemon{
		build:         opts.Build,
		readHostName:  os.Hostname,
		readBootID:    func() string { return bootid.Hash(bootid.Host()) },
		cpWiring:      opts.CP,
		startedAt:     time.Now().UTC(),
		store:         store,
		sessMgr:       sessMgr,
		teamCtrl:      teamCtrl,
		driver:        driver,
		limitMenu:     shippedLimitMenus(),
		pidFile:       opts.PidFile,
		reclaim:       opts.Reclaim,
		home:          home,
		logs:          buf,
		events:        evRing,
		timing:        tm,
		usage:         acct,
		accounts:      api.NewAccountReadings(),
		accountSeries: api.NewAccountSeries("", api.DefaultSeriesRetention),
		orphans:       newOrphanRegistry(),
		reexec:        syscall.Exec,

		leafLossCause: leafLossCause,
		rootLockPath:  opts.RootLock,
		afterRootLock: opts.AfterRootLock,

		accountSeriesDir:       opts.AccountSeriesDir,
		accountSeriesRetention: opts.AccountSeriesRetention,
		failoverDir:            opts.FailoverDir,
		failoverEval:           newFailoverEvaluator(""),
	}
	teamCtrl.Suspended = d.clusterSuspended
	driver.SetSuspendGate(d.clusterSuspended)

	// The build is fixed for this process image, so its stamp is encoded once.
	// A Build is plain strings and a bool, so this cannot fail in practice; if
	// it did, replies would go out unstamped, as from an older daemon.
	if raw, err := json.Marshal(opts.Build); err != nil {
		log.Printf("warning: encode build stamp: %v", err)
	} else {
		d.buildStamp = raw
	}
	// The controller evaluates count-shaped admission clauses on its own
	// (store counts, no meter). This seam is what lets InitiateShift also
	// evaluate a cumulative clause without internal/team importing
	// internal/usage. See aae-orc-qiay.
	teamCtrl.Snapshots = d
	// The max-age shift trigger asks a seat for its handoff the way an
	// operator would, with literal keystrokes and Enter (marvel#437 D5). It is
	// a draft typed into a seat, so it is recorded like any inject, from marvel.
	teamCtrl.Notify = d.notifyHandoff
	// A retiring seat's last screen is saved before its pane is killed, and a
	// team a reconcile pass prunes has its broker user revoked after the pass,
	// as marvel delete team does (docs/design/work-prune.md sections 5, 6.3).
	teamCtrl.CaptureScreen = d.captureRetiredScreen
	if home != "" {
		teamCtrl.RetiredDir = filepath.Join(home, "retired")
	}
	teamCtrl.OnPruned = func([]string) { d.regenerateBus("prune") }
	// Each seat's read-only views are built at spawn by the session manager
	// and followed on a tick here (marvel#609).
	if layout, lerr := paths.Default(); lerr == nil {
		d.registerDir = layout.RegisterDir()
		d.views = &view.Keeper{ViewsDir: layout.ViewsDir(), Events: evRing, Declared: d.viewDeclarations}
		d.views.OnMoved = teamCtrl.NoteViewMoved
		d.views.Held = teamCtrl.ViewTreesHeld
		teamCtrl.SealViewTrees = d.views.Seal
		sessMgr.Views = d.views
	}
	d.composerClient = d.workspaceIsClient
	return d, nil
}

// notifyHandoff types a marvel notice into a seat: the max-age handoff request
// or a view notice, named by origin and recorded as injector=marvel:<origin>.
// The text is typed text like any inject, so it passes the same pre-flight: a codex seat on
// its update menu since spawn reads as quiet, which is the seat this stage
// picks, and a claude seat sitting on the usage-limit menu is refused too
// (marvel#559).
func (d *Daemon) notifyHandoff(sess api.Session, text, origin string) error {
	injector := "transport=daemon injector=marvel:" + origin
	if sess.PaneID == "" {
		return fmt.Errorf("session %s has no pane", sess.Key())
	}
	if why := preflightRefusal(d.driver, sess, composer.ReaderFor(sess.Runtime.Name), d.limitMenu.Menus); why != "" {
		emitInjectRefused(d.events, sess, why, injector)
		return fmt.Errorf("%s not sent to %s: %s", noticeNoun(origin), sess.Key(), why)
	}
	// The same bare-digit refusal as an inject, with no flag to lift it: a text
	// that starts with a menu digit is not typed into a pane the capture cannot
	// place.
	if startsWithMenuDigit(daemonrpc.InjectParams{Text: text, Literal: true, Enter: true}) {
		if why := bareDigitRefusal(d.driver, sess, composer.ReaderFor(sess.Runtime.Name), d.limitMenu.Menus); why != "" {
			emitInjectRefused(d.events, sess, why, injector)
			return fmt.Errorf("%s not sent to %s: %s", noticeNoun(origin), sess.Key(), why)
		}
	}
	if err := d.driver.SendKeys(sess.PaneID, text, true, true); err != nil {
		return err
	}
	recordInject(d.events, sess, daemonrpc.InjectParams{Text: text, Literal: true, Enter: true}, "", injector)
	return nil
}

// noticeNoun names what a refused notice was, for the error text the team
// records: the max-age and context-pressure asks are handoff requests,
// anything else is a notice.
func noticeNoun(origin string) string {
	if origin == team.NoticeMaxAge || origin == team.NoticeContextPressure || origin == team.NoticeRetire || origin == team.NoticeManual || origin == team.NoticeFailover {
		return "handoff"
	}
	return "notice"
}

// Usage returns the daemon's context and token accountant. Exported for
// tests and for the read-side consumers (admission control, shift
// triggers) that will hold it as a usage.Reader.
func (d *Daemon) Usage() *usage.Accountant { return d.usage }

// LogBuffer returns the daemon's in-memory log ring. Callers can
// hook it into log.SetOutput to tee stderr into the buffer; the
// daemon process does this in cmd/marvel.
func (d *Daemon) LogBuffer() *logbuf.Buffer { return d.logs }

// Start starts the daemon: listens on a Unix socket and starts reconciliation.
// A TCP address ("host:port") is refused: the listener serves every connection
// as the local admin, and the authenticated remote route is the mrvl://
// listener. Example: "~/.marvel/run/marvel.sock".
func (d *Daemon) Start(socketPath string) (err error) {
	// First act, before any lock or file is taken: a refused start leaves
	// nothing behind.
	if err := paths.RefuseTCPListen(socketPath); err != nil {
		return err
	}

	// One root is one daemon. This is the first act, before the pid file
	// guard, the socket lock and attachServices: a daemon that loses it must
	// never reach the broker, the same rule the pid file guard states below.
	// A start that fails after taking it gives it back, so a failed start
	// leaves the root free.
	if d.rootLockPath != "" {
		lock, lerr := lockRoot(d.rootLockPath)
		if lerr != nil {
			return lerr
		}
		d.rootLock = lock
		defer func() {
			if err != nil {
				d.rootLock.release()
				d.rootLock = nil
			}
		}()
		if d.afterRootLock != nil {
			fb, herr := d.afterRootLock()
			if herr != nil {
				log.Printf("start: the after-lock hook failed: %v", herr)
			}
			d.fallback = fb
		}
	}

	// The series directory is read and pruned only by the daemon that holds the
	// root: one that lost the lock above never reaches it. Readings that cannot
	// be kept are not worth refusing to start over; the series still answers
	// from memory.
	eventsDir := ""
	if d.accountSeriesDir != "" {
		if err := d.accountSeries.Attach(d.accountSeriesDir, d.accountSeriesRetention, time.Now()); err != nil {
			log.Printf("warning: account series not persisted: %v", err)
		} else {
			d.seedAccountReadings(time.Now().UTC())
			eventsDir = d.accountSeriesDir
		}
	}
	// The account window events remember what they said beside the series, so a
	// restart does not say a crossing again.
	d.accountEvents = newAccountEvents(d.events, eventsDir)
	// The failover logs are written only by the daemon that holds the root,
	// like the series above.
	d.failoverEval = newFailoverEvaluator(d.failoverDir)

	// Refuse to start if a pid file already points at a live process.
	if d.pidFile != "" {
		if err := checkPidFileFree(d.pidFile); err != nil {
			return err
		}
	}

	network := daemonrpc.ListenNetwork(socketPath)

	if network == "unix" {
		if err := paths.CheckSocketPath(socketPath); err != nil {
			return err
		}
		// Take the lock BEFORE unlinking. Removing the socket
		// unconditionally is how a live daemon got left unreachable when
		// a second one exited on the same path; holding the lock means
		// the path we are about to unlink is nobody else's.
		lock, err := lockSocketPath(socketPath)
		if err != nil {
			return err
		}
		d.socketLock = lock
		_ = os.Remove(socketPath)
	}

	ln, err := net.Listen(network, socketPath)
	if err != nil {
		return fmt.Errorf("listen %s (%s): %w", socketPath, network, err)
	}
	d.listener = ln
	d.sessMgr.SocketPath = socketPath
	d.teamCtrl.SocketPath = socketPath

	if d.pidFile != "" {
		if err := writePidFile(d.pidFile); err != nil {
			_ = ln.Close()
			return err
		}
	}

	// After the guards that stop a second daemon, and before any request.
	d.attachCP()

	// The bus comes up after the pidfile guard and before the reconcile
	// loop: a daemon that lost the pidfile race must never reach another
	// daemon's broker, and no session may spawn before there is a bus to
	// hand it. A managed bus that cannot start is a start failure, the
	// tmux posture.
	d.loadScheduleHistoryMax(socketPath)
	d.loadHostVitals(socketPath)
	d.loadCredentialReveal(socketPath)
	d.loadRemoteAttach(socketPath)
	d.loadUnknownKeys(socketPath)
	d.loadAccountWarn(socketPath)
	d.loadSeatEnv(socketPath)
	d.loadLoginExpiry(socketPath)
	d.loadFailoverMoves(socketPath)
	d.identifyCluster(socketPath)
	d.loadSuspendRecord(socketPath)
	d.loadResumeJournal(socketPath)
	held := d.resolveSuspendAtStart()
	if err := d.attachServices(socketPath); err != nil {
		_ = ln.Close()
		if d.pidFile != "" {
			_ = os.Remove(d.pidFile)
		}
		return err
	}

	// Serve before adopting. Adoption calls tmux, and a hung tmux used to hold
	// the whole start behind it, so no client could even ask what was wrong
	// (marvel#716). Until adoption finishes only the read methods answer
	// (startingAllows); the reconcile loop below still starts after adoption,
	// so nothing spawns against a store that has not been reconciled.
	ctx, cancel := context.WithCancel(context.Background())
	d.ctx, d.cancel = ctx, cancel
	d.adopt = func() error { return d.adoptAndRun(ctx, socketPath, network) }
	if held {
		d.suspendHeld.Store(true)
	} else {
		d.adoptingSince.Store(time.Now().UnixNano())
	}

	// Accept connections.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-ctx.Done():
					return
				default:
					log.Printf("accept: %v", err)
					continue
				}
			}
			go d.handleConn(conn)
		}
	}()

	// A suspended cluster's tmux server is stopped, so adoption, the
	// liveness pass and every loop below would wait on it (marvel#716). The
	// daemon serves and does nothing else until resume (SR-E).
	if held {
		log.Printf("marvel daemon listening on %s (%s); cluster suspended: no adoption and no tmux call until resume", socketPath, network)
		return nil
	}

	return d.adoptAndRun(ctx, socketPath, network)
}

// adoptAndRun is the part of Start that follows serving: adopt the live tmux
// state, settle the convergence posture, re-project policies, and start the
// loops. A held start skips it, and resume runs it once the recorded
// processes have been resumed, so the same code answers both.
func (d *Daemon) adoptAndRun(ctx context.Context, socketPath, network string) error {
	// Reconcile marvel-* tmux state against recorded intent. Panes that
	// match the rehydrated intent are adopted; anything else is LEFT
	// RUNNING and reported, unless the operator asked to reclaim.
	//
	// Kill used to be the default here, and without L2 the store is
	// empty, so it degenerated to kill-all (ArcavenAE/marvel#13's
	// CleanupOrphanTmux fix, orc finding-050). That is what let an
	// ordinary `marvel daemon` destroy another daemon's entire running
	// fleet. Reversed 2026-08-07 per docs/design/daemon-isolation.md
	// decision 5: err on accumulation, not destruction.
	d.sessMgr.CheckSecretDirs()
	// The start-up sweep of the secrets directory, before any pane is adopted or
	// spawned (I-872 S7).
	d.sessMgr.SweepSecretFiles()
	reconcile, what := d.sessMgr.AdoptOrLeave, "AdoptOrLeave"
	if d.reclaim {
		reconcile, what = d.sessMgr.AdoptOrReclaim, "AdoptOrReclaim"
	}
	if _, _, err := reconcile(); err != nil {
		log.Printf("%s on startup: %v", what, err)
	}

	// Decide the convergence posture from what adoption actually reclaimed,
	// then hold anything cold at the start line. RefreshLiveness reaps records
	// whose panes did not survive (a host reboot leaves stale Running rows), so
	// InitConvergencePosture reads true live presence: a team with surviving
	// panes converges (its fleet is running — maintain it), a team with none
	// holds until `marvel converge`. This runs BEFORE the reconcile loop so a
	// stale bolt can never cold-spawn a fleet on start. See aae-orc-cxdf/rwiw.
	//
	// StartCold decides which cold teams resume on boot from a snapshot taken
	// before the reap, then reaps, holds and resumes in that order
	// (docs/design/resume-on-boot.md section 2.2).
	if perr := d.teamCtrl.StartCold(d.bootConfig()); perr != nil {
		log.Printf("init convergence posture: %v", perr)
	}
	d.logConvergencePosture()

	// Re-project policies for the sessions adoption just reclaimed. Until
	// aae-orc-d6sc, Reproject had exactly ONE caller — the manifest-apply
	// path below — so a daemon restart or `daemon reexec` left every adopted
	// agent reading whatever settings file it was given at spawn. Two
	// consequences, and the second is the one d6sc is about: an edited policy
	// did not reach a running agent until someone re-applied a manifest
	// (contradicting design principle 4), and a statusline hook baking a
	// version-pinned binary path was never refreshed after an upgrade.
	//
	// This runs AFTER RefreshLiveness so the store reflects true live
	// presence — Reproject skips sessions that are not alive, and a stale
	// Running row would otherwise waste a projection attempt.
	//
	// It narrows the d6sc orphan window rather than closing it: nothing here
	// helps between a package prune and the next daemon event. The stable
	// indirection that would close it is daemon-side and still reserved.
	if n := d.sessMgr.Reproject(); n > 0 {
		log.Printf("startup: re-projected policy for %d adopted session(s)", n)
	}
	d.adoptingSince.Store(0)
	// A stop that arrived during adoption has already run shutdown; do not
	// start loops behind it.
	if ctx.Err() != nil {
		return errStoppedWhileStarting
	}

	// Announced from Start, not from the constructor. cmd/marvel installs
	// log.SetOutput (log ring plus the optional --log-file) only after
	// NewWithOptions returns, so a line written during construction reaches
	// bare stderr and neither `marvel daemon logs` nor the log file. This is
	// the one observability affordance for the in-memory token window, so it
	// has to land where the docs say it lands.
	d.logTokenBudgetWindows()

	// Start team reconciliation loop.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.teamCtrl.Run(ctx, ReconcileInterval)
	}()

	// The limited condition is evaluated on its own tick so it ends at its
	// reset time even if no reading arrives.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.RunLimits(ctx, ReconcileInterval)
	}()

	// A stream spend held by its write interval goes out on a tick, so a seat that
	// goes quiet leaves the file at most one interval and one tick behind
	// (marvel#777).
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.RunSpendFlush(ctx, ReconcileInterval)
	}()

	// Tokens whose revoke failed when their seat ended are retried on a tick;
	// the seat's end is reported only once.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.RunBrokerRetry(ctx, ReconcileInterval)
	}()

	// The watcher reads each interactive seat's mail on its own tick, a sibling
	// loop and never part of the reconcile pass (docs/design/
	// watcher-mail-age-first-slice.md).
	d.startWatcher(ctx)

	// The register's pull file is rewritten on the reconcile tick, a sibling
	// loop so a slow write cannot hold a reconcile pass up.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.RunRegisterPull(ctx, ReconcileInterval)
	}()

	// Start the process sampler. Sibling of the reconcile loop rather
	// than a step inside it: sampling reads the process table and takes
	// no part in reconciliation, so it should not be able to slow a
	// reconcile pass down.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.RunMetrics(ctx, MetricsInterval)
	}()

	d.startWatchdog(ctx)
	d.startLoginExpiry(ctx)
	d.startTxUsage(ctx)
	if d.views != nil {
		d.startViews(ctx)
	}

	d.loopsStarted.Store(true)
	log.Printf("marvel daemon listening on %s (%s)", socketPath, network)
	return nil
}

// StartMRVL starts the mrvl:// listener (embedded SSH server) alongside
// the Unix/TCP listener. The daemon generates a host key on first run
// and authenticates clients against ~/.marvel/authorized_keys.
// If addr has no port, defaults to 6785.
func (d *Daemon) StartMRVL(addr string) error {
	if addr == "" {
		addr = ":" + DefaultMRVLPort
	}
	if !strings.Contains(addr, ":") {
		addr = addr + ":" + DefaultMRVLPort
	}
	srv, err := newSSHServer(d)
	if err != nil {
		return fmt.Errorf("init ssh server: %w", err)
	}
	d.sshServer.Store(srv)
	return srv.Start(addr)
}

// Detach shuts the daemon down and leaves every agent it manages
// running. The reconciler and listeners stop, durable state is
// checkpointed and the bolt file released, and no tmux pane is touched,
// so the next daemon start rehydrates the same recorded intent and
// AdoptOrKill reclaims the live panes. This is the SIGINT/SIGTERM path
// and what plain `marvel stop` does.
//
// Detaching rather than tearing down is what makes the graceful path as
// recoverable as an ungraceful one: before this split, Stop deleted
// every session and killed every pane before closing bolt, so adoption
// could only ever fire after a kill -9. See aae-orc-1aoe.
//
// Detach is also the first half of in-place self-update
// (aae-orc-zk5r): checkpoint, release the bolt file, then syscall.Exec
// the replacement binary, which comes back up and adopts. Nothing here
// assumes the process is about to exit.
func (d *Daemon) Detach() { d.shutdown(false) }

// Stop shuts the daemon down and destroys what it manages: every
// workspace's sessions are deleted and its tmux session killed before
// durable state is closed. This is `marvel stop --teardown`, for the
// operator who wants the machine clean, and the path tests use.
func (d *Daemon) Stop() { d.shutdown(true) }

// Checkpoint flushes durable state to disk without stopping anything.
// The seam for a self-update that execs without a full Detach
// (aae-orc-zk5r). No-op when persistence is disabled.
func (d *Daemon) Checkpoint() error { return d.store.Checkpoint() }

// Reexec replaces the running daemon's process image with a fresh exec
// of the marvel binary at its current path, argv and environment
// preserved, without stopping any managed agent. It detaches first
// (the reconciler and listeners stop, durable state is checkpointed,
// the bolt file is released, every pane is left running), then execs.
// The successor process re-opens the same bolt, re-binds the same
// socket, and adopts the live panes via AdoptOrKill.
//
// This is the in-place self-update path (aae-orc-zk5r). It composes with
// `marvel upgrade`, which fetches and installs the new binary on disk:
// upgrade replaces the bytes, Reexec adopts them. The two stay distinct
// verbs so "install a new binary" and "adopt it without dropping agents"
// never fight over one name.
//
// The binary path resolves before the detach, so a resolution failure
// leaves the daemon serving. On success syscall.Exec does not return.
// Reexec returns an error only if the exec syscall itself fails, which
// happens after the detach: the daemon has stopped serving but its
// agents survive, and a fresh daemon start adopts them.
func (d *Daemon) Reexec() error {
	exe, err := d.resolveSelf()
	if err != nil {
		return err
	}
	return d.ReexecTo(exe)
}

// ReexecTo is Reexec into the binary at exe. The caller has already resolved
// and checked exe, so a refusal leaves the daemon serving.
func (d *Daemon) ReexecTo(exe string) error {
	// Detach checkpoints durable state, releases the bolt file, and stops
	// serving without touching a pane. Its own doc names this as the first
	// half of self-update. The broker stays up too: the successor adopts it
	// by pidfile and listener, and the agents' shims never see a drop.
	//
	// The credential handoff is prepared first (reexec_handoff.go): handleReexec
	// has usually done it already so its response could name the outcome. It
	// asks the target before it creates anything, and every path that cannot
	// carry says so in the log (aae-orc-4h9xp).
	h := d.takeHandoff()
	if h == nil {
		h = d.prepareHandoff(exe)
	}
	d.handoffMu.Lock()
	d.lastHandoff = h
	d.handoffMu.Unlock()
	d.keepBus = true
	d.Detach()
	return d.execWithHandoff(exe, h)
}

// resolveSelf is the daemon's path to its own binary: the selfExec seam when a
// test set one, otherwise selfExecPath. A Daemon built as a bare literal in a
// test has no seam set, and gets the real resolution.
func (d *Daemon) resolveSelf() (string, error) {
	if d.selfExec != nil {
		return d.selfExec()
	}
	return selfExecPath()
}

// selfExecPath resolves the path to the running marvel binary for
// re-exec. Linux reports /proc/self/exe; after `marvel upgrade` replaces
// the binary in place the kernel appends " (deleted)" to the old inode's
// symlink target, so trim it; the replacement lives at the cleaned path.
func selfExecPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve marvel binary path: %w", err)
	}
	return cleanExecPath(exe), nil
}

// cleanExecPath strips the " (deleted)" suffix the Linux kernel appends
// to /proc/self/exe once the running binary's inode is replaced. The
// replacement binary lives at the cleaned path.
func cleanExecPath(p string) string {
	return strings.TrimSuffix(p, " (deleted)")
}

func (d *Daemon) shutdown(teardown bool) {
	// Transient credentials live only in memory, so a detach, reexec, or
	// teardown drops them (brief 9 S4). The successor starts empty and cannot
	// know what was lost, so name it here, in the departing process that still
	// holds them. The log line is durable; the event serves a live watcher.
	if n := len(d.store.ListCredentials()) - d.handoffCarriedCount(); n > 0 {
		msg := fmt.Sprintf("%d transient credential(s) dropped; push them again once the daemon is back", n)
		events.Emit(d.events, events.Event{
			Kind:     events.KindCredentialTransientDropped,
			Severity: events.SeverityWarning,
			Message:  msg,
		})
		log.Printf("%s: %s", events.KindCredentialTransientDropped, msg)
	}

	// With a suspend record the seats stay frozen, the record stays, and the
	// next daemon serves it: a teardown would call tmux against a stopped
	// server, so it becomes a detach (design section 3, Shutdown).
	if teardown && d.suspendRec.Load() != nil {
		log.Printf("suspend record set: teardown skipped; the seats stay frozen for the next daemon")
		teardown = false
	}

	if d.cancel != nil {
		d.cancel()
	}

	if srv := d.sshServer.Load(); srv != nil {
		srv.Stop()
	}

	addr := ""
	if d.listener != nil {
		addr = d.listener.Addr().String()
		_ = d.listener.Close()
	}
	d.wg.Wait()
	// A check runs in its own process group and its limit is held here, so one
	// left running would never be ended.
	if d.sessMgr != nil {
		d.sessMgr.StopChecks()
	}

	// The daemon's loops are done, but a request handler is not under d.wg and
	// can still reach the keeper. Close marks it closed, so no prepared build
	// and no view.refresh starts after it, and it cancels and waits for those
	// in flight, before teardown removes the seats' view directories and before
	// the daemon exits (marvel#1116, marvel#1119).
	if d.views != nil {
		d.views.Close()
	}

	if teardown {
		for _, ws := range d.store.ListWorkspaces() {
			if err := d.sessMgr.CleanupWorkspace(ws.Name); err != nil {
				log.Printf("cleanup workspace %s: %v", ws.Name, err)
			}
		}
	}

	// The broker's lifetime is the daemon's unless the departing daemon is
	// handing over (reexec, --keep-bus). Teardown always takes it down.
	// After wg.Wait so no reconcile tick can spawn against a bus that is
	// on its way out.
	d.stopBus(teardown)

	// Flush before releasing the file handle: on the detach path the
	// records written here are exactly what the next start adopts from.
	// Both calls are no-ops when persistence is disabled.
	// The alive stamp goes in first, so the file a resume on boot reads says
	// when this daemon last ran (RB3). Teardown and detach both write it.
	if err := d.store.PersistAliveStamp(time.Now().UTC()); err != nil && !errors.Is(err, api.ErrBoltNotOpen) {
		log.Printf("alive stamp: %v", err)
	}
	if err := d.store.Checkpoint(); err != nil {
		log.Printf("checkpoint state: %v", err)
	}
	if err := d.store.CloseBolt(); err != nil {
		log.Printf("close bolt: %v", err)
	}

	// Only remove socket file for Unix sockets. Unlink before releasing
	// the lock, so no other daemon can bind the path in between and have
	// this one delete its socket.
	if addr != "" && daemonrpc.ListenNetwork(addr) == "unix" {
		_ = os.Remove(addr)
	}
	d.socketLock.release()
	d.socketLock = nil
	d.rootLock.release()
	d.rootLock = nil
	if d.pidFile != "" {
		_ = os.Remove(d.pidFile)
	}
	if teardown {
		log.Println("marvel daemon stopped, agents torn down")
		return
	}
	log.Printf("marvel daemon detached, %d session(s) left running", len(d.store.ListSessions()))
}

// writePidFile creates/overwrites pidfile with the current PID.
func writePidFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), paths.ModeDir); err != nil {
		return fmt.Errorf("create pidfile dir: %w", err)
	}
	data := []byte(fmt.Sprintf("%d\n", os.Getpid()))
	if err := os.WriteFile(path, data, paths.ModeKnownHosts); err != nil {
		return fmt.Errorf("write pidfile %s: %w", path, err)
	}
	return nil
}

// checkPidFileFree refuses to start if pidfile names a running process.
// Stale pidfiles (process no longer exists) are quietly replaced.
func checkPidFileFree(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read pidfile %s: %w", path, err)
	}
	pid, ok := pidfile.Parse(string(data))
	if !ok {
		// Corrupt pidfile, or one whose number is no pid: treat as stale.
		return nil
	}
	if err := signalPID(pid); err == nil {
		return fmt.Errorf("pidfile %s names live process %d — another daemon already running", path, pid)
	}
	return nil
}

// signalPID is the "is it alive" probe: signal 0 sends nothing and reports
// whether the process exists. A seam, so a test never signals a pid it did not
// start.
var signalPID = func(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Signal(syscall.Signal(0))
}

func (d *Daemon) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	// The local unix socket is the daemon owner, so it is admin. The peer uid
	// rides on the caller for the verbs that admit only the daemon's own user.
	d.handleRWCAs(conn, localCallerFor(conn))
}

// handleRWC processes one request on rwc as the local admin caller. The SSH
// transport uses handleRWCAs with the authenticated key's scope instead.
func (d *Daemon) handleRWC(rwc io.ReadWriteCloser) {
	d.handleRWCAs(rwc, localCaller())
}

// handleRWCAs processes a single JSON-RPC request/response on any
// io.ReadWriteCloser as the given caller. Both the Unix socket (local admin)
// and SSH channels (the authenticated key's scope) reach it.
func (d *Daemon) handleRWCAs(rwc io.ReadWriteCloser, c caller) {
	defer func() { _ = rwc.Close() }()

	var req daemonrpc.Request
	bounded := &boundedReader{r: rwc, limit: maxRequestBytes}
	err := json.NewDecoder(bounded).Decode(&req)
	if err == nil && bounded.over() {
		// The decoder can finish a value on the read that crossed the limit
		// and drop that read's error, so the count is checked as well.
		err = errRequestTooLarge
	}
	if err != nil {
		resp := daemonrpc.Response{Error: fmt.Sprintf("decode request: %v", err)}
		if errors.Is(err, errRequestTooLarge) {
			resp = daemonrpc.Response{Error: fmt.Sprintf("%v: over %s", errRequestTooLarge, daemonrpc.BoundText(bounded.limit))}
		}
		_ = json.NewEncoder(rwc).Encode(d.stamp(resp))
		return
	}

	// events.watch is the one method that answers with many responses
	// on the same connection, so it is routed here, where the handler
	// can keep rwc, instead of through dispatchAs, which returns one
	// Response. Scope is enforced the same way first.
	if req.Method == daemonrpc.MethodEventsWatch {
		if resp, refused := d.scopeRefusal(req, c); refused {
			_ = json.NewEncoder(rwc).Encode(d.stamp(resp))
			return
		}
		d.handleEventsWatch(rwc, req.Params)
		return
	}

	if req.Method == daemonrpc.MethodRunSandboxed {
		// A run lives as long as its connection: the seat hanging up, or dying,
		// ends the request and the daemon kills the child.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { _, _ = io.Copy(io.Discard, rwc); cancel() }()
		c.ctx = ctx
	}
	resp := d.recoverRequest(req.Method, func() daemonrpc.Response { return d.dispatchAs(req, c) })
	_ = json.NewEncoder(rwc).Encode(d.stamp(resp))
}

// recoverRequest runs one request's handler and turns a panic into an error
// Response and a logged stack, so one bad request cannot take down the
// process every operator and every adopted agent depends on. marvel#365 was
// a scale request doing exactly that, from a local or an mrvl:// caller.
//
// It is scoped to the request boundary on purpose. The reconcile ticker is
// not wrapped: a panic there is a bug to fix where it happens, and a recover
// in the loop would hide the next one.
func (d *Daemon) recoverRequest(method string, handle func() daemonrpc.Response) (resp daemonrpc.Response) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("request %s panicked: %v\n%s", method, r, debug.Stack())
			resp = daemonrpc.Response{Error: fmt.Sprintf("internal error handling %s: %v", method, r)}
		}
	}()
	return handle()
}

// reportInvalidReplicas names every stored role whose replica count is outside
// the scale bounds, once at startup. A negative row can only come from a daemon
// that predates the marvel#365 check, and one above the maximum from a daemon
// that predates the upper bound. It is reported and left as it is:
// refusing to start would strand the adopted agents, and rewriting stored
// state silently would hide what happened (SOUL section 5). planRole treats
// it as steady until the operator scales the role.
func reportInvalidReplicas(store *api.Store, sink events.Emitter) {
	for _, t := range store.ListTeams() {
		for _, r := range t.Roles {
			if err := api.ValidateReplicas(t.Key(), r.Name, r.Replicas); err != nil {
				msg := err.Error() + "; left as stored and treated as steady, run marvel scale to set a valid count"
				log.Printf("startup: %s", msg)
				events.Emit(sink, events.Event{
					Kind:      events.KindRoleReplicasInvalid,
					Severity:  events.SeverityWarning,
					Workspace: t.Workspace,
					Team:      t.Name,
					Role:      r.Name,
					Message:   msg,
				})
			}
		}
	}
}

// stamp records which daemon answered and which build it is. It sits on the
// write path rather than in the 14 handlers so no method can be added without
// it, and it covers the decode-error reply too: a malformed request answered by
// the wrong daemon is worth attributing as much as a successful one.
func (d *Daemon) stamp(resp daemonrpc.Response) daemonrpc.Response {
	resp.DaemonHome = d.home
	resp.DaemonBuild = d.buildStamp
	// Read live: a daemon outlives a rename. A Daemon built without New has
	// no reader and sends no name, as does a failed read.
	if d.readHostName != nil {
		if name, err := d.readHostName(); err == nil {
			resp.DaemonHost = daemonrpc.ShortHost(name)
		}
	}
	resp.Starting = d.adoptingSince.Load() != 0
	return resp
}

// dispatch routes a request as the local admin caller. The local socket path
// and the daemon's own tests use it; the SSH transport uses dispatchAs with
// the authenticated key's scope.
func (d *Daemon) dispatch(req daemonrpc.Request) daemonrpc.Response {
	return d.dispatchAs(req, localCaller())
}

// scopeRefusal applies the caller's scope to a method. The returned
// Response is the refusal to send when refused is true. Shared by
// dispatchAs and the streaming path so no method can reach a handler
// without passing it.
func (d *Daemon) scopeRefusal(req daemonrpc.Request, c caller) (daemonrpc.Response, bool) {
	if !methodAllowedForScope(req.Method, c.scope) {
		who := c.fingerprint
		if who == "" {
			who = "local"
		}
		log.Printf("scope refused: method %q not permitted for %s key %s", req.Method, c.scope, who)
		return daemonrpc.Response{Error: fmt.Sprintf("method %q is not permitted for a %s key", req.Method, c.scope)}, true
	}
	if methodRequiresLocal(req.Method) && !c.local {
		log.Printf("local-only refused: method %q attempted over mrvl:// by key %s", req.Method, c.fingerprint)
		return daemonrpc.Response{Error: fmt.Sprintf("method %q is only available on the local unix socket", req.Method)}, true
	}
	return daemonrpc.Response{}, false
}

// ErrDaemonStarting is the refusal a method gets while the daemon is still
// adopting tmux state. It is retryable and says nothing about the request, so
// a caller matches it on Response.Starting and the text and tries again; it
// never reaches a handler, so it cannot count toward a session's health.
var ErrDaemonStarting = errors.New("daemon is starting: adopting tmux state, retry")

// ErrReportDeferred is the refusal heartbeat, bus.beat and account.limits get while the
// daemon is adopting. It wraps ErrDaemonStarting and is a different text, so a
// producer can tell "try again after the start" from any verdict on its token
// or its session. It is sent before the handler runs, so it never reaches a
// session's health, its FailureCount or the orphan registry, and it is never
// the token-mismatch refusal.
var ErrReportDeferred = fmt.Errorf("report deferred: %w", ErrDaemonStarting)

// ErrClusterSuspended is the refusal every method outside startingMethods
// gets from a daemon that started with a suspended record and is serving
// without adopting.
var ErrClusterSuspended = errors.New("cluster suspended; run marvel resume")

// errStoppedWhileStarting is what Start returns when a stop arrived during
// adoption and shutdown has already run.
var errStoppedWhileStarting = errors.New("daemon stopped while starting")

// startingAllows reports whether req may run while the daemon is adopting.
func startingAllows(req daemonrpc.Request) bool {
	if req.Method == "stop" {
		teardown, _, err := stopMode(req.Params)
		// A malformed stop reaches the handler, which refuses it; it cannot
		// tear anything down.
		return err != nil || !teardown
	}
	// resume is how a held daemon, or one that suspended while running, ends
	// the hold, so it must be served while held.
	return startingMethods[req.Method]
}

// dispatchAs enforces the caller's scope, then routes the request. A method
// the scope does not permit is refused before any handler runs.
func (d *Daemon) dispatchAs(req daemonrpc.Request, c caller) daemonrpc.Response {
	start := time.Now()
	resp := d.dispatchUntimed(req, c)
	method := req.Method
	if !servedMethods[method] {
		// One site for every method the daemon does not serve, whichever
		// refusal answered it, so a client cannot mint a site of its own by
		// inventing a name.
		method = "other"
	}
	d.timing.Record(timing.RPCSite(method), time.Since(start))
	return resp
}

// unknownMethodPrefix starts the error dispatchUntimed returns for a method it
// does not serve; dispatchAs reads it to bucket those calls together.
const unknownMethodPrefix = "unknown method: "

func (d *Daemon) dispatchUntimed(req daemonrpc.Request, c caller) daemonrpc.Response {
	if resp, refused := d.scopeRefusal(req, c); refused {
		// A key trying the file channel without the scope is in the record (U1).
		d.auditCPEarly(req.Method, c, cpRefuseCheck("A4", "scope", "the key's scope may not call cp"))
		return resp
	}
	if d.suspendHeld.Load() && !startingAllows(req) {
		return daemonrpc.Response{Error: ErrClusterSuspended.Error()}
	}
	if d.adoptingSince.Load() != 0 && !startingAllows(req) {
		if reportDeferredMethods[req.Method] {
			return daemonrpc.Response{Error: ErrReportDeferred.Error(), Starting: true}
		}
		return daemonrpc.Response{Error: ErrDaemonStarting.Error(), Starting: true}
	}
	spec, ok := methodTable[req.Method]
	if !ok {
		return daemonrpc.Response{Error: unknownMethodPrefix + req.Method}
	}
	return spec.Handle(d, req.Params, c)
}

func (d *Daemon) handleLogs(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.LogsParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
		}
	}
	if p.N <= 0 {
		p.N = d.logs.Cap()
	}
	lines := d.logs.Tail(p.N)
	return respond(daemonrpc.LogsResult{Lines: lines})
}

func (d *Daemon) handleEvents(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.EventsParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
		}
	}
	snap := d.events.Snapshot(p.Filter(), p.N)
	return respond(daemonrpc.EventsBatch{Events: snap})
}

// eventsWatchKeepalive bounds how long a dead peer holds a watch open
// when no event arrives to expose the broken write. Each tick sends an
// empty batch, which clients ignore.
const eventsWatchKeepalive = 30 * time.Second

// eventsWatchBatchMax caps how many queued events one stream message
// carries, so a burst is sent as a few messages rather than one large
// one and a slow encoder does not starve the keepalive.
const eventsWatchBatchMax = 256

// stopping returns the run context's done channel, or a channel that
// never fires when Start has not run.
func (d *Daemon) stopping() <-chan struct{} {
	if d.ctx == nil {
		return nil
	}
	return d.ctx.Done()
}

// handleEventsWatch is the daemon side of `marvel events --follow`: the
// first real subscriber of the internal bus (docs/design/internal-bus.md
// section 3, aae-orc-5ltr3). It holds a Watch for the connection's life
// and writes each delivery as it arrives. The Watch is registered
// before the backlog Snapshot so the two are contiguous; deliveries the
// snapshot already covered are skipped by Seq.
func (d *Daemon) handleEventsWatch(rwc io.ReadWriteCloser, params json.RawMessage) {
	enc := json.NewEncoder(rwc)
	var p daemonrpc.EventsParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			_ = enc.Encode(d.stamp(daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}))
			return
		}
	}
	f := p.Filter()
	w := d.events.Watch(f, 0)
	defer w.Close()

	send := func(b daemonrpc.EventsBatch) bool {
		return enc.Encode(d.stamp(respond(b))) == nil
	}

	backlog := d.events.Snapshot(f, p.N)
	var last uint64
	if n := len(backlog); n > 0 {
		last = backlog[n-1].Seq
	}
	if !send(daemonrpc.EventsBatch{Events: backlog}) {
		return
	}

	// The request is the only thing the client ever writes, so a read
	// that returns is the client hanging up. This is what ends the
	// stream on the unix socket and on an SSH channel alike.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		_, _ = io.Copy(io.Discard, rwc)
	}()

	keepalive := time.NewTicker(eventsWatchKeepalive)
	defer keepalive.Stop()
	for {
		var batch []events.Event
		select {
		case <-gone:
			return
		case <-d.stopping():
			return
		case <-keepalive.C:
		case ev := <-w.Events():
			batch = append(batch, ev)
		drain:
			for len(batch) < eventsWatchBatchMax {
				select {
				case ev := <-w.Events():
					batch = append(batch, ev)
				default:
					break drain
				}
			}
		}
		out := daemonrpc.EventsBatch{}
		for _, ev := range batch {
			if ev.Seq <= last {
				continue
			}
			out.Events = append(out.Events, ev)
			last = ev.Seq
		}
		out.Dropped, out.ResumeFrom = w.Gap()
		if !send(out) {
			return
		}
	}
}

func (d *Daemon) handleApply(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.ApplyParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	m, err := api.ParseManifestBytes(p.ManifestData)
	if err != nil {
		// ParseManifestBytes already prefixes its errors ("parse manifest:"
		// for a validation failure, "parse yaml/toml manifest:" for a syntax
		// one), so return it as-is. Re-wrapping with "parse manifest: %v"
		// doubled the prefix. Matches the ValidateRuntimes/ValidateBudgets
		// pre-flight siblings below, which also surface err.Error() directly.
		return daemonrpc.Response{Error: err.Error()}
	}
	if err := api.ScheduleHistoryCap(m, d.scheduleHistoryMax); err != nil {
		return daemonrpc.Response{Error: "parse manifest: " + err.Error()}
	}
	if unknown := m.UnknownKeys(); d.refuseUnknownKeys && len(unknown) > 0 {
		return daemonrpc.Response{Error: "apply manifest: keys this release does not know: " +
			strings.Join(unknown, "; ") + "; nothing was applied (team_file_unknown_keys is refuse)"}
	}
	// A prune with no source to own the teams is refused before anything is
	// stored.
	if p.Prune && strings.TrimSpace(p.ManifestSource) == "" {
		return daemonrpc.Response{Error: "prune needs a manifest source; nothing was applied"}
	}

	// A root the manifest declares must exist on this host. ValidateWorkDirs below
	// treats a root this host lacks as client-only and drops it with an advisory,
	// which is right for a root derived from the client's directory and wrong for one
	// the manifest declares. A relative declared root is checked as marvel work posts
	// it (marvel#1417).
	if err := declaredRootRefusal(m, p.WorkspaceRoot); err != nil {
		return daemonrpc.Response{Error: err.Error() + "; nothing was applied"}
	}

	// derived: the manifest names no root, so the one in the params is where
	// marvel work found the file, not a root anyone chose.
	derived := m.Workspace.Root == "" && p.WorkspaceRoot != ""
	if p.WorkspaceRoot != "" {
		m.Workspace.Root = p.WorkspaceRoot
	}
	// Pre-flight: placement. What the daemon cannot place it refuses before
	// anything is stored; a missing root warns and places nothing.
	workDirAdvisories, err := m.ValidateWorkDirs()
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	// ValidateWorkDirs drops a root this host cannot see, and Apply then leaves
	// the stored one alone, so only a root that survived it can move.
	if derived && m.Workspace.Root != "" {
		if live, err := d.store.GetWorkspace(m.Workspace.Name); err == nil && live.Root != "" && live.Root != m.Workspace.Root {
			workDirAdvisories = append(workDirAdvisories, fmt.Sprintf(
				"workspace %s root moves from %s to %s: the manifest names no workspace.root, so the directory it was applied from is taken; its teams place from there on their next restart (marvel#1086)",
				m.Workspace.Name, live.Root, m.Workspace.Root))
		}
	}
	if err := m.ValidateTrustedFolders(); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	workDirAdvisories = append(workDirAdvisories, m.LegacyPlacementNotes(d.store)...)
	workDirAdvisories = append(workDirAdvisories, m.TrustedFolderNotes(d.store)...)

	// Pre-flight: refuse to apply if any role's runtime command/script
	// isn't resolvable. See ArcavenAE/marvel#9 — without this a missing
	// binary produced no diagnostic, just a silent pane that exited
	// immediately and entered the restart loop.
	runtimeAdvisories, err := m.ValidateRuntimes()
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	workDirAdvisories = append(workDirAdvisories, runtimeAdvisories...)

	// Pre-flight: refuse a role env that holds the literal redaction marker,
	// which a tracked copy of a manifest carries in place of a secret.
	if err := m.ValidateEnvPlaceholders(); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	// Pre-flight: refuse a declared dimension no role in the team can ever
	// report, so a mute gate is an error rather than a silent no-op. The
	// capability predicate comes from the session manager's adapter
	// registry: mode alone does not answer it, since a generic role can
	// declare headless and still have no stream path.
	if err := m.ValidateBudgets(d.sessMgr.CanMeterRole); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	// Pre-flight: a writer role whose slot has read its function is refused
	// here, before anything is stored, by the same gate every spawn path asks
	// (marvel#945).
	if err := m.CheckExposure(d.store); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	// Pre-flight: a global role declaration the cluster does not admit is
	// refused before anything is stored (global-role-declaration.md section 6).
	if err := refuseUnadmittedGlobalRoles(m, d.sessMgr.Bus); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	if refusals := m.HandoffViaRefusals(d.sessMgr.CanOfferHandoffToolRole); len(refusals) > 0 {
		return daemonrpc.Response{Error: "apply manifest: " + strings.Join(refusals, "; ")}
	}

	// Pre-flight: a role whose harness has no ruled mapping for its permissions
	// is refused here, since it would run with the harness defaults and nobody
	// would be told (marvel#385).
	if refusals := m.PermissionRefusals(d.sessMgr.RolePermissionRefusal); len(refusals) > 0 {
		return daemonrpc.Response{Error: "apply manifest: " + strings.Join(refusals, "; ")}
	}

	// Pre-flight: runtime.prompt on an interactive role whose runtime cannot
	// take a first message would start a seat that never gets its prompt, with
	// no error, so it is refused here (marvel#391).
	if refusals := m.FirstPromptRefusals(); len(refusals) > 0 {
		return daemonrpc.Response{Error: "apply manifest: " + strings.Join(refusals, "; ")}
	}

	// Pre-flight: a team name held by another workspace would commit, spawn,
	// and then break bus-auth rendering cluster-wide (marvel#319).
	if err := m.ValidateTeamNames(d.store.ListTeams()); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	// Admission, before Apply commits anything. Refusing the declaration is
	// the whole design: gating only the spawn would leave a permanently
	// unsatisfiable desired state, a teams table reporting replicas that
	// will never exist, and a reconciler re-deciding the same impossible
	// deficit every tick. See aae-orc-qiay.
	for _, mt := range m.Teams {
		b := mt.Budget.Budget()
		if !b.Declared() {
			continue
		}
		t := api.Team{Name: mt.Name, Workspace: m.Workspace.Name, Budget: b}
		for _, r := range mt.Roles {
			t.Roles = append(t.Roles, api.Role{Name: r.Name, Replicas: r.Replicas})
		}
		live := api.CountAlive(d.store.ListSessionsByTeam(t.Workspace, t.Name))
		declared := 0
		for i := range t.Roles {
			declared += t.Roles[i].Replicas
		}
		if resp := d.admitGrowth(t, "", declared-live, admission.TriggerApply); resp != nil {
			return *resp
		}
	}

	advisories := m.ContextFeedAdvisories(d.sessMgr.CanFeedContextRole)
	now := time.Now().UTC()
	acks := m.DSTAcknowledgements(now)
	scheduleAdvisories := m.ScheduleAdvisories(now)
	headroomAdvisories := m.ShiftHeadroomAdvisories()
	firstPromptAdvisories := m.FirstPromptAdvisories()
	maxAgeAdvisories := m.MaxAgeAdvisories()
	// Read before the apply, from the seats that run now: the first ticks after
	// it ask every seat already past the age (Desk mldvam-2, marvel#452).
	backlogAdvisories := m.MaxAgeBacklogAdvisories(func(team, role string) []time.Duration {
		var ages []time.Duration
		for _, s := range d.store.ListSessionsByTeamRole(m.Workspace.Name, team, role) {
			if s.State == api.SessionRunning {
				ages = append(ages, s.AgeAt(now))
			}
		}
		return ages
	})
	gooseAdvisories := m.GooseAdvisories()
	openCodeAdvisories := m.OpenCodeAdvisories()

	// No launch is between its last library check and its pane while the apply
	// writes (session.Manager.WithApplyLock).
	if err := d.sessMgr.WithApplyLock(func() error { return m.ApplyFrom(d.store, p.ManifestSource) }); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("apply manifest: %v", err)}
	}
	// The prune runs on the store the apply left, before the posture loop and
	// the reconcile below, so a team it marks is never converged first.
	var pruned *pruneResult
	if p.Prune {
		r := d.prune(m, p.ManifestSource)
		pruned = &r
	}
	for _, a := range workDirAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range scheduleAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range headroomAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range firstPromptAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range maxAgeAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range backlogAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range gooseAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range openCodeAdvisories {
		log.Printf("apply: %s", a)
	}
	for _, a := range acks {
		events.Emit(d.events, events.Event{
			Kind:      events.KindScheduleDSTAcknowledged,
			Severity:  events.SeverityInfo,
			Workspace: m.Workspace.Name,
			Team:      a.Team,
			Role:      a.Role,
			Message:   fmt.Sprintf("schedule in %s observes daylight saving; kept by dst_ack, so its firings move against UTC twice a year", a.Timezone),
		})
	}
	for _, a := range advisories {
		log.Printf("apply: %s", a)
		events.Emit(d.events, events.Event{
			Kind:      events.KindContextFeedUnsupported,
			Severity:  events.SeverityWarning,
			Workspace: m.Workspace.Name,
			Message:   a,
		})
	}

	// Apply is an explicit "make it so": the operator named these teams and
	// their replica counts, so they converge. This is distinct from a daemon
	// start rehydrating stale desired state (aae-orc-cxdf), which holds at the
	// start line. Setting the posture here — not relying on the store default —
	// keeps apply's spawn-on-apply behavior while the start path stays held.
	for _, mt := range m.Teams {
		teamKey := m.Workspace.Name + "/" + mt.Name
		if err := d.store.UpdateTeam(teamKey, func(live *api.Team) error {
			live.ConvergencePosture = api.PostureConverge
			live.PostureSource = api.PostureSourceOperator
			live.PriorPosture = nil
			live.BootWithheld = nil
			live.PostureSetAt = time.Now().UTC()
			return nil
		}); err != nil {
			log.Printf("apply: set convergence posture for %s: %v", teamKey, err)
		}
	}

	// Re-project policies for already-running sessions before reconciling.
	// A policy edited in this manifest reconciles by rewriting the session's
	// settings file (finding-024 contract half). Claude Code re-reads the
	// statusline and context-feed keys live, but a permissions change waits
	// for the next spawn (marvel#313). New sessions spawned by the reconcile
	// below get their projection at spawn time.
	if n := d.sessMgr.Reproject(); n > 0 {
		log.Printf("apply: re-projected policy for %d running session(s)", n)
	}
	// A newly applied team needs its broker user before its sessions spawn.
	d.regenerateBus("apply")

	// Trigger immediate reconciliation.
	d.teamCtrl.ReconcileOnce()

	teamNames := make([]string, 0, len(m.Teams))
	for _, mt := range m.Teams {
		teamNames = append(teamNames, mt.Name)
	}
	var held []string
	for _, mt := range m.Teams {
		if live, err := d.store.GetTeam(m.Workspace.Name + "/" + mt.Name); err == nil && live.Hibernate != nil && live.Hibernate.State == api.HibernateHibernated {
			held = append(held, live.Key())
		}
	}
	out := map[string]any{
		"status":     "applied",
		"workspace":  m.Workspace.Name,
		"advisories": append(append(append(append(workDirAdvisories, advisories...), scheduleAdvisories...), backlogAdvisories...), unknownKeyNotes(m)...),
		// Sessions of the applied teams still on an older runtime than their
		// role's. Information, not a warning: under operator ruling D4 this
		// is the normal state right after an apply.
		"behind": d.behindCount(m.Workspace.Name, teamNames),
	}
	if len(held) > 0 {
		out["held"] = held
		out["held_line"] = api.HibernateHeldLine
	}
	if pruned != nil {
		pruned.addTo(out)
	}
	return respond(out)
}

func (d *Daemon) handleGet(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.GetParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	// One table says which kinds this RPC answers (aae-orc-f6y69). A name that
	// is not in it, or whose kind another RPC reads, gets the unknown-kind
	// error, which names every valid kind.
	kind, ok := daemonrpc.FindGetKind(p.ResourceType)
	if !ok || kind.Method != daemonrpc.MethodGet {
		return daemonrpc.Response{Error: daemonrpc.UnknownGetKindError(p.ResourceType)}
	}

	var result any
	switch kind.Name {
	case "sessions":
		// Join the two truths marvel keeps about a role: live session rows
		// plus synthetic rows for any declared role held down with no live
		// session (crash-looping in its backoff window). Without the join a
		// restart_policy=always role is absent from the table for the whole
		// backoff window rather than shown as held. See aae-orc-prhx.
		// Annotate-and-synthesize (aae-orc-kj5bq): held roles with no live
		// row are synthesized; roles that kept a terminal row are annotated
		// in place so "done trying" reads differently from "coming back".
		// ListSessions returns value snapshots, so this mutates copies and
		// never the store — Reason stays out of persisted state.
		//
		// team.listingFor in controller_test.go mirrors this join so tests
		// can assert on what `get sessions` actually shows. Keep them in
		// step: if this moves, those tests keep passing while the surface
		// regresses.
		held, reasons := d.teamCtrl.ProjectHeldRoleRows(d.store)
		live := d.store.ListSessions()
		for i := range live {
			if r, ok := reasons[live[i].Key()]; ok && live[i].Reason == "" {
				live[i].Reason = r
			}
			if live[i].Reason == "" {
				live[i].Reason = api.ConfigErrorReason(live[i])
			}
		}
		d.stampLimitReading(live, time.Now().UTC())
		d.stampActivity(live, time.Now().UTC())
		d.stampSpec(live)
		if p.Composer {
			// The tick's reading, when warm; one capture per pane serves both columns.
			d.stampPaneReads(live)
		}
		result = append(live, held...)
	case "register":
		result = d.registerRows()
	case "teams":
		result = d.store.ListTeams()
	case "team-load":
		// The rows the last evaluation tick computed; `get teams --load`.
		result = d.teamCtrl.TeamLoad()
	case "workspaces":
		result = d.store.ListWorkspaces()
	case "endpoints":
		result = d.store.ListEndpoints()
	case "policies":
		result = d.store.ListPolicies()
	case "credentials":
		result = d.store.ListCredentials()
	case "budgets":
		result = d.budgetRows()
	case "failovers":
		result = d.failoverViews()
	case "account-logins":
		result = d.accountLogins(time.Now().UTC())
	case "keychain-access":
		result = d.keychainAccess()
	case "account-readings":
		result = d.accountReadingRows(p.Account, p.SinceSeconds, time.Now().UTC())
	case "schedules":
		result = d.scheduleRows(time.Now().UTC())
	default:
		// A kind in the table with no producer here: a table edit that forgot
		// the daemon. TestHandleGetAnswersTableKinds catches it.
		return daemonrpc.Response{Error: fmt.Sprintf("get %s: the daemon has no producer for this kind", kind.Name)}
	}

	return respond(result)
}

// planResult carries the convergence preview returned by the plan RPC: the
// RolePlans the next reconcile tick would enact, computed without enacting
// anything. Named-struct result, like daemonrpc.LogsResult and eventsResult, so the
// wire shape is self-describing and can gain aggregate fields later without
// breaking the CLI decode.
type planResult struct {
	Plans []team.RolePlan `json:"plans"`
}

// handlePlan returns the steady-state convergence plan for every team not
// mid-shift — the read-only preview surface for `marvel plan` (aae-orc-nrk1).
// It calls Controller.PlanConvergence, which is pure: no session is spawned
// or deleted and no store record is written, so this RPC never changes
// cluster state. Teams mid-shift are omitted by PlanConvergence; see its doc
// comment for the two fidelity limits a consumer must account for.
func (d *Daemon) handlePlan() daemonrpc.Response {
	return respond(planResult{Plans: d.teamCtrl.PlanConvergence()})
}

func (d *Daemon) handleDescribe(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.DescribeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	var result any
	var err error
	switch p.ResourceType {
	case "session":
		var sess api.Session
		sess, err = d.store.GetSession(p.Name)
		if err == nil {
			one := []api.Session{sess}
			d.stampLimitReading(one, time.Now().UTC())
			d.stampActivity(one, time.Now().UTC())
			d.stampSpec(one)
			// A record with sources and no delivery predates the delivery
			// field; say so and never guess (marvel#748). The note is set on
			// this copy at read time and is never stored: nothing here writes
			// it back to the store.
			if one[0].SettingSources != "" && one[0].SettingSourcesDelivery == "" {
				one[0].SettingSourcesNote = api.SettingSourcesNotRecorded
			}
			// The configuration-error reason get sessions shows, on this copy
			// only (ADR-010 Amendment 2).
			if one[0].Reason == "" {
				one[0].Reason = api.ConfigErrorReason(one[0])
			}
			// Set on this copy only, like the note above.
			one[0].UncarriedEvents = d.sessMgr.UncarriedEvents(one[0].Key())
			result = describedSession{Session: one[0], Register: d.registerRowFor(one[0]), Heartbeat: heartbeatBlockOf(one[0])}
		}
	case "team":
		result, err = d.describeTeam(p.Name)
	case "failover":
		result, err = d.describeFailover(p.Name)
	case "workspace":
		result, err = d.store.GetWorkspace(p.Name)
	case "endpoint":
		result, err = d.store.GetEndpoint(p.Name)
	case "credential":
		// GetCredential returns metadata only; the Value is json:"-" and
		// never crosses the wire. Reveal is a separate local-socket path (S3).
		result, err = d.store.GetCredential(p.Name)
	default:
		return daemonrpc.Response{Error: fmt.Sprintf("unknown resource type: %s", p.ResourceType)}
	}

	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	return respond(result)
}

func (d *Daemon) handleDelete(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.DeleteParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	var err error
	switch p.ResourceType {
	case "session":
		// An operator delete is a terminal stop: the seat's home and codex daemon go with it.
		err = d.sessMgr.DeleteAndReap(p.Name)
	case "team":
		// Delete team and its sessions.
		t, getErr := d.store.GetTeam(p.Name)
		if getErr != nil {
			return daemonrpc.Response{Error: getErr.Error()}
		}
		err = d.teamCtrl.DeleteTeam(t)
		// The team's broker user goes with it; rewrite and reload is revocation.
		d.regenerateBus("delete team " + p.Name)
	case "workspace":
		ws, getErr := d.store.GetWorkspace(p.Name)
		if getErr != nil {
			return daemonrpc.Response{Error: getErr.Error()}
		}
		// Cascade: delete teams in this workspace (and their sessions) so the
		// reconciler doesn't respawn sessions against orphaned team records.
		for _, t := range d.store.ListTeams() {
			if t.Workspace != ws.Name {
				continue
			}
			for _, s := range d.store.ListSessionsByTeam(t.Workspace, t.Name) {
				_ = d.sessMgr.DeleteAndReap(s.Key())
			}
			if delErr := d.store.DeleteTeam(t.Key()); delErr != nil {
				log.Printf("delete workspace %s: delete team %s: %v", ws.Name, t.Key(), delErr)
			}
		}
		_ = d.sessMgr.CleanupWorkspace(ws.Name)
		err = d.store.DeleteWorkspace(p.Name)
		// Clear accumulated crash-loop state for every role under every
		// team in this workspace. See ArcavenAE/marvel#29.
		d.teamCtrl.ClearRoleHealthForWorkspace(ws.Name)
	default:
		return daemonrpc.Response{Error: fmt.Sprintf("unknown resource type: %s", p.ResourceType)}
	}

	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	return respond(map[string]string{"status": "deleted"})
}

func (d *Daemon) handleScale(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.ScaleParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	t, err := d.store.GetTeam(p.TeamKey)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	if t.Shift.Phase != "" {
		return daemonrpc.Response{Error: fmt.Sprintf("team %s: shift in progress, cannot scale", p.TeamKey)}
	}
	// A standing per-seat replacement means the role's row count is not its
	// replica count, so a scale would shed or spawn against the wrong number
	// (docs/design/per-seat-replace.md D5).
	if why, ok := team.ReplacementRefusal(&t); ok {
		return daemonrpc.Response{Error: fmt.Sprintf("team %s: %s; cannot scale", p.TeamKey, why)}
	}

	if p.Role == "" {
		var names []string
		for _, r := range t.Roles {
			names = append(names, r.Name)
		}
		return daemonrpc.Response{Error: fmt.Sprintf("role is required; available roles: %v", names)}
	}

	// Role existence is checked BEFORE the budget gate and before the
	// mutation. It used to be checked after UpdateTeam, which was harmless
	// while nothing else could refuse; with a budget gate in front of the
	// mutation, a mistyped role name would otherwise report a budget error
	// instead of "role not found". The scan reads the snapshot GetTeam
	// already returned.
	old := -1
	var unknown []string
	for _, r := range t.Roles {
		if r.Name == p.Role {
			old, unknown = r.Replicas, r.UnknownKeys
			break
		}
	}
	if old < 0 {
		return daemonrpc.Response{Error: fmt.Sprintf("role %s not found in team %s", p.Role, p.TeamKey)}
	}
	// Nothing could bring back a seat a scale-down of a held role ended.
	if len(unknown) > 0 && p.Replicas < old {
		return daemonrpc.Response{Error: fmt.Sprintf("team %s: role %s is held for keys this release does not know (%s); it cannot be scaled down", p.TeamKey, p.Role, strings.Join(unknown, ", "))}
	}

	// Structural validity first, before admission and before anything
	// reaches the store: a stored negative count panicked the reconciler
	// and then every restarted daemon (marvel#365).
	if err := api.ValidateReplicas(p.TeamKey, p.Role, p.Replicas); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	// A scale-down adds nothing and is never refused: shedding sessions is
	// how an operator frees headroom.
	if resp := d.admitGrowth(t, p.Role, p.Replicas-old, admission.TriggerScale); resp != nil {
		return *resp
	}

	// Then the declaration clause, which the spawn gate above cannot see:
	// it compares LIVE sessions, and live can sit below declared (a crashed
	// replica, a role in backoff). Second rather than first because when
	// both hold, the spawn gate's message is the more specific one; this
	// gate exists for the window where only it can refuse. See
	// admitDeclaration.
	if resp := d.admitDeclaration(t, p.Role, p.Replicas, old); resp != nil {
		return *resp
	}

	// Commit the replica change to the live team under the store lock.
	// Pre-fix, this mutated a pointer returned by GetTeam — which used
	// to alias store state. Now GetTeam returns a snapshot, so scaling
	// must go through UpdateTeam. See orc finding-032.
	if err := d.store.UpdateTeam(p.TeamKey, func(live *api.Team) error {
		for i := range live.Roles {
			if live.Roles[i].Name == p.Role {
				live.Roles[i].Replicas = p.Replicas
				return nil
			}
		}
		return nil
	}); err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	d.teamCtrl.ReconcileOnce()

	out := map[string]any{
		"status":   "scaled",
		"team":     p.TeamKey,
		"role":     p.Role,
		"replicas": p.Replicas,
	}
	// The change is recorded and a wake honours it, but nothing starts while the
	// mark covers the role, so the reply says the success spawned nothing.
	if live, err := d.store.GetTeam(p.TeamKey); err == nil && live.Hibernate != nil && live.Hibernate.State == api.HibernateHibernated && live.HibernateCovers(p.Role) {
		out["held"] = api.HibernateHeldLine
	}
	return respond(out)
}

// convergeRoleReport is one role's line in the converge result: what the
// reconcile the daemon is about to drive will do for it.
type convergeRoleReport struct {
	Team    string `json:"team"`
	Role    string `json:"role"`
	Action  string `json:"action"`
	Spawn   int    `json:"spawn,omitempty"`
	Desired int    `json:"desired"`
	Actual  int    `json:"actual"`
}

type convergeResult struct {
	Posture string               `json:"posture"`
	Teams   []string             `json:"teams"`
	Roles   []convergeRoleReport `json:"roles"`
}

// handleConverge sets the convergence posture (the aae-orc-rwiw go-line) and
// then reconciles once so the change takes effect immediately. The posture flip
// lives in the team controller (SetConvergencePosture), not here, so the same
// control-plane lever is available to a future in-process majordomo; the CLI
// `marvel converge` is one client of this RPC.
func (d *Daemon) handleConverge(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.ConvergeParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
		}
	}

	posture := api.PostureConverge
	if p.Hold {
		posture = api.PostureHold
	}

	plans, err := d.teamCtrl.SetConvergencePosture(p.TeamKey, posture)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	// Enact the new posture. On a converge this spawns toward desired; on a
	// hold it changes nothing this tick (the gate withholds cold spawns) but is
	// recorded for the next reconcile and for `describe`.
	d.teamCtrl.ReconcileOnce()

	res := convergeResult{Posture: string(posture)}
	seen := make(map[string]struct{})
	for _, pl := range plans {
		key := pl.Workspace + "/" + pl.Team
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			res.Teams = append(res.Teams, key)
		}
		res.Roles = append(res.Roles, convergeRoleReport{
			Team:    key,
			Role:    pl.Role,
			Action:  string(pl.Action),
			Spawn:   pl.Spawn,
			Desired: pl.Desired,
			Actual:  pl.Actual,
		})
	}

	return respond(res)
}

// logConvergencePosture writes a one-line-per-team start summary of which teams
// are held at the start line with cold work waiting, so an operator reading the
// daemon log after start knows a `marvel converge` is available and what it
// would spawn. Silent when nothing is held. Called once from Start after the
// posture is initialized.
func (d *Daemon) logConvergencePosture() {
	plans := d.teamCtrl.PlanConvergence()
	held := make(map[string]int) // team key -> sessions a converge would spawn
	for _, pl := range plans {
		if pl.Action != team.RoleSpawn {
			continue
		}
		t, err := d.store.GetTeam(pl.Workspace + "/" + pl.Team)
		if err != nil || t.Posture() != api.PostureHold {
			continue
		}
		held[t.Key()] += pl.Spawn
	}
	for key, n := range held {
		log.Printf("convergence: team %s held at the start line; `marvel converge %s` would spawn %d session(s)",
			key, key, n)
	}
}

// heartbeatParams is an alias, not a copy: producers build the same type
// through api.NewHeartbeatRequest, so the wire contract has one
// definition and a field rename breaks every call site at compile time
// rather than one of them at runtime. The alias keeps the local spelling
// used throughout this file and its tests.
//
// The previous arrangement was a struct here and a map literal at each
// producer, which is how a forwarder came to omit SessionToken silently.
// See api.HeartbeatRequest and finding-023.
type heartbeatParams = api.HeartbeatRequest

func (d *Daemon) handleHeartbeat(params json.RawMessage) daemonrpc.Response {
	var p heartbeatParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	auth, err := d.store.UpdateSessionHeartbeat(p)
	if err != nil {
		d.noteHeartbeatRefusal(err, p.SessionKey, p.SessionToken)
		return daemonrpc.Response{Error: err.Error(), Code: refusalCode(err)}
	}
	if auth == api.HeartbeatAuthUnbound {
		d.emitHeartbeatAuth(events.KindHeartbeatUnbound, p.SessionKey,
			"admitted unbound: session record carries no token, restart it to bind its heartbeat")
	}
	d.clearRefusal(p.SessionKey)
	d.noteUseAfterEnd(p.SessionKey, p.SessionToken)

	return respond(map[string]string{"status": "ok"})
}

// handleBusBeat serves bus.beat: the director shim's report that it reached the
// bus. It authenticates exactly as heartbeat does and records the same refusal
// events and orphan sightings, so an orphaned shim shows as a stale-token
// sighting. What it writes is LastBusBeat and nothing else, so it cannot move
// CTX% or LastHeartbeat. A role reads it only when its healthcheck type is bus.
func (d *Daemon) handleBusBeat(params json.RawMessage) daemonrpc.Response {
	var p api.BusBeatRequest
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}
	auth, err := d.store.UpdateSessionBusBeat(p)
	if err != nil {
		d.noteHeartbeatRefusal(err, p.SessionKey, p.SessionToken)
		return daemonrpc.Response{Error: err.Error(), Code: refusalCode(err)}
	}
	if auth == api.HeartbeatAuthUnbound {
		d.emitHeartbeatAuth(events.KindHeartbeatUnbound, p.SessionKey,
			"admitted unbound: session record carries no token, restart it to bind its heartbeat")
	}
	d.clearRefusal(p.SessionKey)
	d.noteUseAfterEnd(p.SessionKey, p.SessionToken)
	return respond(map[string]string{"status": "ok"})
}

// noteHeartbeatRefusal records a token refusal from heartbeat or bus.beat on
// the ring and in the log. Any other error is not a refusal and records nothing.
func (d *Daemon) noteHeartbeatRefusal(err error, sessionKey, sessionToken string) {
	if !errors.Is(err, api.ErrHeartbeatUnauthorized) {
		return
	}
	// A revoked token is the operator's own act, so it is neither a fault of
	// the producer nor an orphan sighting.
	if errors.Is(err, api.ErrHeartbeatRevoked) {
		d.emitHeartbeatAuth(events.KindHeartbeatRevoked, sessionKey,
			"refused: this token was revoked. Replace the seat with 'marvel shift --no-handoff'")
		return
	}
	// The other two faults have opposite remedies, so they get different
	// kinds and messages and throttle independently. Presenting NO token is a
	// producer that was not updated to send one (the codex reader shipped
	// exactly that, see #176). Presenting an UNKNOWN token is a live process
	// holding a credential minted for an earlier incarnation of this session
	// key: an orphan from a previous daemon, which nothing reaps
	// (aae-orc-k58k).
	if sessionToken != "" {
		// A positive orphan sighting: record it so the condition is
		// queryable, not only a throttled log line that ages out of the ring
		// (aae-orc-m4of).
		d.orphans.observe(sessionKey, time.Now())
		d.emitHeartbeatAuth(events.KindHeartbeatStale, sessionKey,
			"refused: token does not match the session claimed; an "+
				"orphaned agent from an earlier daemon is still heartbeating for this key. "+
				"See 'marvel orphans'. Clear it with 'marvel reap --confirm', or start with "+
				"'marvel daemon --reclaim'")
		return
	}
	cause, msg := "no-token", "refused: this heartbeat presented no token while the session "+
		"carries one, so its producer is not sending MARVEL_HEARTBEAT_TOKEN"
	// A seat that launched by file gets its cause named from the recorded
	// path (S4). The notice stays throttled; the record counts every one.
	if named, path := d.noteNoTokenRefusal(sessionKey, time.Now()); named != "" {
		cause, msg = named, msg+"; "+refusalDetail(named, path)
	}
	d.emitHeartbeatAuth2(events.KindHeartbeatRefused, cause, sessionKey, msg)
}

// emitHeartbeatAuth records an authentication outcome on the ring and in
// the daemon log. Both, because the two answer different questions: the
// ring is what an operator filters when a session's CTX% or liveness
// looks wrong, and the log is what survives the ring's eviction window.
//
// The workspace/team/role coordinates come from the claimed session when
// it exists, so a refusal can be filtered beside that session's other
// events rather than only by kind.
// heartbeatAuthInterval is how long a repeated heartbeat auth notice
// stays quiet before it speaks again. A minute is long enough to stop a
// 2s-tick orphan from owning the log and short enough that an operator
// watching a fleet still sees the condition is ongoing.
const heartbeatAuthInterval = time.Minute

type heartbeatAuthNotice struct {
	last       time.Time
	suppressed int
}

// emitHeartbeatAuth reports a heartbeat that was refused or admitted
// unbound. The first occurrence for a (kind, session) is always reported;
// repeats inside heartbeatAuthInterval are counted and folded into the
// next one, so a condition that cannot fix itself does not drown out
// everything else in the log.
func (d *Daemon) emitHeartbeatAuth(kind events.Kind, sessionKey, message string) {
	d.emitHeartbeatAuth2(kind, "", sessionKey, message)
}

// emitHeartbeatAuth2 is emitHeartbeatAuth with a cause discriminator, so
// two faults that share a kind and a session still each get reported
// rather than one silencing the other.
func (d *Daemon) emitHeartbeatAuth2(kind events.Kind, cause, sessionKey, message string) {
	key := string(kind) + "|" + cause + "|" + sessionKey

	d.hbAuthMu.Lock()
	if d.hbAuth == nil {
		d.hbAuth = make(map[string]*heartbeatAuthNotice)
	}
	n, seen := d.hbAuth[key]
	if !seen {
		n = &heartbeatAuthNotice{}
		d.hbAuth[key] = n
	}
	now := time.Now()
	if seen && now.Sub(n.last) < heartbeatAuthInterval {
		n.suppressed++
		d.hbAuthMu.Unlock()
		return
	}
	swallowed := n.suppressed
	n.suppressed = 0
	n.last = now
	d.hbAuthMu.Unlock()

	if swallowed > 0 {
		message = fmt.Sprintf("%s (%d more since the last notice)", message, swallowed)
	}

	ev := events.Event{
		Kind:     kind,
		Severity: events.SeverityWarning,
		Session:  sessionKey,
		Message:  message,
	}
	if sess, err := d.store.GetSession(sessionKey); err == nil {
		ev.Workspace = sess.Workspace
		ev.Team = sess.Team
		ev.Role = sess.Role
	}
	events.Emit(d.events, ev)
	log.Printf("heartbeat %s for %s: %s", kind, sessionKey, message)
}

// runNamePattern is the shape a --name may take: one path element that cannot
// read as a flag, so the key stays workspace/name.
var runNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (d *Daemon) handleRun(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.RunParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	if p.Workspace == "" {
		p.Workspace = "default"
	}
	if p.Team == "" {
		p.Team = "adhoc"
	}
	if p.Role == "" {
		p.Role = "adhoc"
	}
	// The names reach file paths and bus subjects, so they pass the same rule as
	// a manifest's, before anything is created.
	for _, n := range [...]struct{ kind, v string }{{"workspace", p.Workspace}, {"team", p.Team}, {"role", p.Role}} {
		if err := api.ValidateName(n.kind, n.v); err != nil {
			return daemonrpc.Response{Error: err.Error()}
		}
	}
	// A run into a team being pruned would be deleted with it, so it is
	// refused (docs/design/work-prune.md section 5, ruling Q8).
	if t, err := d.store.GetTeam(p.Workspace + "/" + p.Team); err == nil && t.Pruning != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("team %s is being pruned; marvel run into it is refused", t.Key())}
	}

	mode := api.RuntimeModeInteractive
	switch p.Mode {
	case "":
	case string(api.RuntimeModeHeadless):
		mode = api.RuntimeModeHeadless
		if p.Prompt == "" {
			return daemonrpc.Response{Error: "headless run needs a prompt"}
		}
	default:
		return daemonrpc.Response{Error: fmt.Sprintf("unknown run mode %q (want headless)", p.Mode)}
	}
	if p.Name != "" && !runNamePattern.MatchString(p.Name) {
		return daemonrpc.Response{Error: fmt.Sprintf("invalid session name %q (letters, digits, dot, dash and underscore; no leading dash)", p.Name)}
	}
	if p.Task != "" && !api.ValidTask(p.Task) {
		return daemonrpc.Response{Error: fmt.Sprintf("invalid task %q (a bd id or an ask id: 1 to 128 graphic characters, no spaces)", p.Task)}
	}

	// Placement is checked before anything is created, so a refused run leaves no
	// workspace or session behind.
	workDir, warning, werr := resolveRunWorkDir(p.WorkDir, p.WorkDirDefault)
	if werr != nil {
		return daemonrpc.Response{Error: werr.Error()}
	}

	// An ad-hoc run takes its args from the caller, so the manifest check never
	// saw them. Refused before anything is stored.
	if err := api.CodexSecretArgRefusal(api.Runtime{Name: p.RuntimeCommand, Command: p.RuntimeCommand, Args: p.RuntimeArgs}); err != nil {
		return daemonrpc.Response{Error: "run refused: " + err.Error()}
	}
	if err := api.EnvNameRefusal(p.Env); err != nil {
		return daemonrpc.Response{Error: "run refused: " + err.Error()}
	}
	if err := api.BearerEnvRefusal(p.Env); err != nil {
		return daemonrpc.Response{Error: "run refused: " + err.Error()}
	}

	// Ensure workspace exists.
	ws := &api.Workspace{Name: p.Workspace, CreatedAt: time.Now().UTC()}
	_ = d.store.CreateWorkspace(ws)

	rt := api.Runtime{
		Name:    p.RuntimeCommand,
		Command: p.RuntimeCommand,
		Args:    p.RuntimeArgs,
		Script:  p.Script,
		Mode:    mode,
		Prompt:  p.Prompt,
		Env:     p.Env,
	}

	// An ad-hoc run bypasses the controller entirely, so a controller-only
	// gate would leave a real hole: --team can name a team that declares a
	// budget. A run into a team with no Team record (the default
	// default/adhoc/adhoc) declares no budget and is admitted unchanged.
	if t, gerr := d.store.GetTeam(p.Workspace + "/" + p.Team); gerr == nil {
		if resp := d.admitGrowth(t, p.Role, 1, admission.TriggerRun); resp != nil {
			return *resp
		}
	}

	name := p.Name
	if name == "" {
		name = fmt.Sprintf("run-%d", time.Now().UTC().UnixMilli())
	}
	sess := &api.Session{
		Name:      name,
		Workspace: p.Workspace,
		Team:      p.Team,
		Role:      p.Role,
		Runtime:   rt,
		WorkDir:   workDir,
		Task:      p.Task,
	}

	if err := d.sessMgr.Create(sess); err != nil {
		if errors.Is(err, session.ErrExposureRefused) {
			events.Emit(d.events, events.Event{
				Kind:      events.KindExposureRefused,
				Severity:  events.SeverityWarning,
				Workspace: sess.Workspace,
				Team:      sess.Team,
				Role:      sess.Role,
				Message:   err.Error(),
			})
		}
		return daemonrpc.Response{Error: fmt.Sprintf("create session: %v", err)}
	}

	out := map[string]string{
		"status":      "created",
		"session_key": sess.Key(),
	}
	if warning != "" {
		out["warning"] = warning
	}
	return respond(out)
}

func (d *Daemon) handleShift(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.ShiftParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	if p.Session != "" {
		return d.handleReplaceSession(p)
	}
	if err := d.teamCtrl.InitiateShiftOpts(p.TeamKey, p.Role, team.ShiftOpts{NoHandoff: p.NoHandoff}); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("initiate shift: %v", err)}
	}

	// Trigger immediate reconciliation to start the shift.
	d.teamCtrl.ReconcileOnce()

	// A role that declares a handoff is asked for it first; the shift follows
	// on the marker, so say that and not "initiated".
	status := "shift_initiated"
	if p.Role != "" {
		if t, err := d.store.GetTeam(p.TeamKey); err == nil && t.Shift.Phase == api.ShiftNone {
			for _, req := range t.ShiftRequests {
				if req.Role == p.Role && req.Cause == api.HandoffCauseManual && !req.Replace {
					status = "handoff_requested"
				}
			}
		}
	}
	return respond(map[string]string{
		"status": status,
		"team":   p.TeamKey,
	})
}

// handleReplaceSession is `marvel shift --session`: it replaces one seat and
// leaves its siblings running. A role that declares a handoff is asked for it
// first, and the replacement follows on the marker.
func (d *Daemon) handleReplaceSession(p daemonrpc.ShiftParams) daemonrpc.Response {
	if p.Role != "" {
		return daemonrpc.Response{Error: "--session and --role are exclusive: --role shifts the whole role, --session replaces one seat"}
	}
	if err := d.teamCtrl.ReplaceSession(p.TeamKey, p.Session, team.ShiftOpts{NoHandoff: p.NoHandoff}); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("replace session: %v", err)}
	}
	d.teamCtrl.ReconcileOnce()
	status := "replacement_started"
	if t, err := d.store.GetTeam(p.TeamKey); err == nil {
		if _, ok := t.ShiftRequests[p.Session]; ok {
			status = "handoff_requested"
		}
	}
	return respond(map[string]string{"status": status, "team": p.TeamKey, "session": p.Session})
}

// handleResetHealth clears a single role's accumulated restart count and
// backoff — the operator override for a role that has recovered, and the only
// route to thaw a saturated or restart_policy=never freeze short of deleting
// the team. It resolves the team so it can validate the role and derive the
// canonical workspace/team, then reconciles so a role no longer held back can
// spawn its replacement immediately.
func (d *Daemon) handleResetHealth(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.ResetHealthParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}
	if p.Role == "" {
		return daemonrpc.Response{Error: "reset-health requires --role"}
	}
	t, err := d.store.GetTeam(p.TeamKey)
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("team %s: %v", p.TeamKey, err)}
	}
	found := false
	for i := range t.Roles {
		if t.Roles[i].Name == p.Role {
			found = true
			break
		}
	}
	if !found {
		return daemonrpc.Response{Error: fmt.Sprintf("role %s not found in team %s", p.Role, p.TeamKey)}
	}

	// The hold goes first: a failed release changes nothing and is the answer.
	released, err := d.sessMgr.ReleaseLibraryHold(t.Workspace, t.Name, p.Role)
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("reset health of %s role %s: %v", p.TeamKey, p.Role, err)}
	}
	cleared := d.teamCtrl.ClearRoleHealthForRole(t.Workspace, t.Name, p.Role) || released
	// A cleared freeze or elapsed backoff means the reconciler can now spawn
	// the role's missing replicas; run one pass so the effect is immediate
	// rather than waiting for the next tick.
	d.teamCtrl.ReconcileOnce()

	return respond(map[string]any{
		"status":  "health_reset",
		"cleared": cleared,
		"team":    p.TeamKey,
		"role":    p.Role,
	})
}

func (d *Daemon) handleInjectAs(params json.RawMessage, c caller) daemonrpc.Response {
	var p daemonrpc.InjectParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	sess, err := d.store.GetSession(p.SessionKey)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	if sess.PaneID == "" {
		return daemonrpc.Response{Error: fmt.Sprintf("session %s has no pane", p.SessionKey)}
	}

	origin := injectOrigin(c, p.Injector)
	if p.AllowBareDigit {
		// Recorded whenever the flag is set, so a refused attempt leaves a trace
		// too; "override=" below marks the one case where it lifted a refusal.
		origin += " flag=allow-bare-digit"
	}
	reader := composer.ReaderFor(sess.Runtime.Name)

	// A clear is only sent where a reader can vouch for it. Where the harness
	// has no safe clear key nothing is read and nothing is typed.
	var clearKey string
	if p.Clear {
		key, why := d.clearKeyFor(sess, reader, p.SettleMS)
		if why != "" {
			return d.refuseInject(sess, p, origin, "refusing --clear: "+why)
		}
		clearKey = key
	}

	// A harness with a state where a keystroke is dangerous is read before any
	// input. Escape alone passes: it is the key that dismisses such a menu.
	if !isDismissKey(p) {
		if why := preflightRefusal(d.driver, sess, reader, d.limitMenu.Menus); why != "" {
			return d.refuseInject(sess, p, origin, why)
		}
	}

	if startsWithMenuDigit(p) {
		if why := bareDigitRefusal(d.driver, sess, reader, d.limitMenu.Menus); why != "" {
			if !p.AllowBareDigit {
				return d.refuseInject(sess, p, origin, why)
			}
			origin += " override=lifted-cannot-rule-out"
		}
	}

	// The ring claim is set after every refusal above and just before the keys
	// go in, so a refused inject leaves no claim.
	var ringAt time.Time
	if p.Ring {
		ringAt = time.Now().UTC()
		if err := d.ringClaim(sess, c, p.Injector, ringAt); err != nil {
			var refusal *api.RingRefusal
			if errors.As(err, &refusal) {
				return d.refuseInject(sess, p, origin+" flag=ring", err.Error())
			}
			return daemonrpc.Response{Error: fmt.Sprintf("inject %s: %v", p.SessionKey, err)}
		}
		origin += " flag=ring"
	}
	sendErr := sendInject(d.driver, d.events, sess, p, clearKey, origin)
	if p.Ring {
		d.ringSettle(sess, ringAt, sendErr)
	}
	if sendErr != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("inject %s: %v", p.SessionKey, sendErr)}
	}

	out := map[string]string{
		"status":  "injected",
		"session": p.SessionKey,
	}
	if p.Verify {
		d.verifyInject(sess, reader, p, out)
	}
	return respond(out)
}

// ringClaim writes the ring claim for sess, or returns a *api.RingRefusal when
// another ring still holds it. The ringer is the daemon's own account of the
// caller (injectOrigin, without the flag and override suffixes), a claim and
// not a proof.
func (d *Daemon) ringClaim(sess api.Session, c caller, from daemonrpc.Injector, now time.Time) error {
	return d.store.ClaimRing(sess.Key(), injectOrigin(c, from), now)
}

// ringSettle records how the send ended: sent, or failed, which stops holding
// the seat. Nothing here marks a ring confirmed.
func (d *Daemon) ringSettle(sess api.Session, ringAt time.Time, sendErr error) {
	result := api.RingSent
	if sendErr != nil {
		result = api.RingFailed
	}
	if err := d.store.SettleRing(sess.Key(), ringAt, result); err != nil {
		log.Printf("inject: %s: settle ring claim: %v", sess.Key(), err)
	}
}

// isDismissKey reports whether an inject is a lone Escape.
func isDismissKey(p daemonrpc.InjectParams) bool {
	return !p.Literal && !p.Enter && p.Text == "Escape"
}

// preflightRefusal reads a pane before keystrokes go in and returns why they
// must not, or "" when they may. It reads the pane for a harness whose reader has
// a state where a keystroke is dangerous (codex's update menu), and for claude
// when there is a usage-limit menu sample to check the pane against. It fails
// closed: a pane that cannot be read is not typed into blind.
//
// With no sample, which is what production ships until P-UL7, claude is not read
// and nothing about its inject changes. With one, each claude inject costs one
// capture-pane -J before the keystrokes (one tmux round trip),
// and a claude pane that cannot be read is refused.
//
// A limit menu on screen is refused whether the matcher accepts it or declines
// it: a decline (cursor on another row, rows after the block) still means the
// block was found, and a digit picks an option from it. A screen the matcher
// finds no block in is not refused here; whether to refuse a bare digit when the
// capture cannot rule a menu out is a separate ruling (marvel#559 part b).
//
// It is a check, not a lock. The pane can change between this read and the
// keystrokes (a seat still starting can draw its menu just after the capture),
// and nothing here holds it still.
func preflightRefusal(driver *tmux.Driver, sess api.Session, reader composer.Reader, menus []limitmenu.Sample) string {
	checkLimitMenu := reader.Name() == "claude" && len(menus) > 0
	if !reader.Preflight() && !checkLimitMenu {
		return ""
	}
	content, err := driver.CapturePaneJoined(sess.PaneID)
	if err != nil {
		return "the pane could not be read, so " + reader.Name() + " is not typed into blind: " + err.Error()
	}
	if reader.Preflight() && reader.Read(content) == composer.MenuUnsafe {
		return reader.Name() + " is showing its update menu, where Enter or a newline runs the vendor's installer; send Escape to skip it (marvel#477)"
	}
	if checkLimitMenu {
		for _, sample := range menus {
			res := limitmenu.Match(sample, content)
			if res.Matched || (res.Refusal != limitmenu.RefusalNoBlock && res.Refusal != limitmenu.RefusalNoSample) {
				return reader.Name() + " is showing its usage-limit menu, where a digit picks an option and option 3 spends money; nothing is typed into it (marvel#559)"
			}
		}
	}
	return ""
}

// emitInjectRefused records that nothing was typed. The record never carries
// the text.
func emitInjectRefused(ring *events.Ring, sess api.Session, why, origin string) {
	log.Printf("inject: %s refused: %s", sess.Key(), why)
	events.Emit(ring, events.Event{
		Kind:      events.KindSessionInjectRefused,
		Severity:  events.SeverityWarning,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   sess.Name,
		Message:   fmt.Sprintf("inject refused: %s %s", why, origin),
	})
}

// refuseInject records the refusal and returns the error.
func (d *Daemon) refuseInject(sess api.Session, p daemonrpc.InjectParams, origin, why string) daemonrpc.Response {
	emitInjectRefused(d.events, sess, why, origin)
	return daemonrpc.Response{Error: fmt.Sprintf("inject %s: %s", p.SessionKey, why)}
}

// repaintSettled nudges a pane so its program redraws, holds for settle, and
// waits for the restore's redraw. A failure to nudge is reported, not fatal.
func (d *Daemon) repaintSettled(paneID string, settleMS int) (tmux.RepaintResult, error) {
	settle := repaintSettle(settleMS)
	res, err := d.driver.Repaint(paneID, settle)
	if err == nil {
		time.Sleep(settle)
	}
	return res, err
}

// readComposer repaints the pane, captures it, and places it in a composer
// state. A shell in the foreground means no harness is running, whatever the
// reader would make of the screen.
func (d *Daemon) readComposer(sess api.Session, reader composer.Reader, settleMS int) (composer.State, error) {
	res, _ := d.repaintSettled(sess.PaneID, settleMS)
	return d.readComposerAfterNudge(sess, reader, res.Target)
}

// readComposerAfterNudge is readComposer for a caller that has already nudged
// the pane, so it is not nudged twice. target is the foreground program the
// nudge reported.
func (d *Daemon) readComposerAfterNudge(sess api.Session, reader composer.Reader, target string) (composer.State, error) {
	capture := d.driver.CapturePane
	if reader.Escapes() {
		capture = d.driver.CapturePaneEscapes
	}
	content, err := capture(sess.PaneID)
	if err != nil {
		return composer.Unknown, err
	}
	return composerState(reader, target, content), nil
}

// composerState places a capture taken in the reader's mode. A shell in the
// foreground means no harness is running, whatever the screen would read as.
func composerState(reader composer.Reader, target, content string) composer.State {
	if composer.ShellTarget(target) {
		return composer.Shell
	}
	return reader.Read(content)
}

// clearKeyFor returns the key to clear a staged draft, or the reason a clear
// is refused.
func (d *Daemon) clearKeyFor(sess api.Session, reader composer.Reader, settleMS int) (key, why string) {
	key = d.sessMgr.ComposerContract(sess.Runtime.Name).ClearKey
	if key == "" {
		return "", composer.CanClear(reader.Name(), "", composer.Unknown).Error()
	}
	state, err := d.readComposer(sess, reader, settleMS)
	if err != nil {
		return "", "the composer could not be read: " + err.Error()
	}
	if err := composer.CanClear(reader.Name(), key, state); err != nil {
		return "", err.Error()
	}
	return key, ""
}

// verifyInject reads the composer after the keys went in and records whether
// the intended effect was seen.
func (d *Daemon) verifyInject(sess api.Session, reader composer.Reader, p daemonrpc.InjectParams, out map[string]string) {
	var intent composer.Intent
	switch {
	case p.Enter || (!p.Literal && p.Text == "Enter"):
		intent = composer.Submit
	case p.Literal && p.Text != "":
		intent = composer.Stage
	default:
		out["verify"] = "skipped"
		return
	}
	state, err := d.readComposer(sess, reader, p.SettleMS)
	out["composer"] = string(state)
	if err == nil && composer.Confirms(intent, state) {
		out["verify"] = "confirmed"
		return
	}
	out["verify"] = "unconfirmed"
	events.Emit(d.events, events.Event{
		Kind:      events.KindSessionInjectUnconfirmed,
		Severity:  events.SeverityWarning,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   sess.Name,
		Message:   fmt.Sprintf("inject %s sent, effect not seen: composer reads %s", intent, state),
	})
}

// captureVisibleEnd stands in for an omitted end bound. tmux clamps an
// over-large -E to the last visible row, which is also tmux's own default
// end — so a start-only request spans scrollback through the bottom of
// the screen instead of stopping at -E 0, the TOP visible line (a
// one-line span on alternate-screen panes; marvel#114).
const captureVisibleEnd = 100000

// captureBounds resolves the optional start/end params to concrete tmux
// bounds. Either bound alone triggers a range capture; the missing bound
// defaults to tmux's own default for that side (-S 0 = top of visible,
// -E clamped to bottom of visible).
func captureBounds(p daemonrpc.CaptureParams) (start, end int, ranged bool) {
	if p.Start == nil && p.End == nil {
		return 0, 0, false
	}
	start, end = 0, captureVisibleEnd
	if p.Start != nil {
		start = *p.Start
	}
	if p.End != nil {
		end = *p.End
	}
	return start, end, true
}

func (d *Daemon) handleCapture(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.CaptureParams
	if err := json.Unmarshal(params, &p); err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}

	sess, err := d.store.GetSession(p.SessionKey)
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	if sess.PaneID == "" {
		return daemonrpc.Response{Error: fmt.Sprintf("session %s has no pane", p.SessionKey)}
	}

	// A repaint is a request, not a promise: a failure to signal is reported
	// beside the capture and never fails it.
	// Reading the composer repaints first, so --composer nudges once whether or
	// not --repaint is also given, and the read after it does not nudge again.
	repaint, target := "", ""
	if p.Repaint || p.Composer {
		res, rerr := d.repaintSettled(sess.PaneID, p.SettleMS)
		repaint, target = repaintStatus(res, rerr), res.Target
	}

	var content string
	start, end, ranged := captureBounds(p)
	switch {
	case ranged && p.Escapes:
		content, err = d.driver.CapturePaneRangeEscapes(sess.PaneID, start, end)
	case ranged:
		content, err = d.driver.CapturePaneRange(sess.PaneID, start, end)
	case p.Escapes:
		content, err = d.driver.CapturePaneEscapes(sess.PaneID)
	default:
		content, err = d.driver.CapturePane(sess.PaneID)
	}
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("capture %s: %v", p.SessionKey, err)}
	}

	out := map[string]string{
		"status":  "captured",
		"session": p.SessionKey,
		"content": content,
	}
	if p.Repaint {
		out["repaint"] = repaint
		out["repaint_target"] = target
	}
	// A plain capture drops the dim attribute, and with it the one thing that
	// tells a composer suggestion from a typed draft. Say so, so the caller can
	// ask for the attributes (marvel#941). It is a second read of the same span,
	// and a failure of it never fails the capture. The two reads are not one
	// capture, so a pane that changes between them can give a notice for text the
	// plain read does not show, or miss one; the notice is a hint, and -e is the
	// answer. -e and --composer already answer the question, so they carry no
	// notice.
	if !p.Escapes && !p.Composer {
		var raw string
		var rerr error
		if ranged {
			raw, rerr = d.driver.CapturePaneRangeEscapes(sess.PaneID, start, end)
		} else {
			raw, rerr = d.driver.CapturePaneEscapes(sess.PaneID)
		}
		if rerr == nil && composer.HasDim(raw) {
			out["dim_removed"] = "true"
		}
	}
	if p.Composer {
		// The state is read from a capture in the reader's mode. When the content
		// is that same capture (an unranged read in the same mode), content and
		// state come from the same bytes and cannot disagree.
		reader := composer.ReaderFor(sess.Runtime.Name)
		var state composer.State
		var cerr error
		if !ranged && p.Escapes == reader.Escapes() {
			state = composerState(reader, target, content)
		} else {
			state, cerr = d.readComposerAfterNudge(sess, reader, target)
		}
		out["composer"] = string(state)
		if cerr != nil {
			out["composer_error"] = cerr.Error()
		}
	}
	return respond(out)
}

// stopMode decodes the stop params into the shutdown mode. Absent or
// empty params mean detach; a client that predates the flag must not
// get a teardown.
func stopMode(params json.RawMessage) (teardown bool, mode string, err error) {
	var p daemonrpc.StopParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return false, "", err
		}
	}
	if p.Teardown {
		return true, "teardown", nil
	}
	return false, "detach", nil
}

// handleReap lists marvel-* tmux state this daemon does not own and,
// only when the caller confirms, destroys it.
//
// It is the other half of the 2026-08-07 ruling. Leaving unrecorded
// state alone is the safe default, and it accumulates; this is how an
// operator clears it deliberately, having seen what they are about to
// lose. Confirmation is the caller's explicit flag, never inferred, so
// the destructive branch cannot be reached by a command that merely
// looks like a query.
type orphansResult struct {
	Orphans []OrphanRecord `json:"orphans"`
}

// orphanRecords snapshots the orphan registry and decorates each key with
// its workspace/team/role from the current session record, so the report
// filters beside that session's other state. Resolving at read time keeps
// the coordinates fresh across shifts that reuse a key.
func (d *Daemon) orphanRecords() []OrphanRecord {
	records := d.orphans.snapshot(time.Now())
	for i := range records {
		if sess, err := d.store.GetSession(records[i].SessionKey); err == nil {
			records[i].Workspace = sess.Workspace
			records[i].Team = sess.Team
			records[i].Role = sess.Role
		}
	}
	return records
}

// handleOrphans reports session keys with a live orphan presenter — a
// process heartbeating with a token minted for an earlier incarnation of
// the key. Read-only: marvel reports orphans and never kills them
// (aae-orc-m4of; the never-destroy rule from PRs #123, #132 stands).
func (d *Daemon) handleOrphans() daemonrpc.Response {
	return respond(orphansResult{Orphans: d.orphanRecords()})
}

func (d *Daemon) handleReap(params json.RawMessage) daemonrpc.Response {
	var p struct {
		Confirm    bool `json:"confirm"`
		Homes      bool `json:"homes"`
		EmptyBases bool `json:"empty_bases"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
		}
	}
	if p.Homes && p.EmptyBases {
		return daemonrpc.Response{Error: "reap: choose one of homes and empty_bases"}
	}
	if p.Homes {
		// The home sweep is its own listing: harness homes and codex daemons,
		// not tmux state. It lists unless confirmed.
		return respond(d.sessMgr.SweepHomes(p.Confirm))
	}
	if p.EmptyBases {
		// Other layouts' empty temp bases: one rmdir each, only on confirm.
		return respond(d.sessMgr.SweepEmptyBases(p.Confirm))
	}

	found, err := d.sessMgr.UnrecordedTmuxState()
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}

	// Orphans ride along as evidence, not as reap targets: a stale-token
	// presenter is a process marvel will not kill (aae-orc-m4of), distinct
	// from the unrecorded panes reap destroys. Naming both is candidate 1
	// of m4of — reap names processes as well as panes.
	orphans := d.orphanRecords()

	if !p.Confirm {
		return respond(map[string]any{
			"reaped":     false,
			"candidates": found,
			"orphans":    orphans,
		})
	}

	_, killed, err := d.sessMgr.AdoptOrKill()
	if err != nil {
		return daemonrpc.Response{Error: err.Error()}
	}
	return respond(map[string]any{
		"reaped":     true,
		"killed":     killed,
		"candidates": found,
		"orphans":    orphans,
	})
}

// StopResult is what a stop request reports back before the daemon exits.
type StopResult struct {
	Status string `json:"status"`
	Mode   string `json:"mode"`
	// Unowned lists the marvel-* tmux state this daemon has no record of.
	// Teardown deletes recorded sessions and kills recorded workspaces'
	// tmux sessions, so anything in here survives it.
	Unowned []string `json:"unowned,omitempty"`
	// TransientCredentials is how many in-memory credentials this daemon holds,
	// which a detach drops (a reexec carries them; a stop does not). A pointer,
	// so a zero is present and an older daemon's answer, which has no field, is
	// not mistaken for it. Never a value (aae-orc-4h9xp).
	TransientCredentials *int `json:"transient_credentials,omitempty"`
}

// stopReport builds the response for a stop request, surveying what a
// teardown will leave standing.
//
// Teardown is scoped to recorded state on purpose: Decision 5
// (docs/design/daemon-isolation.md, ratified 2026-08-07) reserves the
// destruction of marvel-* tmux state this daemon does not own for the
// explicit acts, `marvel daemon --reclaim` and `marvel reap --confirm`.
// A daemon that swept by name at teardown would destroy a second
// daemon's fleet, which is the bug that ruling was written to end.
//
// What was missing is the honesty, not the sweep. The CLI printed
// "agents torn down" whatever survived, because this response was built
// before shutdown and carried nothing about it. Surveying here, on the
// request goroutine, is what makes the answer reachable at all: the
// shutdown goroutine ends the process. See ArcavenAE/marvel#92.
func (d *Daemon) stopReport(teardown bool, mode string) daemonrpc.Response {
	res := StopResult{Status: "stopping", Mode: mode}
	held := len(d.store.ListCredentials())
	res.TransientCredentials = &held
	if teardown {
		found, err := d.sessMgr.UnrecordedTmuxState()
		if err != nil {
			// A survey that cannot run is worth a log line and nothing
			// more: refusing the stop over it would strand the operator.
			log.Printf("survey unowned tmux state: %v", err)
		}
		res.Unowned = found
	}
	return respond(res)
}

// exitProcess ends the process once shutdown has run. exit is nil in
// production and set by a test, which cannot survive os.Exit.
func (d *Daemon) exitProcess(code int) {
	if d.exit != nil {
		d.exit(code)
		return
	}
	os.Exit(code)
}

func (d *Daemon) handleStop(params json.RawMessage) daemonrpc.Response {
	teardown, mode, err := stopMode(params)
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
	}
	if len(params) > 0 {
		var p daemonrpc.StopParams
		_ = json.Unmarshal(params, &p) // stopMode already validated the shape
		d.keepBus = p.KeepBus
	}
	// Survey before the shutdown goroutine starts, so the answer is
	// computed while the process is still alive to send it.
	resp := d.stopReport(teardown, mode)
	// Shut down off the request goroutine: the client is still reading
	// this connection, and the listener closes inside shutdown.
	go func() {
		time.Sleep(100 * time.Millisecond)
		if teardown {
			d.Stop()
		} else {
			d.Detach()
		}
		d.exitProcess(0)
	}()
	return resp
}

// revisionLabel names the commit a target was built from, and says when the
// tree it was built from had uncommitted changes.
func revisionLabel(t reexecTarget) string {
	if t.Revision == "" {
		return "unrecorded"
	}
	if t.Modified {
		return t.Revision + ", modified"
	}
	return t.Revision
}

// handleReexec tells the running daemon to replace its own process image
// with a fresh exec of a marvel binary, adopting the live panes rather than
// stopping the agents. The CLI (`marvel daemon reexec`, or
// `marvel upgrade --daemon` after the binary is installed) calls this; the
// daemon must exec itself because the CLI cannot exec the daemon's process.
//
// With no exec_path it execs the daemon's own path, as it always has, which is
// right when an upgrade replaces the binary in place. With exec_path it execs
// that file instead, after the checks in validateReexecTarget; the CLI sends
// its own path, so an install that keeps each version in its own directory
// adopts the new build. exec_path is refused from any caller that is not on the
// local unix socket, admin keys included.
func (d *Daemon) handleReexec(params json.RawMessage, c caller) daemonrpc.Response {
	var p daemonrpc.ReexecParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
		}
	}
	// Resolve the binary here so an unresolvable path is reported to the
	// client without detaching; better to keep serving than to stop and
	// then find nothing to exec.
	var exe string
	if p.ExecPath == "" {
		self, err := d.resolveSelf()
		if err != nil {
			return daemonrpc.Response{Error: err.Error()}
		}
		exe = self
	} else {
		if !c.local {
			log.Printf("reexec refused: exec_path over mrvl:// by key %s", c.fingerprint)
			return daemonrpc.Response{Error: errNotLocal.Error()}
		}
		target, err := validateReexecTarget(p.ExecPath, d.build.Version)
		if err != nil {
			log.Printf("reexec refused: %v", err)
			return daemonrpc.Response{Error: err.Error()}
		}
		exe = target.Path
		who := c.fingerprint
		if who == "" {
			who = "local socket"
		}
		oldPath, _ := d.resolveSelf()
		msg := fmt.Sprintf("reexec into %s (%s, %s, commit %s) from %s (%s, %s), requested by %s",
			target.Path, target.Version, target.Channel, revisionLabel(target),
			oldPath, d.build.Version, d.build.Channel, who)
		// The ring does not survive the exec, so the same line goes to the log.
		log.Printf("daemon.reexec: %s", msg)
		events.Emit(d.events, events.Event{
			Kind:     events.KindDaemonReexec,
			Severity: events.SeverityInfo,
			Actor:    fmt.Sprintf("pid=%d", os.Getpid()),
			Message:  msg,
		})
	}
	// Prepare the credential handoff here, so the response can say whether the
	// credentials will travel (carried), cannot (declined, over-cap, failed)
	// or are none. The prepared handoff waits for ReexecTo.
	h := d.prepareHandoff(exe)
	d.setPendingHandoff(h)
	// Re-exec off the request goroutine so this response reaches the
	// client before the process image is replaced, mirroring handleStop.
	go func() {
		time.Sleep(100 * time.Millisecond)
		if rerr := d.ReexecTo(exe); rerr != nil {
			log.Printf("reexec failed after detach: %v; start a fresh daemon to adopt the running panes", rerr)
			d.exitProcess(1)
		}
	}()
	return respond(map[string]string{"status": "reexec", "binary": exe, "handoff": h.Outcome()})
}

// busLeafCredential is the Store credential whose presence turns on the
// leaf remote in the rendered broker conf (brief 9 S3 names it; S6 consumes
// it through the broker environment).
const busLeafCredential = "bus/leaf"

// attachServices binds this daemon to its cluster's Services list
// (docs/design/services-list.md section 1.3) and attaches each entry by
// provider. The client config names clusters by how to reach them, and
// the daemon is reached at exactly one socket path, so the entry whose
// socket is ours is ours. A cluster with no services leaves d.bus nil. A
// list the validator refuses is logged and skipped rather than refusing
// the daemon; sessions still run, they just get no managed service. One
// arm today, nats-server; a second driver joins the loop, not a second
// bespoke function.
func (d *Daemon) attachServices(socketPath string) error {
	cfg, err := config.Load()
	if !configLoadUsable(err) {
		log.Printf("services: client config unreadable, no managed service: %v", err)
		return nil
	}
	if cfg == nil {
		return nil
	}
	cl := cfg.ClusterForSocket(socketPath)
	if cl == nil {
		return nil
	}
	d.bootCluster = cl
	// The first segment of every seat URI, set before any service is attached
	// so a named cluster with no bus still names its seats.
	d.sessMgr.SeatCluster = cl.Name
	entries, refused := config.PartitionServices(cl)
	// An entry the registries do not carry is skipped alone; the entries
	// beside it, the bus included, still attach (marvel#916). Each refusal
	// is logged by itself, including when nothing is left to attach.
	for _, rerr := range refused {
		log.Printf("services: cluster %s: entry skipped: %v", cl.Name, rerr)
	}
	if len(entries) == 0 && len(refused) > 0 {
		log.Printf("services: cluster %s has an invalid services list, nothing attached", cl.Name)
		return nil
	}
	if len(entries) == 0 {
		return nil
	}
	if nerr := config.ValidateClusterName(cl.Name); nerr != nil {
		log.Printf("services: %v; nothing attached", nerr)
		return nil
	}
	layout, lerr := paths.Default()
	if lerr != nil {
		log.Printf("services: resolve layout: %v", lerr)
		return nil
	}
	return d.attachEntries(cl, entries, layout, attachArms)
}

// attachBus is the nats-server arm of attachServices: it renders the
// broker configuration once and supervises the broker, or for an adopted
// or external bus hands sessions the URL and nothing else. It returns the
// broker's Lifecycle, nil when there is no child; attachEntries records it.
func (d *Daemon) attachBus(cl *config.Cluster, svc *config.Service, layout paths.Layout) (service.Lifecycle, error) {
	spec, err := svc.BusSpec()
	if err != nil {
		return nil, err
	}
	rb := spec.Resolve(layout.StateDir())
	if !rb.Managed {
		// Sessions still learn the URL; there is no authorization to hand out.
		d.sessMgr.Bus = bus.NewAdopted(rb)
		log.Printf("bus: cluster %s reaches an existing broker at %s (mode %s); sessions receive NATS_URL, nothing rendered", cl.Name, rb.URL, rb.Mode)
		return nil, nil
	}
	mgr, merr := bus.NewManager(filepath.Join(layout.StateDir(), "nats"), cl.Name, rb, d.store, func() bool {
		_, gerr := d.store.GetCredential(busLeafCredential)
		return gerr == nil
	})
	if merr != nil {
		return nil, merr
	}
	sup, serr := bus.NewSupervisor(mgr, layout.RunDir(), layout.LogDir(), d.events)
	if serr != nil {
		return nil, serr
	}
	mgr.Events = d.events
	sup.SetLeafLossCause(d.leafLossCause)
	d.bus = mgr
	d.sessMgr.Bus = mgr
	// Render before start so the child reads a current conf; wire the
	// reloader after, so this first render is not asked to SIGHUP a broker
	// that is not running yet.
	// The leaf seed: Store memory to the child's environment, read at each
	// spawn so a restart after `credential put bus/leaf` carries it. Nothing
	// else sees it: not the conf, not the log, not a session.
	sup.Env = func() []string {
		seed, err := d.store.RevealCredentialValue(busLeafCredential)
		if err != nil {
			return nil
		}
		return []string{bus.LeafSeedEnv + "=" + string(seed)}
	}
	d.regenerateBus("start")
	lc := bus.NewLifecycle(sup)
	mgr.Reloader = lc
	// The moment after the listener answers and before any session may
	// spawn belongs to provisioning: a bare broker strands the shim
	// (finding-166). Runs as the admin identity, idempotent, and a failure
	// is a start failure rather than a fleet that looks running and is not.
	sup.AfterReady = func() error {
		admin := mgr.Admin()
		got, perr := bus.Provision(context.Background(), mgr.URL(), admin.Name, admin.Password)
		if perr != nil {
			return perr
		}
		msg := fmt.Sprintf("broker %s provisioned: %s", rb.Listen, got)
		log.Printf("%s: %s", events.KindBusProvisioned, msg)
		events.Emit(d.events, events.Event{Kind: events.KindBusProvisioned, Severity: events.SeverityInfo, Message: msg})
		return nil
	}
	if err := lc.Start(context.Background()); err != nil {
		return nil, err
	}
	// The escalation publisher dials the broker as the admin identity on its
	// first publish, and reads the address and credential each time it dials.
	d.teamCtrl.Publisher = bus.NewRoleInboxPublisher(func() (string, string, string) {
		admin := mgr.Admin()
		return mgr.URL(), admin.Name, admin.Password
	})
	d.teamCtrl.LeafUp = leafGate(sup.Status)
	d.teamCtrl.BusGate = func() (bool, string) {
		if sup.Ready() {
			return true, ""
		}
		st := sup.Status()
		if st.BackoffUntil != "" {
			return false, fmt.Sprintf("bus %s is down; restart #%d waits until %s", rb.Listen, st.Restarts, st.BackoffUntil)
		}
		// A structural miss holds new spawns while the process stays up
		// (aae-orc-vy6k7); the reason names what is missing so the
		// operator reads it from the hold, not from the ring.
		if s := st.Structure; s != nil && st.PID != 0 {
			switch {
			case !s.Provisioned:
				return false, fmt.Sprintf("bus %s is missing %s; re-provisioning, nothing is restarted", rb.Listen, strings.Join(s.Missing, ", "))
			case !s.Authorized:
				return false, fmt.Sprintf("bus %s has no authorization loaded; one reload sent, holding until it lands", rb.Listen)
			}
		}
		return false, fmt.Sprintf("bus %s is not ready", rb.Listen)
	}
	return lc, nil
}

// busStatus is the bus.Status both bus.status and daemon.status return, and
// false when the cluster has no bus.
func (d *Daemon) busStatus() (bus.Status, bool) {
	var st bus.Status
	switch {
	case d.lifecycle != nil:
		st = d.lifecycleStatus()
	case d.sessMgr.Bus != nil:
		st = bus.Status{Managed: false, URL: d.sessMgr.Bus.URL(), Leaf: "n/a"}
		if a, ok := d.sessMgr.Bus.(bus.Adopted); ok {
			rb := a.Bus()
			read := bus.ReadAdoptedStatus(rb, time.Now())
			st.Leaf, st.HubDeclared = read.Leaf, read.HubDeclared
			st.LeafSince, st.LeafObservedAt, st.LeafValidUntil = read.LeafSince, read.LeafObservedAt, read.LeafValidUntil
			st.Class, st.Provider, st.Mode, st.CallerIdentity = rb.Class, rb.Provider, string(rb.Mode), rb.CallerIdentity
		}
	default:
		return bus.Status{}, false
	}
	return st, true
}

// busDetail is the one bus-typed read the daemon keeps on the lifecycle: the
// status detail the RPC serves, until it moves behind the interface.
type busDetail interface{ BusStatus() bus.Status }

// lifecycleStatus is the RPC status for the attached lifecycle: the provider's
// own detail when it offers one, else the plain status mapped onto the fields
// every provider has.
func (d *Daemon) lifecycleStatus() bus.Status {
	if bd, ok := d.lifecycle.(busDetail); ok {
		return bd.BusStatus()
	}
	st := d.lifecycle.Status()
	return bus.Status{Managed: true, Ready: st.Ready, PID: st.PID, Restarts: st.Restarts}
}

// handleBusStatus serves `marvel bus status`: the supervised broker when
// there is one, the adopted URL when the cluster only points at a bus, and
// a plain "no bus" otherwise.
func (d *Daemon) handleBusStatus() daemonrpc.Response {
	st, ok := d.busStatus()
	if !ok {
		return daemonrpc.Response{Error: daemonrpc.NoBusReply}
	}
	return respond(st)
}

// handleBackendVerify answers which backend each session is actually on and
// whether the layers agree (BT7). It runs here rather than in the CLI because
// the overlay directory is the session manager's own state; see
// session.Manager.VerifyBackend.
func (d *Daemon) handleBackendVerify(params json.RawMessage) daemonrpc.Response {
	var p daemonrpc.BackendVerifyParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return daemonrpc.Response{Error: fmt.Sprintf("bad params: %v", err)}
		}
	}
	sessions := d.store.ListSessions()
	out := make([]api.BackendVerification, 0, len(sessions))
	for _, sess := range sessions {
		if p.Session != "" && sess.Key() != p.Session {
			continue
		}
		out = append(out, d.sessMgr.VerifyBackend(sess))
	}
	if p.Session != "" && len(out) == 0 {
		return daemonrpc.Response{Error: fmt.Sprintf("no session %s", p.Session)}
	}
	return respond(out)
}

// regenerateBus re-renders the managed broker's files from the applied
// teams and the leaf seed's presence and reloads the broker on a change. It
// is a no-op without a managed bus and quiet when nothing changed; a change
// or a failure lands on the ring.
func (d *Daemon) regenerateBus(reason string) {
	if d.bus == nil {
		return
	}
	changed, err := d.bus.Regenerate()
	d.emitBusRender(reason, changed, err)
}

// regenerateBusNoReload re-renders the managed broker's files without asking
// the broker to reload. The enrollment path uses it when only a fresh process
// can pick the change up (the leaf seed reaching a broker that booted
// unenrolled), so the caller restarts instead of the broker being SIGHUP'd
// with a conf it cannot resolve yet.
func (d *Daemon) regenerateBusNoReload(reason string) error {
	if d.bus == nil {
		return nil
	}
	changed, err := d.bus.Render()
	d.emitBusRender(reason, changed, err)
	return err
}

// emitBusRender records the outcome of a render on the ring and the log.
func (d *Daemon) emitBusRender(reason string, changed bool, err error) {
	switch {
	case err != nil && changed && errors.Is(err, bus.ErrReloadRefused):
		// The files are written; the broker declined to reload them and keeps
		// its old configuration until it restarts (aae-orc-mqvn5).
		msg := fmt.Sprintf("bus config rendered, but the broker refused the reload (%s): %v", reason, err)
		events.Emit(d.events, events.Event{Kind: events.KindBusRendered, Severity: events.SeverityWarning, Message: msg})
		log.Printf("%s: %s", events.KindBusRendered, msg)
	case err != nil:
		msg := fmt.Sprintf("bus config not rendered (%s): %v", reason, err)
		events.Emit(d.events, events.Event{Kind: events.KindBusRendered, Severity: events.SeverityWarning, Message: msg})
		log.Printf("%s: %s", events.KindBusRendered, msg)
	case changed:
		msg := fmt.Sprintf("bus config rendered (%s): %s", reason, d.bus.ConfPath())
		events.Emit(d.events, events.Event{Kind: events.KindBusRendered, Severity: events.SeverityInfo, Message: msg})
		log.Printf("%s: %s", events.KindBusRendered, msg)
	}
}

// stopBus ends the broker's supervision. The child outlives the daemon only
// when the daemon is handing over (reexec, --keep-bus); teardown always takes
// it down.
func (d *Daemon) stopBus(teardown bool) {
	if d.lifecycle != nil {
		d.lifecycle.Stop(d.keepBus && !teardown)
	}
}

// restartBus restarts the supervised broker so a change that only a new
// process can pick up (the leaf seed in its environment) takes effect. A
// failure is logged and surfaced as bus.crashed-shaped warning text on the
// ring; the controller's hold covers the gap until the next successful
// start.
func (d *Daemon) restartBus(reason string) {
	if d.lifecycle == nil {
		return
	}
	if err := d.lifecycle.Restart(reason); err != nil {
		msg := fmt.Sprintf("bus restart (%s) failed: %v", reason, err)
		events.Emit(d.events, events.Event{Kind: events.KindBusCrashed, Severity: events.SeverityWarning, Message: msg})
		log.Printf("%s: %s", events.KindBusCrashed, msg)
	}
}

// enrollLeafSeed brings the leaf up after a bus/leaf seed is stored. It reloads
// when the running broker's environment already carries the seed, and restarts
// only when the broker booted unenrolled so a fresh process reads the seed from
// its environment. That restart is the one accepted bounce (surfaced as its own
// "picking up the leaf seed" start, never as a connect/disconnect); afterward
// the environment carries the seed for the process's life and the toggle is
// reload-only (aae-orc-ct0l4).
func (d *Daemon) enrollLeafSeed() {
	if d.bus == nil {
		return
	}
	if d.lifecycle != nil && d.leafSeedNeedsRestart() {
		// The running broker cannot resolve the current seed on a reload (it
		// booted unenrolled, or its environment carries a different seed than
		// the one now stored). Render without reloading, then restart so the
		// new process reads it. When the operator has the leaf detached, the
		// restart still loads the seed (so a later connect is reload-only) but
		// renders no leaf, so the reason says so and the bounce is not read as
		// a failed bring-up.
		reason := "picking up the leaf seed after enrollment"
		if !d.bus.LeafAttached() {
			reason += "; leaf stays detached until connect"
		}
		if err := d.regenerateBusNoReload("credential.put " + busLeafCredential); err != nil {
			// Restarting on a conf that did not render would read stale files;
			// the render error is already on the ring, so hold and let the next
			// enrollment or reconcile retry.
			return
		}
		d.restartBus(reason)
		return
	}
	d.regenerateBus("credential.put " + busLeafCredential)
}

// leafSeedNeedsRestart reports whether picking up the enrolled seed needs a
// fresh broker process rather than a reload. nats-server reads the seed from
// its environment once at start, so a broker that booted unenrolled, or one
// whose environment carries a different seed than the one now stored (a
// rotation), cannot resolve the current seed on SIGHUP.
func (d *Daemon) leafSeedNeedsRestart() bool {
	ef, ok := d.lifecycle.(service.EnvFingerprinter)
	if !ok {
		return false // a provider that cannot report a fingerprint is left to a reload
	}
	fp, set := ef.EnvFingerprint(bus.LeafSeedKey)
	if !set {
		return true
	}
	seed, err := d.store.RevealCredentialValue(busLeafCredential)
	if err != nil {
		return false // nothing to compare against; a reload is the safe default
	}
	return bus.SeedFingerprint(seed) != fp
}

// handleBusLeafConnect and handleBusLeafDisconnect toggle the leaf link on a
// managed broker without a bounce: they render the leafnodes block in or out
// and reload (SIGHUP), leaving the seed enrolled and every local session
// connected. They never restart; the one enrollment restart lives in
// enrollLeafSeed (aae-orc-ct0l4).
func (d *Daemon) handleBusLeafConnect() daemonrpc.Response {
	return d.setLeafAttached(true, "bus.leaf.connect")
}

func (d *Daemon) handleBusLeafDisconnect() daemonrpc.Response {
	return d.setLeafAttached(false, "bus.leaf.disconnect")
}

func (d *Daemon) setLeafAttached(attached bool, reason string) daemonrpc.Response {
	if d.bus == nil || d.lifecycle == nil {
		return daemonrpc.Response{Error: "no managed bus is configured for this cluster; connect and disconnect apply to a marvel-supervised broker"}
	}
	if d.bus.Bus().HubURL == "" {
		return daemonrpc.Response{Error: "this daemon's config, read once at start, declares no hub (bus.hub.url), so there is no leaf to connect or disconnect; " +
			"if the file declares one now, run `marvel daemon reexec` to re-read it, then push the leaf credential again with `marvel credential put bus/leaf --value-file <seed-file>` (a reexec drops it, marvel#339); " +
			"run both with the same --cluster or --socket you used to reach this daemon, since a bare marvel may resolve to a different one"}
	}
	changed, read, err := d.bus.SetLeafAttachedRead(attached)
	if err != nil {
		return daemonrpc.Response{Error: fmt.Sprintf("%s: %v", reason, err)}
	}
	verb := "disconnected"
	if attached {
		verb = "connected"
	}
	if changed && read {
		msg := fmt.Sprintf("leaf %s from %s by config reload; local sessions kept", verb, d.bus.Bus().HubURL)
		events.Emit(d.events, events.Event{Kind: events.KindBusReloaded, Severity: events.SeverityInfo, Message: msg})
		log.Printf("%s: %s", events.KindBusReloaded, msg)
	}
	return respond(d.lifecycleStatus())
}

// injectOrigin says who sent an inject: the transport the daemon itself saw,
// then what the caller declared about itself. The two are labelled apart so a
// reader can tell a verified key fingerprint from a claimed seat name. An
// attested peer block (pid, tty, seat, chain; the resolver in
// docs/design/handoff-missing-delivery.md layer 2) joins as peer_* keys without
// renaming these.
func injectOrigin(c caller, from daemonrpc.Injector) string {
	transport := "unknown"
	switch {
	case c.local:
		transport = "local"
	case c.fingerprint != "":
		transport = "ssh:" + cleanDeclared(c.fingerprint)
	}
	return fmt.Sprintf("transport=%s declared_session=%s declared_user=%s",
		transport, cleanDeclared(from.Session), cleanDeclared(from.User))
}

// declaredMax caps one declared value, so a caller cannot flood the one-line
// message.
const declaredMax = 64

// cleanDeclared makes caller-supplied text one safe token in a line of key=value
// pairs, so a declaration cannot write a field of its own. Format and
// line-separator characters (which can reorder or break the display) are
// dropped; whitespace and "=" (which would start another field) become "_";
// other control characters are dropped; the length is capped. An absent value
// is "-".
func cleanDeclared(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == declaredMax {
			break
		}
		switch {
		case unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			continue
		case unicode.IsSpace(r) || r == '=':
			r = '_'
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			continue
		}
		b.WriteRune(r)
		n++
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}

// sendInject sends the clear key, if any, then the text with its Enter, and
// records the inject only when every key reached the pane. The Enter goes out in
// the same driver call as the text, so a failed Enter is a failed text send.
// A failed send leaves no session.injected event, as it never did: that event
// says keystrokes were delivered, and the error answers the caller. A clear key
// that had already gone out is named in the error, since it is otherwise the one
// keystroke of the inject with no trace.
func sendInject(drv keySender, ring *events.Ring, sess api.Session, p daemonrpc.InjectParams, clearKey, origin string) error {
	if clearKey != "" {
		if err := drv.SendKeys(sess.PaneID, clearKey, false, false); err != nil {
			return fmt.Errorf("clear: %w", err)
		}
	}
	if err := drv.SendKeys(sess.PaneID, p.Text, p.Literal, p.Enter); err != nil {
		if clearKey != "" {
			return fmt.Errorf("%w (the clear key %s was already sent)", err, clearKey)
		}
		return err
	}
	recordInject(ring, sess, p, clearKey, origin)
	return nil
}

// recordInject emits session.injected for keystrokes that reached a pane. It
// records what was sent and not the text: the byte count of literal text, which
// is pasted as is; the key itself for a named key; the Enter key alone when an
// empty literal text sends only that; and the clear key that went out before
// the text, if one did. It never records typed text.
func recordInject(ring *events.Ring, sess api.Session, p daemonrpc.InjectParams, clearKey, origin string) {
	what := fmt.Sprintf("%d bytes literal=%v", len(p.Text), p.Literal)
	switch {
	case !p.Literal:
		what = "key (unrecognized)"
		if recognizedKey(p.Text) {
			what = "key " + p.Text
		}
	case p.Text == "" && p.Enter:
		// Nothing is pasted; the driver sends the Enter key and no bytes.
		what = "key Enter"
	}
	msg := fmt.Sprintf("inject %s enter=%v", what, p.Enter)
	if clearKey != "" {
		msg += " clear=" + clearKey
	}
	msg += " " + origin
	log.Printf("inject: %s <- %s", sess.Key(), msg)
	events.Emit(ring, events.Event{
		Kind:      events.KindSessionInjected,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   sess.Name,
		Message:   msg,
	})
}

// namedKeys are the tmux key names, without modifiers, that an inject records.
var namedKeys = map[string]bool{
	"Enter": true, "Escape": true, "Tab": true, "BTab": true, "Space": true,
	"BSpace": true, "DC": true, "Up": true, "Down": true, "Left": true,
	"Right": true, "Home": true, "End": true, "PageUp": true, "PageDown": true,
	"PgUp": true, "PgDn": true,
}

// keyChord matches a modifier chord on one character (C-c, M-x, C-M-a) or a
// function key (F1 to F12).
var keyChord = regexp.MustCompile(`^((C|M|S)-)+[A-Za-z0-9]$|^F([1-9]|1[0-2])$`)

// recognizedKey reports whether s is a tmux key name this record may show. With
// literal off tmux types a word it does not know as plain characters, so
// anything else could be text and is not recorded.
func recognizedKey(s string) bool {
	return namedKeys[s] || keyChord.MatchString(s)
}

// linkedWorktree reports whether dir sits inside a linked git worktree. It
// resolves symlinks in dir first, so a symlinked cwd is judged by where it
// points, then walks up to the first .git. A .git that is a directory (or a
// symlink to one, hence Stat and not Lstat) is an ordinary checkout. A .git
// that is a file holds a `gitdir:` pointer, and only a pointer into
// `<repo>/.git/worktrees/<name>` is a linked worktree: a submodule's points
// into `.git/modules/<name>` and a --separate-git-dir checkout's elsewhere. A
// directory that does not exist, or no repository at all, is not a worktree.
func linkedWorktree(dir string) bool {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	for d := filepath.Clean(dir); ; {
		if info, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			if info.IsDir() {
				return false
			}
			return worktreePointer(filepath.Join(d, ".git"))
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

// worktreePointer reports whether the .git file at path points into a
// repository's worktrees directory.
func worktreePointer(path string) bool {
	body, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(body)), "gitdir:")
	if !ok {
		return false
	}
	return filepath.Base(filepath.Dir(filepath.Clean(strings.TrimSpace(target)))) == "worktrees"
}

// repaintStatus names the outcome of a repaint request for the capture result.
// "signalled" means the pane's size was nudged, not that the program redrew.
func repaintStatus(res tmux.RepaintResult, err error) string {
	if err != nil {
		return "unavailable: " + strings.Join(strings.Fields(err.Error()), " ")
	}
	if res.RestoreSkipped {
		return "signalled, restore skipped: size changed underneath"
	}
	return "signalled"
}

// repaintSettle is how long the nudge is held and then how long the capture
// waits for the restore's redraw: the caller's value, bounded.
func repaintSettle(settleMS int) time.Duration {
	settle := time.Duration(settleMS) * time.Millisecond
	if settle <= 0 {
		settle = defaultRepaintSettle
	}
	return min(settle, repaintSettleMax)
}

// defaultRepaintSettle is how long a repaint capture waits for the redraw to
// land, and repaintSettleMax bounds what a caller may ask for.
const (
	defaultRepaintSettle = 300 * time.Millisecond
	repaintSettleMax     = 10 * time.Second
)

// refuseUnadmittedGlobalRoles is the early, loud half of the two-key guard
// (global-role-declaration.md section 6): a role whose manifest declares the
// global tier on a cluster that does not admit its name is refused before
// anything is stored, naming the role and the config key. The guard itself is
// the resolver, which runs at every render; this lets an author see the mistake
// at apply. With no bus there is no global tier to widen, so a declaration is
// inert there and nothing is refused.
func refuseUnadmittedGlobalRoles(m *api.Manifest, b session.BusEnv) error {
	if b == nil {
		return nil
	}
	for _, mt := range m.Teams {
		for _, r := range mt.Roles {
			if r.GlobalRole != api.GlobalRoleSupervisor {
				continue
			}
			if b.GlobalRole(api.Role{Name: r.Name, GlobalRole: r.GlobalRole}) == "" {
				return fmt.Errorf("apply manifest: team %s role %s declares global_role %q but the cluster does not admit it: list %q under global_roles on the message-bus entry of the client config", mt.Name, r.Name, r.GlobalRole, r.Name)
			}
		}
	}
	return nil
}

// startsWithMenuDigit reports whether an inject's text, after leading whitespace
// and invisible format characters (a zero-width space, a byte-order mark, a word
// joiner), starts with "1", "2" or "3", whatever Literal and Enter say. The
// fullwidth forms of the three digits count too. Starting with the digit is the
// test, not being only the digit, because a menu that selects by number may act
// on the first character ("3 " or "13" typed at a numbered menu are not known to
// do nothing). Whether a menu does is unverified until P-UL7 captures one, and
// so is whether it ignores a non-option key before the digit ("x3"), which this
// does not cover. Digits of other scripts are not mapped: nothing says a menu
// reads them, and the list of every Unicode digit is not this check's to keep.
func startsWithMenuDigit(p daemonrpc.InjectParams) bool {
	t := strings.TrimLeftFunc(p.Text, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
	if t == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(t)
	if r >= '\uff10' && r <= '\uff19' { // fullwidth digits
		r = '0' + (r - '\uff10')
	}
	return r == '1' || r == '2' || r == '3'
}

// bareDigitRefusal is the second check a claude pane gets when the text starts
// with a menu digit and a usage-limit menu sample is held: the pane must show a composer the
// reader places as Empty or MidTurn, read from a capture taken with escapes. A
// pane the capture cannot place (a menu the sample does not match, a screen
// mid-stream with an empty composer, a shell) cannot be ruled out as a menu where
// a digit picks an option and option 3 spends money. HoldsText is not accepted,
// so a menu row that happens to read as a staged draft never rules itself out.
// With no sample nothing is checked, and nothing changes (marvel#559 part b).
func bareDigitRefusal(driver *tmux.Driver, sess api.Session, reader composer.Reader, menus []limitmenu.Sample) string {
	if reader.Name() != "claude" || len(menus) == 0 {
		return ""
	}
	content, err := driver.CapturePaneEscapes(sess.PaneID)
	if err != nil {
		return "the pane could not be read, so the capture cannot rule out a usage-limit menu, and text that starts with a menu digit is not typed blind: " + err.Error()
	}
	switch reader.Read(content) {
	case composer.Empty, composer.MidTurn:
		return ""
	}
	return "claude is not showing a composer the reader can place, so the capture cannot rule out a usage-limit menu, where a digit picks an option and option 3 spends money; nothing is typed (marvel#559). To send it anyway: --allow-bare-digit"
}

// bootConfig is the cluster's resume-on-boot setting and window for StartCold.
// A window that does not parse cannot arrive here, since config validation
// refuses it; the default stands if it somehow does.
func (d *Daemon) bootConfig() team.BootConfig {
	w, err := d.bootCluster.ResumeOnBootWindow()
	if err != nil {
		log.Printf("resume on boot: %v; using the default window", err)
		w = config.DefaultResumeOnBootWindow
	}
	return team.BootConfig{ClusterOn: d.bootCluster.ResumeOnBootEnabled(), Window: w}
}
