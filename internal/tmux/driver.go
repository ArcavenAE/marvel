// Package tmux provides a shell-out driver for tmux operations.
package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/procargs"
	"github.com/arcavenae/marvel/internal/proctable"
	"github.com/arcavenae/marvel/internal/seatenv"
	"github.com/arcavenae/marvel/internal/timing"
)

// DefaultHistoryLimit is the tmux history-limit (scrollback lines) marvel
// sets on every session it creates. tmux defaults to 2000, and finding-005
// measured that a capture-pane scrape of a 20000-line burst recovers only
// ~20% of the output at that default versus 100% at 100000. Sessions and
// the adopt-path pipe-pane both read scrollback, so the default starves
// them. Marvel sets this per session (never with the global -g flag) so it
// does not mutate the user's tmux server config.
const DefaultHistoryLimit = 100000

// DefaultExecTimeout bounds one tmux invocation. A healthy tmux answers in
// milliseconds, so the bound only ever fires when the server has stopped
// answering.
const DefaultExecTimeout = 10 * time.Second

// ErrTmuxTimeout reports a tmux command that did not return within the
// driver's bound and was killed. It means the answer is unknown. A caller
// must treat it as an outage, never as an absent pane or session, and
// match it with errors.Is.
var ErrTmuxTimeout = errors.New("tmux did not answer in time")

// Driver manages tmux sessions and panes by shelling out to the tmux binary.
type Driver struct {
	// timing records each tmux subcommand's duration. Nil records nothing.
	timing *timing.Registry
	binary string

	// gate reports whether the cluster is suspended; while it does, every tmux
	// invocation fails with ErrClusterSuspended before a process is started.
	// Nil means never. ungated marks a view made by Unguarded, which skips it.
	gate    func() bool
	ungated bool

	// execTimeout bounds each tmux invocation; zero means DefaultExecTimeout.
	execTimeout time.Duration

	// earlyExitWindow is how long an interactive pane keeps its status after
	// spawn; zero means DefaultEarlyExitWindow. Tests shorten it.
	earlyExitWindow time.Duration
	// pathPrepend and seatPrefix are the cluster's seat_env (SetSeatEnv). Zero
	// values leave a pane as it always was.
	pathPrepend []string
	unset       []string
	// secretNames are the seat secret variables (SetSeatSecretNames).
	secretNames []string

	// procs lists processes for the guard that tells a missing socket from a
	// missing server; nil means `ps -axo pid,args`.
	procs procList

	// socket is the tmux server socket name. Every tmux invocation
	// prepends -L <socket>, scoping the driver to a dedicated server.
	// Empty means the user's shared default tmux server, which is no
	// longer what NewDriver produces: it now derives a name from the
	// paths layout so each HOME gets its own tmux server.
	//
	// MARVEL_TMUX_SOCKET overrides the derived name. Tests use it to get
	// per-package isolation from the system-wide tmux.
	socket string

	// paneMu serializes SendKeys per pane. The daemon runs each inject
	// RPC in its own goroutine, so two concurrent injects to one pane
	// could otherwise interleave their tmux invocations (one call's text
	// landing between another call's text and Enter). Keyed by pane id;
	// paneMuGuard protects the map. The map grows with pane churn and is
	// not reaped: pane ids are cheap and the shim-in-pane path (kxce)
	// retires this whole class, so a reaper would be discarded work.
	paneMuGuard sync.Mutex
	// repaintMu holds one mutex per pane, taken across a whole repaint so two
	// repaints of a pane never interleave (the second would read the first's
	// widened size as the original). It is separate from paneMu so a repaint
	// does not hold up an inject.
	repaintMu sync.Map
	paneMu    map[string]*sync.Mutex
}

// NewDriver creates a tmux driver, verifying tmux is available.
//
// The driver always talks to a dedicated tmux server (tmux -L <name>).
// The name is MARVEL_TMUX_SOCKET when set, and otherwise is derived from
// the paths layout, so daemons under different HOMEs land on different
// tmux servers and cannot see each other's sessions.
//
// Before this, the default was the user's shared tmux server, which is
// how a second daemon destroyed the first's entire running fleet through
// the marvel-* session prefix. Two consequences worth stating:
//
//   - marvel sessions left on the shared default server by an older
//     build become invisible rather than adopted. They keep running.
//     Clean them up with `tmux -L default kill-session -t '=marvel-<name>'`.
//   - MARVEL_TMUX_SOCKET=default reproduces the old shared behavior
//     exactly, since `default` is tmux's own default server name.
//
// See docs/design/daemon-isolation.md decision 4.
func NewDriver() (*Driver, error) {
	path, err := exec.LookPath("tmux")
	if err != nil {
		return nil, fmt.Errorf("tmux not found: %w", err)
	}
	socket, err := SocketName()
	if err != nil {
		return nil, err
	}
	return &Driver{
		binary: path,
		socket: socket,
		paneMu: make(map[string]*sync.Mutex),
	}, nil
}

// PaneMarker is the tmux user option marvel sets on every pane it
// creates, and paneMarkerValue is what it sets it to. Read back into
// PaneInfo.Created and checked before anything destructive runs.
//
// A tmux user option rather than marvel state, because the fact has to
// outlive the daemon: a restarted daemon reconciles against panes it did
// not create in this process, and a pane's provenance cannot come from a
// store the daemon just rebuilt from disk.
const (
	PaneMarker      = "@marvel_pane"
	paneMarkerValue = "1"

	// PaneSessionMarker is the tmux user option holding the key of the
	// session a pane was made for. PaneLaunchMarker holds the id of the one
	// launch that made it, and PaneHomeMarker the harness home it was given.
	PaneSessionMarker = "@marvel_session"
	PaneLaunchMarker  = "@marvel_launch"
	PaneHomeMarker    = "@marvel_home"
)

// SocketEnv is the environment variable that overrides the derived tmux
// server name. Named here, once, because the driver and every caller
// that needs to report or reproduce the driver's target must agree on
// it; a second string literal elsewhere is how the control socket's
// default survived a fix by being declared twice (marvel #122).
const SocketEnv = "MARVEL_TMUX_SOCKET"

// SocketName resolves the tmux server name the driver will use: the
// SocketEnv override when set, otherwise the layout-derived name.
//
// Exported so operators and scripts can ask marvel which tmux server to
// reach rather than recomputing sha256(HOME) in shell. `just clean` and
// the demo runbook both need `tmux -L <name>`, and a shell reimplementation
// of the derivation would be a second definition of it.
func SocketName() (string, error) {
	if s := os.Getenv(SocketEnv); s != "" {
		return s, nil
	}
	layout, err := paths.Default()
	if err != nil {
		return "", fmt.Errorf("derive tmux socket name: %w", err)
	}
	return layout.TmuxSocketName(), nil
}

// lockPane acquires the per-pane inject lock and returns its unlock
// func. Lazily allocates both the map and a pane's mutex so a Driver
// built without NewDriver (e.g. a test literal) still serializes.
func (d *Driver) lockPane(paneID string) func() {
	d.paneMuGuard.Lock()
	if d.paneMu == nil {
		d.paneMu = make(map[string]*sync.Mutex)
	}
	mu := d.paneMu[paneID]
	if mu == nil {
		mu = &sync.Mutex{}
		d.paneMu[paneID] = mu
	}
	d.paneMuGuard.Unlock()
	mu.Lock()
	return mu.Unlock
}

// cmd builds an exec.Cmd for tmux with the driver's socket prefix
// applied. All Driver methods go through this helper so the socket
// scoping is enforced in exactly one place.
//
// Every tmux exec runs with the parent Claude Code session's identity and
// messaging credential removed (seatenv.InheritedSessionEnv): a tmux server
// takes the environment of the process that starts it and hands it to every
// pane, so the first command to start the server decides what every seat
// inherits (marvel#381).
func (d *Driver) cmd(args ...string) *tmuxCmd {
	ctx, cancel := context.WithTimeout(context.Background(), d.timeout())
	// -u first, on every exec: without it a client that has no UTF-8 locale
	// (a daemon under launchd, cron or ssh, where TMUX is also unset) prints
	// each tab in a -F format as an underscore, and every parse that splits
	// on a tab reads a live pane as gone (marvel#727). The flag does not touch
	// the environment, so no locale reaches the panes the way setting LC_ALL
	// would, and capture-pane text is unchanged.
	full := make([]string, 0, len(args)+3)
	full = append(full, "-u")
	if d.socket != "" {
		full = append(full, "-L", d.socket)
	}
	full = append(full, args...)
	c := exec.CommandContext(ctx, d.binary, full...)
	c.Env = dropEnv(seatenv.ScrubInheritedSessionEnv(os.Environ()), d.secretNames)
	// A killed tmux client can leave a child holding its output pipe open;
	// without a wait delay the read would outlive the kill.
	c.WaitDelay = time.Second
	tc := &tmuxCmd{Cmd: c, ctx: ctx, cancel: cancel, name: firstArg(args), bound: d.timeout(), timing: d.timing}
	if !d.ungated {
		tc.gate = d.gate
	}
	return tc
}

// sessionTarget names a session for a command whose -t is a session
// (has-session, kill-session). tmux matches a bare name against the start of
// other sessions' names, and against window names, so s reaches sab when s is
// absent and a kill-session for it kills sab. The = makes the match whole
// (marvel#737).
func sessionTarget(name string) string { return "=" + name }

// sessionScope names a session for a command whose -t is a window or pane
// (new-window, set-option, show-options, list-panes). The = is the same exact
// match; the colon says the name is a session, not a window, so a window that
// is named like the session's start cannot take it.
func sessionScope(name string) string { return "=" + name + ":" }

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// ErrClusterSuspended is what a tmux call returns while the cluster is
// suspended: the server is stopped, so a call would wait on it. It satisfies
// errors.Is for ErrTmuxTimeout as well, so every caller that treats "tmux did
// not answer" as an outage, and never as "the pane is gone", treats a suspend
// the same way and feeds nothing to health or failure counts. Its text says what
// to do and never says timeout.
var ErrClusterSuspended error = clusterSuspendedError{}

type clusterSuspendedError struct{}

func (clusterSuspendedError) Error() string { return "cluster suspended; run marvel resume" }

// Is makes the sentinel a member of the ErrTmuxTimeout family.
func (clusterSuspendedError) Is(target error) bool { return target == ErrTmuxTimeout }

// SetTiming sets where each tmux call's duration is recorded. Set it before the
// driver is shared between goroutines.
func (d *Driver) SetTiming(r *timing.Registry) { d.timing = r }

// SetSuspendGate sets the func that says whether the cluster is suspended. The
// daemon wires it once at construction.
func (d *Driver) SetSuspendGate(gate func() bool) { d.gate = gate }

// Unguarded returns a view of the driver that skips the suspend gate. It is the
// one bypass: the suspend and resume procedure and the collector's reads take it
// explicitly, because the hold is already up while they run. The view shares the
// socket and binary and nothing else, so it is for read-only calls; a source test
// lists every call site.
func (d *Driver) Unguarded() *Driver {
	return &Driver{
		binary:      d.binary,
		execTimeout: d.execTimeout,
		procs:       d.procs,
		socket:      d.socket,
		timing:      d.timing,
		ungated:     true,
	}
}

// tmuxCmd is one bounded tmux invocation. It runs through Run, Output or
// CombinedOutput like an exec.Cmd, and an invocation that outlives the
// driver's bound is killed and fails with ErrTmuxTimeout, so a caller can
// tell "tmux did not answer" from any answer tmux gave.
type tmuxCmd struct {
	*exec.Cmd
	ctx    context.Context
	cancel context.CancelFunc
	name   string
	bound  time.Duration
	// gate, when it reports suspended at run time, fails the call before a
	// process is started.
	gate func() bool
	// timing records the call's duration under the subcommand's name. Nil
	// records nothing.
	timing *timing.Registry
}

// observe records one run of the command, from start to now.
func (c *tmuxCmd) observe(start time.Time) {
	c.timing.Record(timing.TmuxSite(c.name), time.Since(start))
}

// blocked reports whether the suspend gate stops this call, and releases the
// deadline if it does.
func (c *tmuxCmd) blocked() bool {
	if c.gate != nil && c.gate() {
		c.cancel()
		return true
	}
	return false
}

// finish releases the deadline and maps a failure that came from the
// deadline to ErrTmuxTimeout, so a killed client's signal exit is never
// mistaken for tmux's own answer.
func (c *tmuxCmd) finish(err error) error {
	defer c.cancel()
	if err != nil && errors.Is(c.ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("tmux %s: %w (bound %s)", c.name, ErrTmuxTimeout, c.bound)
	}
	return err
}

// Run runs the command under the driver's bound.
func (c *tmuxCmd) Run() error {
	if c.blocked() {
		return ErrClusterSuspended
	}
	defer c.observe(time.Now())
	return c.finish(c.Cmd.Run())
}

// Output runs the command under the driver's bound and returns its stdout.
func (c *tmuxCmd) Output() ([]byte, error) {
	if c.blocked() {
		return nil, ErrClusterSuspended
	}
	defer c.observe(time.Now())
	out, err := c.Cmd.Output()
	return out, c.finish(err)
}

// CombinedOutput runs the command under the driver's bound and returns its
// stdout and stderr. After a timeout the output is whatever the killed client
// had written, so a caller checks the error before it reads the text.
func (c *tmuxCmd) CombinedOutput() ([]byte, error) {
	if c.blocked() {
		return nil, ErrClusterSuspended
	}
	defer c.observe(time.Now())
	out, err := c.Cmd.CombinedOutput()
	return out, c.finish(err)
}

// seatEnvPrefix drops the denylisted names inside the pane itself. It covers
// a tmux server started earlier by a dirty process, whose global environment
// already holds them and which the scrubbed exec in cmd cannot reach. It
// applies to the first simple command of the pane's line, which is the whole
// line for every adapter launch; `env -u` is on macOS and GNU coreutils.
var seatEnvPrefix = seatEnvPrefixFor(nil)

// seatEnvPrefixFor is the prefix with the cluster's seat_env.unset names added
// after the built-in ones.
func seatEnvPrefixFor(extra []string) string {
	var b strings.Builder
	b.WriteString("env")
	for _, n := range seatenv.InheritedSessionEnv {
		b.WriteString(" -u ")
		b.WriteString(n)
	}
	for _, n := range extra {
		b.WriteString(" -u ")
		b.WriteString(n)
	}
	b.WriteString(" ")
	return b.String()
}

// SetSeatEnv sets the cluster's seat_env for every pane NewPaneAt starts:
// directories put in front of PATH, and variable names removed.
// Set it before the driver is shared between goroutines, as SetExecTimeout.
func (d *Driver) SetSeatEnv(pathPrepend, unset []string) {
	d.pathPrepend = append([]string(nil), pathPrepend...)
	d.unset = append([]string(nil), unset...)
}

// SetSeatSecretNames names the variables that carry a seat secret: they are
// kept out of every tmux client's environment (so the server never holds them)
// and out of every pane's, until the seat that declares the need is handed its
// own. Set it before the driver is shared between goroutines.
func (d *Driver) SetSeatSecretNames(names []string) {
	d.secretNames = append([]string(nil), names...)
}

// StripServerEnv removes the seat secret names from the global environment of a
// tmux server that is already running, which may have been started by a process
// that still carried them. Only names go on the argument list. A missing server
// is not an error: there is nothing to strip.
func (d *Driver) StripServerEnv() error {
	var errs []error
	for _, n := range d.secretNames {
		out, err := d.cmd("set-environment", "-g", "-u", n).CombinedOutput()
		if err != nil && classifyAbsence(string(out)) == absenceNone {
			errs = append(errs, fmt.Errorf("strip %s from the tmux server environment: %s: %w", n, strings.TrimSpace(string(out)), err))
		}
	}
	return errors.Join(errs...)
}

// SetExecTimeout sets the bound on one tmux invocation. Zero restores
// DefaultExecTimeout. Set it before the driver is shared between goroutines.
func (d *Driver) SetExecTimeout(t time.Duration) { d.execTimeout = t }

func (d *Driver) timeout() time.Duration {
	if d.execTimeout > 0 {
		return d.execTimeout
	}
	return DefaultExecTimeout
}

// Socket returns the tmux socket name the driver is scoped to. Used by
// test teardown to kill the right server. A driver built by NewDriver
// always has one; only a hand-built Driver literal can report empty,
// which still means the shared default server. A nil Driver reports empty,
// so a caller that may hold none needs no nil check of its own.
func (d *Driver) Socket() string {
	if d == nil {
		return ""
	}
	return d.socket
}

// HasSession checks if a tmux session exists. It reports false when tmux did
// not answer in time, which is not the same as the session being absent, so
// code that acts on absence uses sessionExists and reads the error.
func (d *Driver) HasSession(name string) bool {
	ok, _ := d.sessionExists(name)
	return ok
}

// sessionExists reports whether tmux has the session. Only two answers say
// no: tmux's "can't find session", and an absent server by serverAbsent's
// rule. A tmux that does not answer in time, or answers anything else, is an
// error, so a caller that creates on absence never starts a second server
// beside one it cannot reach.
func (d *Driver) sessionExists(name string) (bool, error) {
	return d.sessionExistsUntil(name, time.Time{})
}

// sessionExistsUntil is sessionExists waiting no longer than until (the zero
// time means startupBound).
func (d *Driver) sessionExistsUntil(name string, until time.Time) (bool, error) {
	_, text, absent, err := d.whileStarting(until, func() ([]byte, string, error) {
		out, err := d.cmd("has-session", "-t", sessionTarget(name)).CombinedOutput()
		return out, string(out), err
	})
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrTmuxTimeout) {
		return false, err
	}
	// "no current target" is what tmux 3.4 has-session prints, from a live
	// server, for a session that is not there. Measured under parallel load.
	if strings.Contains(text, "can't find session") || strings.Contains(text, "no current target") || absent {
		return false, nil
	}
	return false, fmt.Errorf("has-session %s: %s: %w", name, strings.TrimSpace(text), err)
}

// SessionAttached reports whether a tmux client is attached to the session.
func (d *Driver) SessionAttached(name string) (bool, error) {
	out, err := d.cmd("list-clients", "-t", sessionTarget(name), "-F", "#{client_name}").CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("list-clients %s: %s: %w", name, strings.TrimSpace(string(out)), err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// ListSessions returns the names of every tmux session on the server.
// If no tmux server is running, returns an empty slice and no error —
// that's the same "no sessions" condition as a freshly started daemon.
func (d *Driver) ListSessions() ([]string, error) {
	out, _, absent, err := d.whileStarting(time.Time{}, func() ([]byte, string, error) {
		out, err := d.cmd("list-sessions", "-F", "#S").Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out, string(ee.Stderr), err
		}
		return out, "", err
	})
	if err != nil {
		// Treat "there is no live tmux server" as zero sessions, not
		// an error. tmux reports this two different ways depending on
		// whether a server was ever started at this socket:
		//   - "no server running on <path>" (server existed, then exited)
		//   - "error connecting to <path> (No such file or directory)"
		//     (server never started — socket file absent)
		// Both mean the same thing to us, when no server process for the
		// socket is alive; see serverAbsent.
		if absent {
			return nil, nil
		}
		return nil, fmt.Errorf("list-sessions: %w", err)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

// NewSession creates a new tmux session in detached mode.
func (d *Driver) NewSession(name string) error {
	// A tmux 3.4 client can reach a server that is shutting down (the
	// previous owner of the socket name) and get "server exited unexpectedly"
	// from the create itself. The whole body runs again, check first, so a
	// server that has since become an outage refuses instead of getting a
	// second create; a bare retry of new-session beside a frozen live server
	// would start a second server. Every pass shares one startupBound: the
	// check of a later pass waits only for what is left of it.
	deadline := time.Now().Add(startupBound)
	wait := 10 * time.Millisecond
	for {
		exists, err := d.sessionExistsUntil(name, deadline)
		if err != nil {
			return fmt.Errorf("new-session %s: %w", name, err)
		}
		if exists {
			break
		}
		out, err := d.cmd("new-session", "-d", "-s", name).CombinedOutput()
		if err == nil {
			break
		}
		text := string(out)
		// A concurrent NewSession for the same name can create it between
		// the check above and this call; the session exists, which is what
		// the caller asked for.
		if strings.Contains(text, "duplicate session") {
			break
		}
		if errors.Is(err, ErrTmuxTimeout) || classifyAbsence(text) == absenceNone || time.Until(deadline) <= 0 {
			return fmt.Errorf("new-session %s: %s: %w", name, text, err)
		}
		time.Sleep(min(wait, time.Until(deadline)))
		wait = min(wait*2, 100*time.Millisecond)
	}
	// The options below run on every path, the exists and duplicate ones
	// included: the creator may not have set them yet when this call
	// returns, and a pane created before remain-on-exit is on loses an
	// instant-exit status. Both are idempotent.
	// Raise the session's history-limit above tmux's 2000-line default so
	// capture-pane scrapes and the adopt-path pipe-pane see full scrollback
	// (finding-005). This is a session-scoped set-option (-t <session>,
	// never -g), so marvel does not touch the user's global tmux config.
	// New windows marvel opens here inherit the limit at creation; NewPane
	// always uses new-window, so every marvel-created agent pane gets it.
	// Best-effort, matching the driver's other set-option calls: a session
	// that missed the raise still runs, it just scrapes less scrollback.
	_ = d.cmd("set-option", "-t", sessionScope(name), "history-limit", strconv.Itoa(DefaultHistoryLimit)).Run()
	d.ensureRemainOnExit()
	return nil
}

// ensureRemainOnExit sets remain-on-exit on as the server-global window
// default. It is the only global option marvel sets, and it is safe
// because the driver always talks to marvel's own tmux server
// (NewDriver), never the operator's.
//
// Why global rather than per window: a window option can only be set
// after new-window returns, and a harness that exits before that
// set-option lands has already vanished, taking its exit status with it
// (probe-headless-terminal-state, consequence 4; measured on every tmux
// from 3.0a to 3.7b). The global default is in force at creation, so an
// instant exit is still caught. NewPane then turns the option back OFF
// per window for interactive roles, which keeps today's behaviour for
// them: their pane vanishes on exit and ReapDead sees it gone.
//
// Idempotent and best-effort, matching the driver's other set-option
// calls. Called from NewSession so a daemon adopting a server started
// by an older build also raises the default.
func (d *Driver) ensureRemainOnExit() {
	_ = d.cmd("set-option", "-g", "remain-on-exit", "on").Run()
}

// PaneInfo holds information about a tmux pane.
type PaneInfo struct {
	ID      string
	PID     string
	Command string
	Title   string

	// Created reports whether marvel made this pane, read back from the
	// PaneMarker option marvel sets at creation. It is the fence around
	// every destructive path: marvel must never destroy a pane it did not
	// create.
	//
	// tmux itself creates one pane per session (the base shell from
	// new-session), and an operator can open more by hand. Neither is a
	// marvel session, so neither is in the store, so before this field
	// existed both were reported as unrecorded and both were destroyed by
	// reap --confirm and daemon --reclaim. A healthy single daemon on its
	// own fleet reported one candidate that was its own session's base
	// pane. See ArcavenAE/marvel#129 and finding-012's correction.
	//
	// False for panes made by builds older than this field. That is the
	// safe direction: an untagged pane is left alone rather than
	// destroyed.
	Created bool

	// Stamp is the PaneSessionMarker read-back: the key of the session the
	// pane was made for. Empty for a pane made without one, which includes
	// every pane made by builds older than this field.
	Stamp string
	// Launch and Home are the PaneLaunchMarker and PaneHomeMarker read-backs.
	Launch string
	Home   string
	// Dead reports a pane tmux kept after its command ended.
	Dead bool
	// Window is the name of the pane's window when it is all hex digits: a
	// window is named for its launch until its pane is marked.
	Window string
}

// NewPane creates a new window in the given session running the specified command.
// Each agent gets its own window to avoid tmux "no space for new pane" errors.
// envs sets environment variables. Returns the pane ID (e.g., "%5").
//
// keepOnExit selects what happens to the window when its command exits.
// True leaves the window in place as a dead pane carrying pane_dead_status
// (the exit code) and pane_dead_signal, which is how ReapDead tells a
// completed headless run from a crash (ADR-010, aae-orc-bxeh). False is
// the interactive contract: the window closes on exit and the pane simply
// vanishes. The server-global default is on (see ensureRemainOnExit) so
// the keep case has no race; the off case is applied per window after
// creation, and a pane that exits inside that gap merely persists dead
// until ReapDead kills it.
func (d *Driver) NewPane(session, command, title string, envs map[string]string, keepOnExit bool) (string, error) {
	return d.NewPaneAt(session, command, title, "", envs, keepOnExit)
}

// DefaultEarlyExitWindow is how long an interactive window keeps a dead pane
// after spawn. A seat that dies inside it leaves its exit status and last
// output for the reap pass to record; one that dies later closes with its
// window, as interactive windows always did.
const DefaultEarlyExitWindow = 30 * time.Second

// secretValueKeys are the environment names whose value is a secret. Their
// *_FILE companions carry only a path and are allowed.
var secretValueKeys = []string{seatenv.HeartbeatTokenEnv, "DIRECTOR_NATS_PASS"}

// NewPaneAt is NewPane with a start directory (new-window -c). An empty dir
// starts the pane where the tmux server is, as NewPane always did.
func (d *Driver) NewPaneAt(session, command, title, dir string, envs map[string]string, keepOnExit bool) (string, error) {
	return d.NewPaneStamped(session, command, title, dir, "", "", "", envs, keepOnExit)
}

// NewPaneStamped is NewPaneAt for a pane made for the session with this key,
// launch id and harness home. The window is named for the launch by the call
// that makes it, so a daemon that stops right after it leaves a pane a restart
// can still match to its row. The marks are then set on that pane by its id, and
// no other pane ever gets them; the window takes its title once they are set.
func (d *Driver) NewPaneStamped(session, command, title, dir, key, launch, home string, envs map[string]string, keepOnExit bool) (string, error) {
	// Every -e below is an argument of the tmux process, readable by any
	// account on the host from the process table. The heartbeat token and the
	// bus password travel by file (aae-orc-xs6om), so a caller that hands
	// either over by value is refused at the last place it could be stopped.
	// The error names the key, never the value.
	for _, k := range secretValueKeys {
		if _, ok := envs[k]; ok {
			return "", fmt.Errorf("new-pane in %s: %s carries a secret and may not ride the tmux command line; hand it over as a file (%s_FILE)", session, k, k)
		}
	}
	args := []string{
		"new-window", "-t", sessionScope(session),
		"-d",
		"-P", "-F", "#{pane_id}",
	}
	name := title
	if launch != "" {
		name = launch
	}
	if name != "" {
		args = append(args, "-n", name)
	}
	if dir != "" {
		args = append(args, "-c", dir)
	}
	for k, v := range envs {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, v))
	}
	// seat_env.path_prepend: in front of the daemon's own PATH, which is the
	// one the tmux server started with. A role that sets PATH keeps it.
	if _, own := envs["PATH"]; !own && len(d.pathPrepend) > 0 {
		dirs := append([]string(nil), d.pathPrepend...)
		if p := os.Getenv("PATH"); p != "" {
			dirs = append(dirs, p)
		}
		args = append(args, "-e", "PATH="+strings.Join(dirs, ":"))
	}
	prefix := seatEnvPrefix
	if len(d.unset) > 0 || len(d.secretNames) > 0 {
		prefix = seatEnvPrefixFor(append(append([]string(nil), d.unset...), d.secretNames...))
	}
	// The seat home is on the built-in list. The one this launch sets above
	// stays; a seat_env.unset of the name still applies.
	if _, own := envs[seatenv.SeatHome]; own {
		prefix = strings.Replace(prefix, " -u "+seatenv.SeatHome+" ", " ", 1)
	}
	args = append(args, prefix+command)

	out, err := d.cmd(args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("new-pane in %s: %s: %w", session, string(out), err)
	}
	paneID := strings.TrimSpace(string(out))

	// Set pane title for identification.
	if title != "" {
		_ = d.cmd("select-pane", "-t", paneID, "-T", title).Run()
	}

	if !keepOnExit {
		// Interactive contract: the window closes when the command exits
		// (no orphaned dead panes), once the seat has run past the early-exit
		// window. Inside it the window keeps the global default, so a seat
		// that dies at once leaves its exit status and last output for
		// ReapDead to record (aae-orc-2t0sg, I-1074). Headless windows keep
		// the global default throughout so their exit status survives.
		//
		// The switch runs inside the tmux server, as a delayed run-shell job,
		// not as a timer in this process. It then belongs to the server that
		// owns the pane: a server that ends takes the job with it, so a later
		// server on the same socket, whose panes are numbered from %0 again,
		// is never reached by it. A daemon that restarts inside the window
		// does not lose it either; the job fires on time without the daemon.
		_ = d.cmd("run-shell", "-b", d.earlyExitSwitchScript(paneID)).Run()
	}

	// Mark the pane as marvel's, by its id. Every destructive path checks this,
	// so a pane marvel did not create is never a candidate. The mark lives in
	// tmux rather than in marvel's store on purpose: it has to survive a daemon
	// restart, and tmux is the thing that outlives the daemon.
	if key == "" {
		_ = d.cmd("set-option", "-p", "-t", paneID, PaneMarker, paneMarkerValue).Run()
	} else if merr := d.MarkPane(paneID, key, launch, home, title); merr != nil {
		log.Printf("new-pane in %s: %v", session, merr)
	}

	return paneID, nil
}

// MarkPane sets marvel's marks on the pane and, once they are set, gives its
// window the title. One tmux call, which stops at the first command that fails,
// so a window keeps its launch name while its pane lacks a mark.
func (d *Driver) MarkPane(paneID, key, launch, home, title string) error {
	args := []string{
		"set-option", "-p", "-t", paneID, PaneMarker, paneMarkerValue,
		";", "set-option", "-p", "-t", paneID, PaneSessionMarker, key,
		";", "set-option", "-p", "-t", paneID, PaneLaunchMarker, launch,
	}
	if home != "" {
		args = append(args, ";", "set-option", "-p", "-t", paneID, PaneHomeMarker, home)
	}
	if title != "" {
		args = append(args, ";", "rename-window", "-t", paneID, title)
	}
	if out, err := d.cmd(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("mark pane %s: %s: %w", paneID, strings.TrimSpace(string(out)), err)
	}
	return nil
}

// earlyExitSwitchScript is the shell command a delayed run-shell job runs to
// turn remain-on-exit off for one pane once the early-exit window has passed.
// tmux hands a job the TMUX variable of its own server, so the inner calls need
// no socket name. Output and the exit status are dropped: a pane that has
// already closed makes set-option fail, which is the expected end of a seat
// that outlived the window, and a failing job would otherwise print its status
// into a pane.
//
// tmux expands formats in a run-shell command before the shell sees it: #{pid}
// is the pid of the server that queued the job, and ##{pid} reaches the shell
// as the text #{pid}, which display-message then expands in whichever server
// answers. The two agree only when the server is still the one that queued the
// job. A server that ended without cleaning up (kill -9, a crash) leaves the job
// running, and the socket path it holds is then answered by the next server,
// whose pane with the same id the job would otherwise switch. Every # in the
// binary path or the pane id is doubled so it survives the expansion.
func (d *Driver) earlyExitSwitchScript(paneID string) string {
	bin, pane := formatLiteral(shellWord(d.binary)), formatLiteral(shellWord(paneID))
	return fmt.Sprintf("sleep %.3f; [ \"$(%s display-message -p '##{pid}')\" = '#{pid}' ] && %s set-option -t %s remain-on-exit off >/dev/null 2>&1; true",
		d.earlyWindow().Seconds(), bin, bin, pane)
}

// formatLiteral doubles every # so tmux's format expansion leaves the text as it
// is.
func formatLiteral(s string) string { return strings.ReplaceAll(s, "#", "##") }

// shellWord single-quotes one argument of a shell command line.
func shellWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// earlyWindow is the early-exit window in force.
func (d *Driver) earlyWindow() time.Duration {
	if d.earlyExitWindow > 0 {
		return d.earlyExitWindow
	}
	return DefaultEarlyExitWindow
}

// HasPane checks if a tmux pane still exists.
//
// display-message -t <paneID> -p <fmt> exits 0 even when the target
// pane is gone, so it can't be used to test pane liveness. list-panes
// validates the target against the live pane list and exits 1 for
// unknown IDs. See ArcavenAE/marvel#10 — before this change ReapDead
// never saw dead panes and sessions stayed 'running/unknown' forever.
//
// Since remain-on-exit is the server default, a pane whose command has
// exited can still be listed. Such a pane has no live process, so HasPane
// reports it as absent: the question every caller asks is "is something
// running here", not "does tmux still hold a window". PaneStatus is the
// read that distinguishes the two.
func (d *Driver) HasPane(paneID string) bool {
	st, err := d.PaneStatus(paneID)
	return err == nil && st.Exists && !st.Dead
}

// PaneStatus is what tmux reports about a pane's process.
//
// ExitStatus is the exit code as tmux formats pane_dead_status: a decimal
// string when the process exited, and EMPTY when it died by signal OR
// when tmux lost the status. The two are indistinguishable below tmux
// 3.5 (measured 2026-09-12: on 3.0a through 3.4 a finished pane's status
// is lost for good in 10 to 30 percent of trials; 0 of 50 lost on 3.5a
// and 3.7b), so callers must treat empty as UNKNOWN, never as a signal
// verdict on its own. Signal is pane_dead_signal, which is absent before
// 3.5, a number on 3.5a and a name on 3.7; informational only.
type PaneStatus struct {
	// Exists is false when tmux no longer lists the pane at all: the
	// window closed on exit (interactive contract), was killed, or the
	// server is gone.
	Exists bool
	// Dead is pane_dead: the window is still listed but its process has
	// exited (remain-on-exit kept it).
	Dead bool
	// ExitStatus is pane_dead_status; see the type comment.
	ExitStatus string
	// Signal is pane_dead_signal; informational only.
	Signal string
	// Created is the PaneMarker read-back: marvel made this pane. Kept
	// here so the reap path can kill a dead pane without a second query
	// and without touching a pane it did not create (finding-014).
	Created bool
}

// PaneStatus reads liveness and exit status for one pane in a single
// list-panes call. A pane tmux does not know returns Exists=false and no
// error; other failures (no server, malformed reply) return an error.
func (d *Driver) PaneStatus(paneID string) (PaneStatus, error) {
	out, err := d.cmd("list-panes", "-t", paneID,
		"-F", "#{pane_dead}\t#{pane_dead_status}\t#{pane_dead_signal}\t#{"+PaneMarker+"}").CombinedOutput()
	if err != nil {
		if errors.Is(err, ErrTmuxTimeout) {
			return PaneStatus{}, fmt.Errorf("pane-status %s: %w", paneID, err)
		}
		text := string(out)
		// list-panes validates the target and exits 1 for an unknown id;
		// that is the "gone" answer, not a failure. Anything else (no
		// server, bad socket) is reported so a caller does not read an
		// outage as a fleet of vanished panes.
		if paneGoneText(text) || d.serverAbsent(text) {
			return PaneStatus{}, nil
		}
		return PaneStatus{}, fmt.Errorf("pane-status %s: %s: %w", paneID, text, err)
	}
	first := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	parts := strings.Split(first, "\t")
	if len(parts) < 4 {
		return PaneStatus{}, fmt.Errorf("pane-status %s: unparseable %q", paneID, first)
	}
	return PaneStatus{
		Exists:     true,
		Dead:       parts[0] == "1",
		ExitStatus: parts[1],
		Signal:     parts[2],
		Created:    parts[3] == paneMarkerValue,
	}, nil
}

// PaneStatuses reads liveness and exit status for every pane on this driver's
// server in a single `list-panes -a` call, keyed by pane id (marvel#1214).
// PaneStatus does the same for one pane, and a caller that asks about every
// pane each pass paid one tmux client per pane for it.
//
// A pane absent from the map is not proof it is gone: a caller about to act on
// an absence confirms it with PaneStatus first. The error rules are
// PaneStatus's: a timeout is an error, and so is any failure that is not the
// server's absence; with no server for this socket alive the answer is an empty
// map and no error, since a server that is gone runs no panes. The listing is
// of the server this driver's socket names, so a pane on another server never
// appears.
func (d *Driver) PaneStatuses() (map[string]PaneStatus, error) {
	out, err := d.cmd("list-panes", "-a",
		"-F", "#{pane_id}\t#{pane_dead}\t#{pane_dead_status}\t#{pane_dead_signal}\t#{"+PaneMarker+"}").CombinedOutput()
	if err != nil {
		if errors.Is(err, ErrTmuxTimeout) {
			return nil, fmt.Errorf("pane-statuses: %w", err)
		}
		text := string(out)
		if d.serverAbsent(text) {
			return map[string]PaneStatus{}, nil
		}
		return nil, fmt.Errorf("pane-statuses: %s: %w", text, err)
	}
	statuses := map[string]PaneStatus{}
	// Split on newlines only: TrimSpace would also strip the tabs that end a
	// last line whose marker column is empty, a pane marvel did not create.
	for _, line := range strings.Split(strings.TrimRight(string(out), "\r\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 5 {
			return nil, fmt.Errorf("pane-statuses: unparseable %q", line)
		}
		statuses[parts[0]] = PaneStatus{
			Exists:     true,
			Dead:       parts[1] == "1",
			ExitStatus: parts[2],
			Signal:     parts[3],
			Created:    parts[4] == paneMarkerValue,
		}
	}
	return statuses, nil
}

// PanePID returns the pid of the process tmux started in the pane. That
// process is a shell, not the runtime binary: tmux execs the command
// line through one. Callers measuring resource use must walk the
// subtree.
//
// list-panes rather than display-message, for the reason in HasPane:
// display-message exits 0 for a pane that is already gone and prints an
// empty line, which would be indistinguishable from a live pane whose
// pid we failed to read.
func (d *Driver) PanePID(paneID string) (int, error) {
	out, err := d.cmd("list-panes", "-t", paneID, "-F", "#{pane_pid}").CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("pane-pid %s: %s: %w", paneID, string(out), err)
	}
	// A pane id resolves to exactly one pane, but take the first line
	// defensively so an unexpected multi-line reply cannot fail parsing.
	first := strings.TrimSpace(strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0])
	pid, cerr := strconv.Atoi(first)
	if cerr != nil {
		return 0, fmt.Errorf("pane-pid %s: unparseable %q: %w", paneID, first, cerr)
	}
	return pid, nil
}

// KillPane destroys a specific pane.
func (d *Driver) KillPane(paneID string) error {
	if out, err := d.cmd("kill-pane", "-t", paneID).CombinedOutput(); err != nil {
		if errors.Is(err, ErrTmuxTimeout) {
			return fmt.Errorf("kill-pane %s: %w", paneID, err)
		}
		if paneGoneText(string(out)) || d.serverAbsent(string(out)) {
			return fmt.Errorf("kill-pane %s: %s: %w", paneID, strings.TrimSpace(string(out)), ErrPaneGone)
		}
		return fmt.Errorf("kill-pane %s: %s: %w", paneID, string(out), err)
	}
	return nil
}

// ErrPaneGone reports a kill aimed at a pane tmux no longer has. The
// process is not running under this server, so a caller retiring the pane
// can treat it as done; any other kill error means the pane may still be
// there (marvel#364).
var ErrPaneGone = errors.New("pane already gone")

// paneGoneText is tmux's wording for an unknown target, the same set
// PaneStatus reads as "gone".
func paneGoneText(text string) bool {
	return strings.Contains(text, "can't find pane") || strings.Contains(text, "can't find window") ||
		strings.Contains(text, "can't find session")
}

// KillSession destroys an entire tmux session.
func (d *Driver) KillSession(name string) error {
	exists, err := d.sessionExists(name)
	if err != nil {
		return fmt.Errorf("kill-session %s: %w", name, err)
	}
	if !exists {
		return nil
	}
	if out, err := d.cmd("kill-session", "-t", sessionTarget(name)).CombinedOutput(); err != nil {
		return fmt.Errorf("kill-session %s: %s: %w", name, string(out), err)
	}
	return nil
}

// KillServer shuts down the tmux server this driver is scoped to.
// Used by test teardown to drop a per-package tmux server at the end of
// the package's tests; safe to call when no server is running (returns
// nil). Production code should not call this — it tears down every
// tmux workload on the server.
func (d *Driver) KillServer() error {
	if out, err := d.cmd("kill-server").CombinedOutput(); err != nil {
		// kill-server exits non-zero when no server is running.
		if strings.Contains(string(out), "no server running") {
			return nil
		}
		return fmt.Errorf("kill-server: %s: %w", string(out), err)
	}
	return nil
}

// injectBufferPrefix names the tmux paste buffers SendKeys creates. Each call
// adds a unique suffix and deletes its buffer, so no two injects share one.
const injectBufferPrefix = "marvel-inject-"

// injectSeq and injectNonce make a paste-buffer name unique per call: the
// counter within this daemon, the random part across daemons on one tmux
// server. tmux buffers are server-global, so a shared name let one seat's
// text reach another seat when two injects ran at once (the panel's check in
// docs/design/inject-submit-bracketed-paste.md). A PID-derived name has the
// same fault inside one daemon.
var (
	injectSeq   atomic.Uint64
	injectNonce = newInjectNonce()
)

func newInjectNonce() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		// The counter alone still separates calls within this daemon.
		return strconv.Itoa(os.Getpid())
	}
	return hex.EncodeToString(b)
}

func nextInjectBuffer() string {
	return fmt.Sprintf("%s%s-%d", injectBufferPrefix, injectNonce, injectSeq.Add(1))
}

// SendKeys sends keystrokes to a tmux pane. If literal is false, text is a key
// name (Enter, C-c) and goes out as send-keys. If literal is true, text is
// delivered as a bracketed paste. If enter is true, a separate Enter keypress
// follows.
//
// Literal text is a paste, not typed keys (aae-orc-jzmvo, design
// docs/design/inject-submit-bracketed-paste.md, option A). Claude Code treats
// a read of about 80 bytes or more as a paste and reads a \r inside a paste as
// a newline, so an unbracketed text-plus-Enter staged in the composer instead
// of submitting, the next Enter was swallowed, and later injects stacked into
// one turn. send-keys -l never adds the paste markers; paste-buffer -p does,
// when the application has turned bracketed paste on (mode 2004, which every
// installed harness does at its first screen). The end marker tells the
// harness where the paste stops, so the Enter after it is a keypress however
// the bytes are split into reads. On a pane without mode 2004, paste-buffer -p
// -r sends the same bytes send-keys -l did, LF included, so nothing regresses
// there. Empty literal text sends only the Enter.
//
// The text reaches tmux on stdin through load-buffer, never on argv, into a
// buffer named uniquely for this call; paste-buffer -d deletes it. The paste
// and its Enter go out as ONE tmux invocation joined by the command
// separator, the interleave guard from aae-orc-sa2yt, and the per-pane lock
// orders whole calls (TestSendKeysConcurrentInjectNoInterleave). Unique names
// are what keep concurrent injects to different panes apart
// (TestSendKeysConcurrentPanesNoCrossDelivery).
func (d *Driver) SendKeys(paneID, text string, literal, enter bool) error {
	unlock := d.lockPane(paneID)
	defer unlock()

	// Empty literal text is the submit form (`inject <session> '' --enter`).
	// There is nothing to paste, and an empty load-buffer creates no buffer,
	// so a paste would fail and tmux would drop the Enter queued after it.
	if literal && text == "" {
		if !enter {
			return nil
		}
		if out, err := d.cmd("send-keys", "-t", paneID, "Enter").CombinedOutput(); err != nil {
			return fmt.Errorf("send-keys %s: %s: %w", paneID, string(out), err)
		}
		return nil
	}
	if !literal {
		args := []string{"send-keys", "-t", paneID, text}
		if enter {
			args = append(args, ";", "send-keys", "-t", paneID, "Enter")
		}
		if out, err := d.cmd(args...).CombinedOutput(); err != nil {
			return fmt.Errorf("send-keys %s: %s: %w", paneID, string(out), err)
		}
		return nil
	}

	buf := nextInjectBuffer()
	load := d.cmd("load-buffer", "-b", buf, "-")
	load.Stdin = strings.NewReader(text)
	if out, err := load.CombinedOutput(); err != nil {
		return fmt.Errorf("load-buffer for %s: %s: %w", paneID, string(out), err)
	}
	// -r keeps LF as LF. Without it paste-buffer rewrites each LF to CR, which
	// on a pane without bracketed paste is a submit per line.
	args := []string{"paste-buffer", "-p", "-r", "-d", "-b", buf, "-t", paneID}
	if enter {
		// A bare ";" argument is tmux's command separator, so the Enter is a
		// second command and stays a distinct interpreted keypress.
		args = append(args, ";", "send-keys", "-t", paneID, "Enter")
	}
	if out, err := d.cmd(args...).CombinedOutput(); err != nil {
		// A failed paste leaves the buffer; remove it so no text lingers in
		// the server's buffer list. Best effort: the paste error is the one
		// that matters.
		_ = d.cmd("delete-buffer", "-b", buf).Run()
		return fmt.Errorf("paste-buffer %s: %s: %w", paneID, string(out), err)
	}
	return nil
}

// CapturePane captures the visible content of a tmux pane and returns it as a
// string. Captures the entire visible area including trailing whitespace lines.
func (d *Driver) CapturePane(paneID string) (string, error) {
	out, err := d.cmd("capture-pane", "-t", paneID, "-p").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane %s: %s: %w", paneID, string(out), err)
	}
	return string(out), nil
}

// CapturePaneJoined is CapturePane with wrapped lines joined (capture-pane -J),
// so a phrase the terminal wrapped at the pane's edge reads as one line.
func (d *Driver) CapturePaneJoined(paneID string) (string, error) {
	out, err := d.cmd("capture-pane", "-t", paneID, "-p", "-J").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane %s: %s: %w", paneID, strings.TrimSpace(string(out)), err)
	}
	return string(out), nil
}

// CapturePaneRangeJoined is CapturePaneRange with wrapped lines joined
// (capture-pane -J), for a reader that scrubs or matches a line as a whole: a
// value the terminal wrapped at the pane's edge is one line, not several.
func (d *Driver) CapturePaneRangeJoined(paneID string, start, end int) (string, error) {
	out, err := d.cmd("capture-pane", "-t", paneID, "-p", "-J",
		"-S", fmt.Sprintf("%d", start),
		"-E", fmt.Sprintf("%d", end)).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane %s [%d:%d]: %s: %w", paneID, start, end, strings.TrimSpace(string(out)), err)
	}
	return string(out), nil
}

// CapturePaneEscapes is CapturePane with the terminal's escape sequences kept
// (capture-pane -e), for a reader that tells text apart by its attributes.
func (d *Driver) CapturePaneEscapes(paneID string) (string, error) {
	out, err := d.cmd("capture-pane", "-t", paneID, "-p", "-e").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane %s: %s: %w", paneID, string(out), err)
	}
	return string(out), nil
}

// Repaint asks the program in a pane to redraw itself without sending it any
// input. The harnesses repaint on a change of terminal SIZE, not on a bare
// SIGWINCH (measured on claude and opencode), so it widens the pane's own tty
// by one column, holds for `hold`, and puts the size back. The kernel signals
// the tty's foreground group on each change, so no pid or process group is
// looked up and nothing is signalled by id. Nothing in tmux changes: no
// window option, no resize-window, so an attached client still resizes the pane
// afterwards and the other panes of the window do not move.
//
// The restore is compare-and-restore: if the size is no longer the one the
// nudge set (a client resized, tmux re-asserted it) it is left alone and the
// result says so. The restore runs on every path out, including an error.
//
// The result's Target is the command name of the tty's foreground process
// group, so a caller can tell a harness from a shell. It is read for display
// only. A nil error means the size was nudged, not that the program redrew.
//
// Repaints of one pane run one at a time (a per-pane lock held across widen,
// hold and restore), so overlapping callers cannot leave the pane wide. The
// pane is read once to choose the terminal and again, by pane id, after that
// terminal is opened and before the first size is written; a pane that has
// exited, or whose terminal path changed, is refused.
//
// A resize by someone else during the hold to exactly one column wider than the
// original cannot be told from the nudge, so it is taken for it and the restore
// overwrites it; any other size is left alone.
//
// Between the widening and the restore the program draws one column too many
// into the pane, a frame nobody should read. A caller captures only after
// Repaint returns and after its own settle for the restore's redraw, never
// between the steps; hold covers the first redraw and the caller's settle the
// second.
func (d *Driver) Repaint(paneID string, hold time.Duration) (RepaintResult, error) {
	mu, _ := d.repaintMu.LoadOrStore(paneID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	out, err := d.cmd("display-message", "-p", "-t", paneID, "#{pane_dead} #{pane_tty}").CombinedOutput()
	if err != nil {
		return RepaintResult{}, fmt.Errorf("pane %s: %s: %w", paneID, strings.TrimSpace(string(out)), err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 1 {
		return RepaintResult{}, fmt.Errorf("pane %s: unreadable pane state %q", paneID, strings.TrimSpace(string(out)))
	}
	paneTTY := ""
	if len(fields) >= 2 {
		paneTTY = fields[1]
	}
	// A pane kept after its program exited keeps its old tty path, and a pty
	// number can be handed to another pane: refuse before the path is opened.
	if err := validateRepaintPane(fields[0] == "1", paneTTY); err != nil {
		return RepaintResult{}, fmt.Errorf("pane %s: %w", paneID, err)
	}
	res := RepaintResult{Target: foregroundCommand(paneTTY)}
	res.RestoreSkipped, err = nudgeWinsize(paneTTY, hold, func() error { return d.paneStillAt(paneID, paneTTY) }, nil)
	if err != nil {
		return res, fmt.Errorf("pane %s: %w", paneID, err)
	}
	return res, nil
}

// RepaintResult is what a repaint did.
type RepaintResult struct {
	// Target is the command name of the tty's foreground process group, empty
	// when it could not be read.
	Target string
	// RestoreSkipped is true when the size had changed during the hold, so the
	// original size was not written back over it.
	RestoreSkipped bool
}

// validateRepaintPane refuses a pane that cannot be repainted: one whose program
// has exited, or that reports no terminal.
func validateRepaintPane(dead bool, paneTTY string) error {
	if dead {
		return errors.New("the pane has exited; there is no program to repaint")
	}
	if paneTTY == "" {
		return errors.New("the pane reports no terminal")
	}
	return nil
}

// winsize mirrors struct winsize.
type winsize struct{ Rows, Cols, X, Y uint16 }

func ioctl(fd, req uintptr, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

func getWinsize(f *os.File) (winsize, error) {
	var ws winsize
	return ws, ioctl(f.Fd(), syscall.TIOCGWINSZ, unsafe.Pointer(&ws))
}

func setWinsize(f *os.File, ws winsize) error {
	return ioctl(f.Fd(), syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

func openTTY(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
}

func ttyWinsize(path string) (winsize, error) {
	f, err := openTTY(path)
	if err != nil {
		return winsize{}, err
	}
	defer func() { _ = f.Close() }()
	return getWinsize(f)
}

func setTTYWinsize(path string, ws winsize) error {
	f, err := openTTY(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return setWinsize(f, ws)
}

// nudgeWinsize widens the terminal at path by one column, runs between (if any)
// and holds for hold, then restores the original size, but only if the size is
// still the one it set. skipped reports that it was not and the restore was
// left undone on purpose. The restore runs however the hold ends, so a failed
// step cannot leave the pane one column wide; if the restore itself fails, the
// error says how wide the pane was left.
func nudgeWinsize(path string, hold time.Duration, revalidate, between func() error) (skipped bool, err error) {
	f, err := openTTY(path)
	if err != nil {
		return false, fmt.Errorf("open the pane's terminal: %w", err)
	}
	defer func() { _ = f.Close() }()
	orig, err := getWinsize(f)
	if err != nil {
		return false, fmt.Errorf("read the pane's size: %w", err)
	}
	// The pane is checked again now that its terminal is open and before
	// anything is written to it: a pane that exited since it was read can have
	// its pty path handed to another pane, and writing a size to that would
	// resize someone else's terminal. Pane ids are never reused, so the check
	// is by id.
	if revalidate != nil {
		if err := revalidate(); err != nil {
			return false, err
		}
	}
	widened := orig
	if widened.Cols == math.MaxUint16 {
		widened.Cols--
	} else {
		widened.Cols++
	}
	if err := setWinsize(f, widened); err != nil {
		return false, fmt.Errorf("widen the pane: %w", err)
	}
	defer func() {
		cur, gerr := getWinsize(f)
		switch {
		case gerr != nil:
			err = errors.Join(err, fmt.Errorf("restore failed, pane left at %d columns: read size: %w", widened.Cols, gerr))
		case cur.Cols != widened.Cols || cur.Rows != widened.Rows:
			skipped = true
		default:
			if serr := setWinsize(f, orig); serr != nil {
				err = errors.Join(err, fmt.Errorf("restore failed, pane left at %d columns: %w", widened.Cols, serr))
			}
		}
	}()
	if between != nil {
		if err := between(); err != nil {
			return false, err
		}
	}
	time.Sleep(hold)
	return false, nil
}

// foregroundCommand names the program in a tty's foreground process group, for
// display only: it never decides what is signalled, because nothing is. It reads
// the kernel's process table (no ps, which a sandbox can refuse) and picks the
// terminal's foreground group by foregroundOf. Best effort; empty when unknown.
func foregroundCommand(path string) string {
	tty, err := proctable.TTYOf(path)
	if err != nil || tty == 0 {
		return ""
	}
	procs, err := proctable.List()
	if err != nil {
		return ""
	}
	if runtime.GOOS == "darwin" {
		nameByArgv0(procs, tty)
	}
	return foregroundOf(procs, tty)
}

// nameByArgv0 renames the processes of one terminal by the program name they
// were started with, as ps printed it. On darwin the kernel's own name is the
// file that was run (bash for a /bin/sh that is bash), where ps showed argv[0]
// (sh). A process whose arguments cannot be read keeps the kernel's name.
func nameByArgv0(procs []proctable.Proc, tty uint64) {
	for i := range procs {
		if procs[i].Tty != tty {
			continue
		}
		if args, err := procargs.Read(procs[i].Pid); err == nil && len(args) > 0 {
			procs[i].Comm = args[0]
		}
	}
}

// CapturePaneRange captures pane content with explicit start and end line
// numbers. Negative values reference the scrollback buffer (e.g., -100 for
// 100 lines of history). This allows capturing scrollback beyond the visible area.
func (d *Driver) CapturePaneRange(paneID string, start, end int) (string, error) {
	out, err := d.cmd("capture-pane", "-t", paneID, "-p",
		"-S", fmt.Sprintf("%d", start),
		"-E", fmt.Sprintf("%d", end)).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane %s [%d:%d]: %s: %w", paneID, start, end, string(out), err)
	}
	return string(out), nil
}

// CapturePaneRangeEscapes is CapturePaneRange with the terminal's escape
// sequences kept (capture-pane -e), for a ranged read that must tell dim text
// from typed text.
func (d *Driver) CapturePaneRangeEscapes(paneID string, start, end int) (string, error) {
	out, err := d.cmd("capture-pane", "-t", paneID, "-p", "-e",
		"-S", fmt.Sprintf("%d", start),
		"-E", fmt.Sprintf("%d", end)).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane %s [%d:%d]: %s: %w", paneID, start, end, string(out), err)
	}
	return string(out), nil
}

// PaneForeground returns the pane's current command and its width in columns
// (display-message #{pane_current_command} and #{pane_width}). The command is
// the foreground process as tmux names it; the width is recorded beside a
// capture so a sample taken at one width can be told from one taken at another.
func (d *Driver) PaneForeground(paneID string) (command string, width int, err error) {
	out, err := d.cmd("display-message", "-p", "-t", paneID, "#{pane_current_command}\t#{pane_width}").CombinedOutput()
	if err != nil {
		return "", 0, fmt.Errorf("display-message %s: %s: %w", paneID, strings.TrimSpace(string(out)), err)
	}
	parts := strings.SplitN(strings.TrimRight(string(out), "\n"), "\t", 2)
	command = parts[0]
	if len(parts) == 2 {
		if w, aerr := strconv.Atoi(strings.TrimSpace(parts[1])); aerr == nil {
			width = w
		}
	}
	return command, width, nil
}

// ShowOption returns the value of a session option (tmux show-options -v).
// Used to verify session-scoped options marvel sets at session creation,
// such as history-limit.
func (d *Driver) ShowOption(session, option string) (string, error) {
	out, err := d.cmd("show-options", "-t", sessionScope(session), "-v", option).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("show-options %s %s: %s: %w", session, option, string(out), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ListPanes lists all panes across all windows in a session. What marvel
// decides on is read apart from the free text, in fields tmux cannot fill with
// anything that breaks a row; a row that does not parse is an error.
func (d *Driver) ListPanes(session string) ([]PaneInfo, error) {
	// A window name is passed on only when it is all hex digits, as a launch
	// id is.
	out, err := d.cmd("list-panes", "-t", sessionScope(session), "-s",
		"-F", "#{pane_id}\t#{pane_pid}\t#{pane_dead}\t#{"+PaneMarker+"}\t#{"+PaneSessionMarker+"}\t#{"+PaneLaunchMarker+"}\t#{"+PaneHomeMarker+"}\t"+
			"#{?#{m/r:^[0-9a-f]+$,#{window_name}},#{window_name},}\t.").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("list-panes %s: %s: %w", session, string(out), err)
	}
	var panes []PaneInfo
	byID := make(map[string]int)
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 9 || !strings.HasPrefix(parts[0], "%") || parts[8] != "." {
			return nil, fmt.Errorf("list-panes %s: unreadable row %q", session, line)
		}
		byID[parts[0]] = len(panes)
		panes = append(panes, PaneInfo{
			ID: parts[0], PID: parts[1], Dead: parts[2] == "1",
			Created: parts[3] == paneMarkerValue,
			Stamp:   parts[4], Launch: parts[5], Home: parts[6], Window: parts[7],
		})
	}
	if len(panes) == 0 {
		return nil, nil
	}
	// The command and title are for people. A line that names no listed pane is
	// part of some other pane's title, and is skipped.
	out, err = d.cmd("list-panes", "-t", sessionScope(session), "-s",
		"-F", "#{pane_id}\t#{pane_current_command}\t#{pane_title}").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("list-panes %s: %s: %w", session, string(out), err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if i, ok := byID[parts[0]]; ok && len(parts) == 3 {
			panes[i].Command, panes[i].Title = parts[1], parts[2]
		}
	}
	return panes, nil
}

// paneStillAt re-reads a pane's state and reports whether it is alive and still
// on the terminal path it was read with.
func (d *Driver) paneStillAt(paneID, ttyPath string) error {
	out, err := d.cmd("display-message", "-p", "-t", paneID, "#{pane_dead} #{pane_tty}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("pane %s: %s: %w", paneID, strings.TrimSpace(string(out)), err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 1 {
		return fmt.Errorf("pane %s: unreadable pane state %q", paneID, strings.TrimSpace(string(out)))
	}
	now := ""
	if len(fields) >= 2 {
		now = fields[1]
	}
	if err := validateRepaintPane(fields[0] == "1", now); err != nil {
		return err
	}
	if now != ttyPath {
		return fmt.Errorf("the pane's terminal changed from %s to %s", ttyPath, now)
	}
	return nil
}

// ServerPID returns the pid of the tmux server this driver talks to. It asks
// the server, so it fails when the server is stopped or absent: a suspend
// reads it while the server still answers.
func (d *Driver) ServerPID() (int, error) {
	out, err := d.cmd("display-message", "-p", "#{pid}").Output()
	if err != nil {
		return 0, fmt.Errorf("server-pid: %w", err)
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(out)))
	if perr != nil || pid <= 1 {
		return 0, fmt.Errorf("server-pid: unreadable %q", strings.TrimSpace(string(out)))
	}
	return pid, nil
}

// PanePIDs returns the pid of the process in every pane on the server, across
// every session and window. No server running is no panes and no error, the
// same reading ListSessions gives it.
func (d *Driver) PanePIDs() ([]int, error) {
	out, _, absent, err := d.whileStarting(time.Time{}, func() ([]byte, string, error) {
		out, err := d.cmd("list-panes", "-a", "-F", "#{pane_pid}").Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out, string(ee.Stderr), err
		}
		return out, "", err
	})
	if err != nil {
		if absent {
			return nil, nil
		}
		return nil, fmt.Errorf("list-panes -a: %w", err)
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		pid, perr := strconv.Atoi(strings.TrimSpace(line))
		if perr != nil || pid <= 1 {
			return nil, fmt.Errorf("list-panes -a: unreadable pane pid %q", line)
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

// dropEnv removes the named variables from an environment list.
func dropEnv(env, names []string) []string {
	if len(names) == 0 {
		return env
	}
	drop := make(map[string]bool, len(names))
	for _, n := range names {
		drop[n] = true
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); drop[k] {
			continue
		}
		out = append(out, kv)
	}
	return out
}
