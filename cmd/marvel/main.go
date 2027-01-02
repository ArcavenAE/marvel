package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/buildversion"
	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemon"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/keys"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/rlog"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/team"
	"github.com/arcavenae/marvel/internal/tmux"
	"github.com/arcavenae/marvel/internal/upgrade"
	"github.com/spf13/cobra"
)

// Set by -ldflags at build time.
var (
	version = "dev"
	channel = "dev"
)

var (
	clusterName  string // --cluster flag
	socketPath   string // --socket flag (fallback)
	identityPath string // --identity flag (per-invocation override)

	// clusterFlagGiven is true when --cluster was typed, even as an empty
	// value, which clusterName alone cannot tell from the flag being absent.
	clusterFlagGiven bool
)

// resolveDaemon returns both the address and the dial options for the
// selected cluster. --identity overrides the cluster-level identity.
// Precedence: --socket, then an explicit --cluster, then MARVEL_SOCKET,
// then the config's current cluster's Socket or Server, then the layout
// default (~/.marvel/run/marvel.sock). config.ResolveSocket covers the last
// two rungs so every fall-through branch below lands on the same answer; four
// of them used to reach a hardcoded machine-global path instead. See
// docs/design/daemon-isolation.md decision 3.
func resolveDaemon() (string, daemonrpc.DialOptions, error) {
	addr, opts, err := resolveDaemonAddr()
	if err != nil {
		return "", daemonrpc.DialOptions{}, err
	}
	warnLegacySocket(addr)
	return addr, opts, nil
}

// warnLegacySocket says so when addr is the legacy socket.
func warnLegacySocket(addr string) {
	if w := config.LegacySocketWarning(addr); w != "" {
		fmt.Fprintln(os.Stderr, w)
	}
}

// resolveRung names the step of the resolution order that chose the daemon
// address: flag, env, cluster or default.
type resolveRung string

const (
	rungFlag    resolveRung = "flag"
	rungEnv     resolveRung = "env"
	rungCluster resolveRung = "cluster"
	rungDefault resolveRung = "default"
)

// resolveDaemonAddr returns the daemon address and dial options. Callers
// that need to know which step chose the address use resolveDaemonRung.
func resolveDaemonAddr() (string, daemonrpc.DialOptions, error) {
	addr, opts, _, err := resolveDaemonRung()
	return addr, opts, err
}

// resolveDaemonRung resolves the daemon address and reports the rung that
// chose it: flag, env, cluster or default.
func resolveDaemonRung() (string, daemonrpc.DialOptions, resolveRung, error) {
	t, err := resolveDaemonTarget()
	return t.Addr, t.Opts, t.Rung, err
}

// resolveDaemonTarget is resolveDaemonRung with the cluster's name, taken from
// the same config read that chose the address. Name is set only when the
// cluster rung chose it, so it is empty on the default socket.
func resolveDaemonTarget() (clusterTarget, error) {
	// A list of clusters is a read across clusters, which only get sessions
	// does. Every other command names one cluster.
	if strings.Contains(clusterName, ",") {
		return clusterTarget{Rung: rungDefault}, errors.New("--cluster takes one cluster here; a comma list works only for get sessions")
	}
	if socketPath != "" {
		return clusterTarget{Addr: socketPath, Opts: daemonrpc.DialOptions{Identity: identityPath}, Rung: rungFlag}, nil
	}
	// --cluster "" names no cluster, and reading it as absent would dial the
	// daemon MARVEL_SOCKET names without a word, so it is refused (#586).
	if clusterFlagGiven && clusterName == "" {
		return clusterTarget{Rung: rungDefault}, errors.New("--cluster needs a cluster name; leave the flag off to use the default")
	}
	// An explicit --cluster outranks MARVEL_SOCKET: every marvel seat has the
	// variable set, so a command aimed at another cluster would otherwise
	// run on the seat's own daemon without a word (#586). A cluster that is
	// only the config's current_cluster does not count as explicit.
	if env := os.Getenv(config.SocketEnv); env != "" && clusterName == "" {
		return clusterTarget{Addr: env, Opts: daemonrpc.DialOptions{Identity: identityPath}, Rung: rungEnv}, nil
	}
	cfg, err := config.Load()
	if err != nil && !errors.Is(err, config.ErrInvalidClusterName) {
		// A name given with --cluster cannot be looked up in a config that
		// does not parse, and the default socket is not what the operator
		// asked for (#502). Without --cluster the fallback is unchanged.
		if clusterName != "" {
			return clusterTarget{Rung: rungDefault}, fmt.Errorf("cluster %q: the client config is unreadable: %w", clusterName, err)
		}
		return clusterTarget{Addr: config.ResolveSocket(), Opts: daemonrpc.DialOptions{Identity: identityPath}, Rung: rungDefault}, nil
	}
	if err != nil {
		// Another cluster's bad name does not stop this one from resolving.
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	// The single-cluster form: --cluster, else the config's current_cluster,
	// with -i overriding the entry's identity. A name that matches nothing
	// is refused, whether the operator typed it with --cluster or the
	// config's current_cluster names it: acting on the local daemon instead
	// could land a mutating command on the wrong host (#502). The commands
	// that define or configure a cluster (config add-cluster, use-cluster,
	// ...) never reach this path; they take the name as an argument.
	name := clusterName
	if name == "" {
		name = cfg.CurrentCluster
	}
	if name == "" {
		return clusterTarget{Addr: config.ResolveSocket(), Opts: daemonrpc.DialOptions{Identity: identityPath}, Rung: rungDefault}, nil
	}
	target, err := resolveCluster(cfg, name)
	if err != nil {
		return clusterTarget{Rung: rungDefault}, err
	}
	if identityPath != "" {
		target.Opts.Identity = identityPath
	}
	if target.Rung != rungCluster {
		target.Name = ""
	}
	return target, nil
}

// clusterTarget is one cluster resolved from its own config entry.
type clusterTarget struct {
	Name string
	Addr string
	Opts daemonrpc.DialOptions
	Rung resolveRung
}

// resolveCluster resolves the named cluster from its config entry alone, so
// one command can resolve several clusters side by side (#828). Unlike
// resolveDaemonRung it reads no package state: MARVEL_SOCKET, --socket,
// --cluster, -i and current_cluster play no part, and the identity is the
// entry's own. The config is an argument so a caller resolving several
// clusters loads it once. An empty name is refused rather than read as
// current_cluster.
func resolveCluster(cfg *config.Config, name string) (clusterTarget, error) {
	if name == "" {
		return clusterTarget{}, errors.New("a cluster name is required")
	}
	cl, err := cfg.GetCluster(name)
	if err != nil {
		return clusterTarget{}, err
	}
	// A cluster with no address means the layout default. ResolveSocket
	// would return MARVEL_SOCKET first, which a named cluster must not end
	// on (#586).
	addr, rung := cl.Socket, rungCluster
	if cl.Server != "" {
		addr = cl.Server
	}
	if addr == "" {
		addr, rung = config.DefaultSocket(), rungDefault
	}
	return clusterTarget{Name: name, Addr: addr, Opts: daemonrpc.DialOptions{Identity: cl.Identity}, Rung: rung}, nil
}

// send runs a JSON-RPC request against the currently selected daemon,
// threading through per-cluster dial options, and warns when the daemon
// that answered is not rooted at the layout home this client resolved
// against. All subcommands should use this instead of
// daemonrpc.SendRequest directly.
func send(req daemonrpc.Request) (*daemonrpc.Response, error) {
	addr, opts, err := resolveDaemon()
	if err != nil {
		return nil, err
	}
	return sendTo(addr, opts, req)
}

// sendNamed is send, returning too the name of the cluster whose address it
// used ("" when none chose it), so a row can say which cluster answered.
func sendNamed(req daemonrpc.Request) (*daemonrpc.Response, string, error) {
	t, err := resolveDaemonTarget()
	if err != nil {
		return nil, "", err
	}
	warnLegacySocket(t.Addr)
	resp, err := sendTo(t.Addr, t.Opts, req)
	return resp, t.Name, err
}

// sendTo is send's second half, for an address already resolved.
func sendTo(addr string, opts daemonrpc.DialOptions, req daemonrpc.Request) (*daemonrpc.Response, error) {
	resp, err := daemonrpc.SendRequestWith(addr, req, opts)
	if err != nil {
		return nil, err
	}
	// Diagnostic only, and deliberately after the fact: the daemon's
	// self-reported home arrives on the response, so a mutating request
	// has already been carried out by the time a mismatch is visible.
	// Prevention would put the expectation on the request and have the
	// daemon reject it, which is authorization-shaped (aae-orc-sqh0).
	// See docs/design/daemon-isolation.md decision 8.
	noteDaemonHome(os.Stderr, addr, resp.DaemonHome, config.ClientHome())
	noteBuildMismatch(os.Stderr, req.Method, resp.DaemonBuild)
	// The error text is the daemon's, and it is printed to a terminal.
	resp.Error = drawn(resp.Error)
	return resp, nil
}

// bindRootFlags registers the flags every command shares: where the daemon
// is (--cluster, --socket) and how to authenticate to it (--identity).
func bindRootFlags(root *cobra.Command) {
	root.PersistentFlags().StringVar(&clusterName, "cluster", "",
		"named cluster from ~/.marvel/config.yaml")
	root.PersistentFlags().StringVar(&socketPath, "socket", "",
		"explicit daemon address (overrides --cluster)")
	root.PersistentFlags().StringVarP(&identityPath, "identity", "i", "",
		"private key file for SSH auth (overrides cluster identity)")
	// The value is read by applyMarvelHomeFlag in main, before this tree is
	// built; the flag is declared here so cobra accepts and documents it.
	root.PersistentFlags().String("marvel-home", "",
		"marvel's state root, an absolute path (default ~/.marvel); sets $"+paths.HomeEnv+", and the flag wins over the variable")
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		clusterFlagGiven = cmd.Flags().Changed("cluster")
		if key, ok := typedKey(cmd, args); ok && strings.Contains(key, ":") {
			cmd.SilenceUsage = true
			return applyQualifiedKey(cmd, args, key)
		}
		return nil
	}
}

func main() {
	// Strip shell-style comments from args so inline notes work:
	//   ./marvel shift test/squad  # replace all workers
	os.Args = stripComments(os.Args)
	buildversion.Set(version)

	if err := applyMarvelHomeFlag(os.Args); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}

	os.Exit(execute(newRootCmd(), os.Stderr))
}

// newDaemon builds the daemon the command goes on to start. A seam, so a test
// of the guards in front of it can refuse to start one when a guard that should
// have refused did not.
var newDaemon = daemon.NewWithOptions

// newRootCmd builds the command tree. Defining a flag assigns its default to
// the variable it binds, so a second call resets the global flags: the daemon
// reads the tree it was started under (cmd.Root()), and tests build one only
// outside parallel tests.
func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "marvel",
		Short: "Agent orchestration control plane",
	}

	bindRootFlags(root)

	root.AddCommand(daemonCmd())
	root.AddCommand(workCmd())
	root.AddCommand(getCmd())
	root.AddCommand(describeCmd())
	root.AddCommand(statusCmd())
	root.AddCommand(suspendCmd())
	root.AddCommand(resumeCmd())
	root.AddCommand(hibernateCmd())
	root.AddCommand(wakeCmd())
	root.AddCommand(failoverCmd())
	root.AddCommand(doctorCmd())
	root.AddCommand(credentialCmd())
	root.AddCommand(cpCmd())
	root.AddCommand(busCmd())
	root.AddCommand(backendCmd())
	root.AddCommand(handoffCmd())
	root.AddCommand(runSandboxedCmd())
	root.AddCommand(mcpCmd())
	root.AddCommand(deleteCmd())
	root.AddCommand(scaleCmd())
	root.AddCommand(convergeCmd())
	root.AddCommand(waitCmd())
	root.AddCommand(runCmd())
	root.AddCommand(killCmd())
	root.AddCommand(sessionCmd())
	root.AddCommand(shiftCmd())
	root.AddCommand(resetHealthCmd())
	root.AddCommand(viewCmd())
	root.AddCommand(injectCmd())
	root.AddCommand(captureCmd())
	root.AddCommand(attachCmd())
	root.AddCommand(exposureCmd())
	root.AddCommand(versionCmd())
	root.AddCommand(exampleCmd())
	root.AddCommand(upgradeCmd())
	root.AddCommand(keysCmd())
	root.AddCommand(configCmd())
	root.AddCommand(stopCmd())
	root.AddCommand(eventsCmd())
	root.AddCommand(reapCmd())
	root.AddCommand(orphansCmd())
	root.AddCommand(newCtxForwardCmd())
	root.AddCommand(newCodexCtxCmd())
	root.AddCommand(newGooseRefuseCmd())
	root.AddCommand(newGooseWatchCmd())
	root.AddCommand(newGooseGuardCmd())
	root.AddCommand(planCmd())

	silenceUsageOnConnectErrors(root)
	return root
}

// shiftTimeoutEnv is the environment variable that seeds the daemon's
// shift timeout when --shift-timeout is not passed. See aae-orc-sape.
const shiftTimeoutEnv = "MARVEL_SHIFT_TIMEOUT"

// resolveShiftTimeout picks the effective shift timeout for the daemon.
// The --shift-timeout flag wins when the operator set it; otherwise the
// MARVEL_SHIFT_TIMEOUT env var is parsed as a Go duration; otherwise zero,
// which leaves the team controller on its built-in 10-minute default.
func resolveShiftTimeout(flagVal time.Duration, flagChanged bool, env string) (time.Duration, error) {
	if flagChanged {
		return flagVal, nil
	}
	if env == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(env)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", shiftTimeoutEnv, env, err)
	}
	return d, nil
}

// accountSeriesRetentionEnv seeds how long the daemon keeps its day files of
// quota readings when --account-series-retention is not passed.
const accountSeriesRetentionEnv = "MARVEL_ACCOUNT_SERIES_RETENTION"

// failoverDir is where the failover logs go, empty (memory only) when no home
// resolved.
func failoverDir(layout paths.Layout) string {
	if layout.Home == "" {
		return ""
	}
	return layout.FailoverDir()
}

// resolveAccountSeriesRetention picks the retention for the account series
// day files: the flag when the operator set it, else the environment variable
// parsed as a Go duration, else zero, which the daemon reads as 90 days.
func resolveAccountSeriesRetention(flagVal time.Duration, flagChanged bool, env string) (time.Duration, error) {
	if flagChanged {
		if flagVal < 0 {
			return 0, fmt.Errorf("--account-series-retention must not be negative, got %s", flagVal)
		}
		return flagVal, nil
	}
	if env == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(env)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", accountSeriesRetentionEnv, env, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("%s must not be negative, got %q", accountSeriesRetentionEnv, env)
	}
	return d, nil
}

func daemonCmd() *cobra.Command {
	var mrvlAddr string
	var listenSocket string
	var logFilePath string
	var pidFilePath string
	var logMaxSizeMiB int
	var logMaxFiles int
	var logMaxTotalMiB int
	var stateBoltPath string
	var shiftTimeout time.Duration
	var accountSeriesRetention time.Duration
	var reclaim bool

	layout, _ := paths.Default()
	defaultLog := ""
	defaultPid := ""
	defaultBolt := ""
	if layout.Home != "" {
		defaultLog = layout.DaemonLog()
		defaultPid = layout.DaemonPid()
		defaultBolt = layout.DaemonBolt()
	}

	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Start the marvel daemon",
		// The command starts the daemon, so a positional argument it does not
		// know is a mistake to report, not to ignore (marvel#606).
		Args: daemonPositionalArgs,
		Long: `Start the marvel daemon. Listens on a Unix socket for local access.
Use --mrvl to also start the mrvl:// listener for remote access.

Examples:
  marvel daemon                              # Unix socket only
  marvel daemon --mrvl                       # + mrvl:// on port 6785
  marvel daemon --mrvl=:7000                 # + mrvl:// on custom port
  marvel daemon --socket /var/marvel.sock    # custom socket path
  marvel daemon --log-file= --pidfile=       # disable log tee and pidfile
  marvel daemon --state-bolt=                # disable L2 persistence (in-memory only; daemon restart kills agents)`,
		RunE: func(cmd *cobra.Command, args []string) error {
			sock := listenSocket
			if sock == "" {
				sock = config.ResolveSocket()
			}
			if w := config.LegacySocketWarning(sock); w != "" {
				fmt.Fprintln(os.Stderr, w)
			}
			if err := paths.RefuseTCPListen(sock); err != nil {
				return err
			}
			if err := paths.CheckSocketPath(sock); err != nil {
				return err
			}
			if err := refuseLiveDaemon(pidFilePath, cmd.Root()); err != nil {
				return err
			}
			// net.Listen needs run/ to exist, and it is the directory
			// mode (0700) that protects the socket: nothing chmods the
			// socket itself, so with umask 022 it is created 0755.
			// Scoped to the layout's own run dir, so an operator-supplied
			// --socket elsewhere is never silently mkdir'd.
			if layout.Home != "" && filepath.Dir(sock) == layout.RunDir() {
				if err := layout.EnsureRunDir(); err != nil {
					return err
				}
			}

			// Ensure ~/.marvel/state/ exists before OpenBolt would try
			// to write to it. bbolt requires the parent directory.
			if stateBoltPath != "" && layout.Home != "" {
				if err := layout.EnsureStateDir(); err != nil {
					return err
				}
			}

			shiftTO, err := resolveShiftTimeout(
				shiftTimeout, cmd.Flags().Changed("shift-timeout"), os.Getenv(shiftTimeoutEnv),
			)
			if err != nil {
				return err
			}

			// One root is one daemon (marvel#883). The lock path comes from
			// the resolved layout and nothing else: no flag moves it, because
			// moving it would let two daemons share a root. It sits in run/,
			// which must exist before the daemon opens the lock file there.
			seriesRetention, err := resolveAccountSeriesRetention(
				accountSeriesRetention, cmd.Flags().Changed("account-series-retention"), os.Getenv(accountSeriesRetentionEnv),
			)
			if err != nil {
				return err
			}
			seriesDir := accountSeriesDir(layout)
			rootLock := ""
			if layout.Home != "" {
				if err := layout.EnsureRunDir(); err != nil {
					return err
				}
				rootLock = filepath.Join(layout.RunDir(), "daemon.lock")
			}

			d, err := newDaemon(daemon.Options{
				RootLock:     rootLock,
				PidFile:      pidFilePath,
				StateBolt:    stateBoltPath,
				ShiftTimeout: shiftTO,
				Reclaim:      reclaim,
				Build:        thisBuild(),

				AccountSeriesDir:       seriesDir,
				AccountSeriesRetention: seriesRetention,
				CP:                     daemon.CPWiringFor(layout),
				FailoverDir:            failoverDir(layout),
			})
			if err != nil {
				return lockedStateHint(err, pidFilePath, cmd.Root())
			}

			// Tee Go's log output into: stderr (only when interactive)
			// + the in-memory ring + optional log file.
			//
			// Including stderr unconditionally caused duplicates under
			// the common nohup pattern: `nohup marvel daemon --log-file
			// X >X 2>&1` — stderr gets redirected to the same file
			// that the MultiWriter is already writing to, so each line
			// landed twice (reported as ArcavenAE/marvel#12 by Skippy).
			// Now: tee stderr only when it is a terminal, so background
			// daemons write exactly once to the log file and interactive
			// runs still see their own output in the console.
			writers := []io.Writer{d.LogBuffer()}
			if term.IsTerminal(int(os.Stderr.Fd())) {
				writers = append(writers, os.Stderr)
			}
			var logCloser io.Closer
			if logFilePath != "" {
				closer, err := openRotatingLog(logFilePath, logMaxSizeMiB, logMaxFiles, logMaxTotalMiB)
				if err != nil {
					return err
				}
				logCloser = closer
				defer func() { _ = logCloser.Close() }()
				if w, ok := closer.(io.Writer); ok {
					writers = append(writers, w)
				}
			}
			log.SetOutput(io.MultiWriter(writers...))
			if logFilePath != "" {
				log.Printf("daemon log file: %s", logFilePath)
			}

			if err := d.Start(sock); err != nil {
				return err
			}
			if pidFilePath != "" {
				log.Printf("daemon pidfile: %s (pid %d)", pidFilePath, os.Getpid())
			}

			if cmd.Flags().Changed("mrvl") {
				if err := d.StartMRVL(mrvlAddr); err != nil {
					return err
				}
			}

			// Wait for signal. A signal detaches: agents keep running
			// and the next start adopts their panes. Tearing them down
			// is an explicit operator act (`marvel stop --teardown`),
			// not something a package upgrade or a stray Ctrl-C does.
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
			<-sig
			fmt.Println("\ndetaching, agents keep running (marvel stop --teardown to end them)")
			d.Detach()
			return nil
		},
	}
	// --mrvl is optional-valued: bare --mrvl enables on the default port,
	// --mrvl=:7000 enables on a custom port. NoOptDefVal prevents cobra
	// from eating the next token when the flag is supplied without =.
	f := cmd.Flags().VarPF(newOptionalString(&mrvlAddr), "mrvl", "",
		"start mrvl:// listener (use --mrvl=:<port> for a custom port)")
	f.NoOptDefVal = ":" + config.DefaultMRVLPort
	cmd.Flags().StringVar(&listenSocket, "socket", "",
		"Unix socket path (default "+config.DefaultSocket()+", or $"+config.SocketEnv+")")
	cmd.Flags().BoolVar(&reclaim, "reclaim", false,
		"destroy marvel tmux state this daemon does not own, instead of leaving it running; a session with a client attached is still left")
	cmd.Flags().StringVar(&logFilePath, "log-file", defaultLog,
		"tee daemon stderr to this file (empty string disables)")
	cmd.Flags().StringVar(&pidFilePath, "pidfile", defaultPid,
		"write pid to this file on start, remove on stop (empty string disables)")
	cmd.Flags().StringVar(&stateBoltPath, "state-bolt", defaultBolt,
		"bbolt L2 file for durable state (empty string disables persistence; daemon restart loses state and kills running agents per pre-L2 contract C12)")
	cmd.Flags().DurationVar(&shiftTimeout, "shift-timeout", 0,
		"abort and roll back a shift that has not reached readiness within this Go duration (0 uses the built-in 10m default; env "+shiftTimeoutEnv+" is the fallback when this flag is unset)")
	cmd.Flags().DurationVar(&accountSeriesRetention, "account-series-retention", 0,
		"keep the day files of quota readings this long (0 uses the default of 90 days; env "+accountSeriesRetentionEnv+" is the fallback when this flag is unset)")
	// Log rotation / retention — bounds disk usage for --log-file.
	// Motivated by desk Pi headroom (aae-orc-k0t, Skippy session-025/026).
	// Zero for any of these disables the corresponding limit.
	cmd.Flags().IntVar(&logMaxSizeMiB, "log-max-size", 10,
		"rotate --log-file when it exceeds this size in MiB (0 disables rotation)")
	cmd.Flags().IntVar(&logMaxFiles, "log-max-files", 5,
		"keep at most N gzipped archives of --log-file (0 keeps all)")
	cmd.Flags().IntVar(&logMaxTotalMiB, "log-max-total", 0,
		"cap total disk usage across --log-file and archives in MiB (0 disables)")

	cmd.AddCommand(daemonLogsCmd())
	cmd.AddCommand(daemonReexecCmd())
	return cmd
}

// daemonReexecCmd tells the running daemon to re-exec its own process
// image in place, adopting the live panes so agents keep running. This
// is the "self-update via exec" step: it adopts a binary that is already
// installed on disk. It is distinct from `marvel upgrade` (which fetches
// and installs a new binary) so the two compose rather than collide;
// `marvel upgrade --daemon` runs both in sequence.
func daemonReexecCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reexec",
		Short: "Re-exec the running daemon in place into the binary this command runs from",
		Long: `Re-exec the running daemon in place.

The daemon checkpoints its state, releases its state file, and replaces
its own process image (same PID) with a fresh exec of a marvel binary.
Run on the daemon's host, this command names the binary it runs from, so
an install that keeps each version in its own directory (mise) adopts the
new build. Against a remote daemon (--cluster over mrvl://) no path is
sent, and the daemon re-executes its own path. A target that is not a
regular executable owned by the daemon's user, that is writable by others,
that was not built from marvel with a stamped version (the daemon reads the
build from the file and does not run it), or that is older than the
running daemon is refused, and the daemon keeps serving. Every agent keeps
running in its tmux pane; the new process re-opens the same state file,
re-binds the same socket, and adopts those panes.

Use this after installing a new binary out of band. To fetch, install,
and adopt in one step, use 'marvel upgrade --daemon'.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := preflightReexec(cmd.ErrOrStderr()); err != nil {
				return err
			}
			req, sent := reexecRequest()
			obs := newReexecObserver()
			before, _ := obs.startedAt()
			resp, err := reexecSend(req)
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			if note := reexecNote(resp, sent); note != "" {
				fmt.Fprintln(os.Stderr, note)
			}
			return checkAfterReexec(cmd.OutOrStdout(), before, reexecHandoffOutcome(resp), obs)
		},
	}
}

// daemonLogsCmd — fetch the daemon's recent log lines over mrvl://.
// Runs against any cluster; no SSH to the daemon host required.
func daemonLogsCmd() *cobra.Command {
	var n int
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Print the daemon's recent log lines (over mrvl:// if --cluster is set)",
		Long: `Fetch the daemon's in-memory log ring and print the most recent N lines.

The ring is populated by every 'log.Printf' the daemon emits: RPC
dispatch, session creation, health-check decisions, shifts, auth
events. Lines survive as long as the daemon process does; the ring
is bounded so memory stays flat.

Examples:
  marvel daemon logs                      # local daemon, last 100 lines
  marvel daemon logs -n 500               # last 500 lines
  marvel --cluster desk daemon logs       # remote daemon via mrvl://`,
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]int{"n": n})
			resp, err := send(daemonrpc.Request{Method: "logs", Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			var result struct {
				Lines []string `json:"lines"`
			}
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				return fmt.Errorf("parse logs: %w", err)
			}
			for _, line := range result.Lines {
				fmt.Println(line)
			}
			return nil
		},
	}
	cmd.Flags().IntVarP(&n, "lines", "n", 100, "number of recent lines to return (0 = all buffered)")
	return cmd
}

// eventsCmd prints the daemon's structured event ring — the
// marvel-native equivalent of `kubectl get events`. Complements
// `marvel daemon logs` (raw stderr stream) with queryable,
// severity-tagged history scoped to workspaces, teams, roles, and
// sessions.
func eventsCmd() *cobra.Command {
	var n int
	var workspace, team, role, session, kind string
	var warningsOnly bool
	var follow bool
	var listKinds bool
	cmd := &cobra.Command{
		Use:   "events",
		Short: "List recent session/team state-transition events",
		Long: `Fetch the daemon's structured event ring and print matching events.

Two families share the ring. Control-plane events report what marvel
did to a session: session.created / deleted / crashed from
session.Manager, and restart, crashloop-backoff, saturation, shift and
health events from team.Controller. Agent events (agent.*) report what
the agent inside a session did: session start and end with cost and
timing, messages, tool calls and results, permission prompts. Agent
events only appear for sessions whose runtime marvel can observe (a
headless stream-json launch today; see examples/claude-headless.toml).

Each event has a timestamp, kind, severity (info or warning), and
session coordinates.

Examples:
  marvel events                              # last 100 events
  marvel events -n 500                       # last 500 events
  marvel events --workspace demo             # filter by workspace
  marvel events --session util/shell-g1-0    # filter by session key
  marvel events --kind session.crashed       # only crashes
  marvel events --kind agent.tool.call       # what the agents are doing
  marvel events --kind agent.session.ended   # per-session cost and timing
  marvel events --kind context.limit-unresolved  # why a CTX% cell is blank
  marvel events --kind admission.refused     # spawns a team budget refused
  marvel events --warnings                   # only warning-severity events
  marvel events --follow                     # live tail, streamed from the ring as events land
  marvel events --list-kinds                 # every kind --kind accepts
  marvel --cluster desk events               # remote daemon via mrvl://

A --kind that matches nothing prints no events rather than an error, so a
misspelled kind and a kind that never fired look the same. --list-kinds
prints the catalog, and needs no daemon.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if listKinds {
				printKindCatalog(os.Stdout)
				return nil
			}
			buildParams := func(sinceSeq uint64) json.RawMessage {
				params := map[string]any{"n": n}
				if sinceSeq > 0 {
					// Cursor requests return every new event, not a tail.
					params["n"] = 0
					params["since_seq"] = sinceSeq
				}
				if workspace != "" {
					params["workspace"] = workspace
				}
				if team != "" {
					params["team"] = team
				}
				if role != "" {
					params["role"] = role
				}
				if session != "" {
					params["session"] = session
				}
				if kind != "" {
					params["kind"] = kind
				}
				if warningsOnly {
					params["min_severity"] = "warning"
				}
				raw, _ := json.Marshal(params)
				return raw
			}
			fetch := func(sinceSeq uint64) ([]events.Event, error) {
				resp, err := send(daemonrpc.Request{Method: "events", Params: buildParams(sinceSeq)})
				if err != nil {
					return nil, err
				}
				if resp.Error != "" {
					return nil, fmt.Errorf("%s", resp.Error)
				}
				var result struct {
					Events []events.Event `json:"events"`
				}
				if err := json.Unmarshal(resp.Result, &result); err != nil {
					return nil, fmt.Errorf("parse events: %w", err)
				}
				return result.Events, nil
			}
			printBatch := func(evs []events.Event, header bool) {
				printEventBatch(os.Stdout, evs, header)
			}
			maxSeq := func(evs []events.Event, cur uint64) uint64 {
				for _, ev := range evs {
					if ev.Seq > cur {
						cur = ev.Seq
					}
				}
				return cur
			}

			evs, err := fetch(0)
			if err != nil {
				return err
			}
			// An empty result under a --kind nobody declares is the
			// silent-success shape: it reads as "this never happened".
			// Say which of the two it is, on stderr so a script's
			// stdout and exit code are unchanged.
			if len(evs) == 0 && kind != "" && !events.IsKnownKind(kind) {
				_, _ = fmt.Fprintf(os.Stderr, "note: no event kind named %q; run 'marvel events --list-kinds' for the catalog\n", kind)
			}
			if len(evs) == 0 && !follow {
				fmt.Println("no events")
				return nil
			}
			printBatch(evs, true)
			if !follow {
				return nil
			}
			// Follow mode: subscribe to the daemon's event ring through
			// the events.watch stream, resuming from the Seq cursor the
			// first fetch left, so each event prints exactly once, in
			// order, as it lands. The ring assigns Seq monotonically, so
			// the cursor survives ring wraparound (missed events are gone,
			// never repeated). Batches print through the same printBatch
			// as the poll did, so a batch of the same events renders the
			// same bytes. An older daemon without the stream falls back
			// to the one-second poll on the same cursor.
			cursor := maxSeq(evs, 0)
			err = followStream(cursor, buildParams, printBatch)
			if !errors.Is(err, daemonrpc.ErrWatchUnsupported) {
				return err
			}
			for {
				time.Sleep(time.Second)
				batch, err := fetch(cursor)
				if err != nil {
					return err
				}
				if len(batch) == 0 {
					continue
				}
				printBatch(batch, false)
				cursor = maxSeq(batch, cursor)
			}
		},
	}
	cmd.Flags().IntVarP(&n, "lines", "n", 100, "number of events to return (0 = all buffered)")
	cmd.Flags().StringVar(&workspace, "workspace", "", "filter by workspace")
	cmd.Flags().StringVar(&team, "team", "", "filter by team")
	cmd.Flags().StringVar(&role, "role", "", "filter by role")
	cmd.Flags().StringVar(&session, "session", "", "filter by session key (workspace/name)")
	cmd.Flags().StringVar(&kind, "kind", "", "filter by event kind (e.g. session.crashed, health.failed, agent.tool.call)")
	cmd.Flags().BoolVar(&warningsOnly, "warnings", false, "show only warning-severity events")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream new events as they land until interrupted")
	cmd.Flags().BoolVar(&listKinds, "list-kinds", false, "print every event kind --kind accepts, then exit")
	return cmd
}

// printEventBatch renders one batch of events as the table `marvel
// events` prints. Both the first fetch and every follow-mode batch,
// whether streamed or polled, go through this one function, so a batch
// of the same events renders the same bytes whichever path delivered it.
func printEventBatch(w io.Writer, evs []events.Event, header bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if header {
		_, _ = fmt.Fprintln(tw, "TIME\tSEV\tKIND\tSESSION\tMESSAGE")
	}
	for _, ev := range evs {
		sev := string(ev.Severity)
		if sev == "" {
			sev = "info"
		}
		sessRef := ev.Session
		if sessRef == "" && ev.Team != "" {
			sessRef = ev.Workspace + "/" + ev.Team
		}
		if sessRef == "" {
			sessRef = ev.Workspace
		}
		// Actor rides in the message rather than its own
		// column: it is set on a small minority of events,
		// and a column sized to a "pid=N socket=PATH" string
		// would push MESSAGE off the right of every row that
		// does not carry one.
		msg := ev.Message
		if ev.Actor != "" {
			msg = fmt.Sprintf("%s [by %s]", msg, ev.Actor)
		}
		// The task rides in the message for the same reason: a column would
		// push MESSAGE right on every row, and few sessions carry one.
		if ev.Task != "" {
			msg = fmt.Sprintf("%s [task %s]", msg, ev.Task)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			ev.Timestamp.Format("15:04:05"), drawn(sev), drawn(string(ev.Kind)), drawn(sessRef), drawn(msg))
	}
	_ = tw.Flush()
}

// followStream runs the live half of `marvel events --follow` over the
// daemon's events.watch stream. It returns daemonrpc.ErrWatchUnsupported
// untouched so the caller can fall back to polling, and any other error
// as the reason the tail ended. A daemon-side overflow (this client fell
// behind the ring) is reported once per gap on stderr; stdout carries
// only events, so a script reading it sees nothing but rows.
func followStream(cursor uint64, buildParams func(uint64) json.RawMessage, printBatch func([]events.Event, bool)) error {
	addr, opts, err := resolveDaemon()
	if err != nil {
		return err
	}
	first := true
	return drawnErr(daemonrpc.WatchEventsWith(addr, buildParams(cursor), opts, func(resp *daemonrpc.Response, b daemonrpc.EventsBatch) error {
		if first {
			first = false
			// Same diagnostic send() prints for a request-response call.
			noteDaemonHome(os.Stderr, addr, resp.DaemonHome, config.ClientHome())
			noteBuildMismatch(os.Stderr, daemonrpc.MethodEventsWatch, resp.DaemonBuild)
		}
		if b.Dropped > 0 {
			fmt.Fprintf(os.Stderr, "note: %d event(s) dropped from the live stream (this client fell behind the ring); 'marvel events -n 0' still holds them if the ring has not wrapped\n", b.Dropped)
		}
		if len(b.Events) > 0 {
			printBatch(b.Events, false)
		}
		return nil
	}))
}

// printKindCatalog renders the event-kind catalog in two groups, because
// the split is the one thing an operator scanning the list needs: the
// control-plane kinds report what marvel did to a session, the agent
// kinds report what the agent inside it did, and only the second family
// depends on a runtime marvel can observe.
func printKindCatalog(w io.Writer) {
	var control, agent []events.Kind
	for _, k := range events.AllKinds() {
		if strings.HasPrefix(string(k), "agent.") {
			agent = append(agent, k)
		} else {
			control = append(control, k)
		}
	}
	_, _ = fmt.Fprintf(w, "Control plane (%d): what marvel did to a session\n", len(control))
	for _, k := range control {
		_, _ = fmt.Fprintf(w, "  %s\n", k)
	}
	_, _ = fmt.Fprintf(w, "\nAgent stream (%d): what the agent inside a session did\n", len(agent))
	for _, k := range agent {
		_, _ = fmt.Fprintf(w, "  %s\n", k)
	}
	_, _ = fmt.Fprintf(w, "\nAgent kinds appear only for sessions whose runtime marvel can\nobserve; an interactive pane publishes no stream to parse.\n")
}

// openRotatingLog opens the daemon's on-disk log file with the rlog
// rotating writer. The three size/count ceilings are all opt-out (zero
// means "no limit") so existing `marvel daemon --log-file X` invocations
// keep the default raspi-friendly caps: 10 MiB per file, 5 archives.
//
// The caller is responsible for wiring the returned WriteCloser into
// log.SetOutput — this helper only handles directory creation,
// permission enforcement, and Options construction.
func openRotatingLog(path string, maxSizeMiB, maxFiles, maxTotalMiB int) (io.Closer, error) {
	layout, _ := paths.Default()
	if path == layout.DaemonLog() {
		if err := layout.EnsureLogDir(); err != nil {
			return nil, err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(path), paths.ModeDir); err != nil {
			return nil, fmt.Errorf("create log dir: %w", err)
		}
	}
	w, err := rlog.Open(path, rlog.Options{
		MaxFileBytes:  int64(maxSizeMiB) * 1024 * 1024,
		MaxFiles:      maxFiles,
		MaxTotalBytes: int64(maxTotalMiB) * 1024 * 1024,
		Mode:          paths.ModeAuthorized,
	})
	if err != nil {
		return nil, fmt.Errorf("open rotating log %s: %w", path, err)
	}
	return w, nil
}

// reapCmd is the deliberate counterpart to the default leave-alone
// posture. It prints what it would destroy and stops; --confirm is what
// actually destroys it.
//
// Showing first is not politeness, it is the ruling. Leaving unrecorded
// state alone was chosen precisely because destruction should be an act
// an operator takes with their eyes open, so a reap that killed on sight
// would put the original failure back behind a new name.
func reapCmd() *cobra.Command {
	var confirm, homes, emptyBases bool
	cmd := &cobra.Command{
		Use:   "reap",
		Short: "List (and with --confirm, destroy) marvel tmux state the daemon does not own",
		Long: "List (and with --confirm, destroy) marvel tmux state the daemon does not own.\n\n" +
			"With --homes, list instead the harness homes and orphaned codex app-server daemons under\n" +
			"this daemon's two home bases. A home a session record names is never touched. A home no\n" +
			"record names is removed with --confirm only when it holds no codex history; one that does\n" +
			"is kept and listed. A daemon pid is signalled (SIGTERM, once) only when it is written in a\n" +
			"pid file inside such a home and the live process has the recorded start time.\n\n" +
			"With --empty-bases, list instead the temp bases other layouts left under /tmp/marvel-h-<tag>.\n" +
			"With --confirm, only a base that is a plain directory, mode 0700, owned by this user and empty\n" +
			"is removed, with one rmdir and never a recursive delete; this layout's own base is never listed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if homes && emptyBases {
				return fmt.Errorf("choose one of --homes and --empty-bases")
			}
			params, _ := json.Marshal(map[string]bool{"confirm": confirm, "homes": homes, "empty_bases": emptyBases})
			resp, err := send(daemonrpc.Request{Method: "reap", Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}

			if homes {
				return printHomeSweep(resp.Result)
			}
			if emptyBases {
				return printEmptyBaseSweep(resp.Result)
			}

			var result struct {
				Reaped     bool                  `json:"reaped"`
				Killed     int                   `json:"killed"`
				Candidates []string              `json:"candidates"`
				Orphans    []daemon.OrphanRecord `json:"orphans"`
			}
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				return fmt.Errorf("parse reap result: %w", err)
			}

			if len(result.Candidates) == 0 && len(result.Orphans) == 0 {
				fmt.Println("Nothing to reap: every marvel tmux session is in the daemon's records.")
				return nil
			}

			for _, c := range result.Candidates {
				fmt.Println("  " + c)
			}
			if result.Reaped {
				fmt.Printf("\nReaped %d.\n", result.Killed)
			} else if len(result.Candidates) > 0 {
				fmt.Printf("\n%d unrecorded item(s), left running. Re-run with --confirm to destroy them.\n",
					len(result.Candidates))
				fmt.Println("These may belong to another running daemon. Check before confirming.")
			}

			// Orphans are reported, never reaped: a stale-token presenter is
			// a process the operator owns (aae-orc-m4of). Naming it here so
			// reap accounts for processes as well as panes.
			if len(result.Orphans) > 0 {
				fmt.Printf("\n%d orphaned agent(s) heartbeating against keys this daemon owns "+
					"(reported, not reaped) — see 'marvel orphans'.\n", len(result.Orphans))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&confirm, "confirm", false,
		"actually destroy the listed state (without this, reap only lists)")
	cmd.Flags().BoolVar(&homes, "homes", false,
		"sweep harness homes and orphaned codex app-server daemons instead of tmux state")
	cmd.Flags().BoolVar(&emptyBases, "empty-bases", false,
		"remove other layouts' empty temp bases under /tmp (one rmdir each) instead of tmux state")
	return cmd
}

// printHomeSweep renders the result of `marvel reap --homes`.
func printHomeSweep(raw json.RawMessage) error {
	var sw session.HomeSweep
	if err := json.Unmarshal(raw, &sw); err != nil {
		return fmt.Errorf("parse reap result: %w", err)
	}
	counts := map[string]int{}
	removed, signalled := 0, 0
	for _, h := range sw.Homes {
		counts[h.State]++
		fmt.Printf("  %-12s %s\n", h.State, h.Path)
		if h.Why != "" {
			fmt.Printf("               %s\n", h.Why)
		}
		for _, d := range h.Daemons {
			fmt.Printf("               pid %d (%s): %s", d.Pid, d.File, d.Action)
			if d.Why != "" {
				fmt.Printf(", %s", d.Why)
			}
			fmt.Println()
			if d.Signalled {
				signalled++
			}
		}
		if h.Removed {
			removed++
		}
	}
	for _, n := range sw.Notes {
		fmt.Println("  note: " + n)
	}
	fmt.Printf("\n%d live, %d orphan, %d kept for history across %d base(s).\n",
		counts[session.HomeLive], counts[session.HomeOrphan], counts[session.HomeKeptHistory], len(sw.Bases))
	fmt.Printf("Other layouts, counted and left untouched: %d base(s), %d home(s).\n", sw.OtherBases, sw.OtherHomes)
	if sw.Confirmed {
		fmt.Printf("Removed %d home(s); signalled %d daemon(s).\n", removed, signalled)
	} else {
		fmt.Println("Dry run: nothing was changed. Re-run with --confirm to remove the orphan homes and signal the listed daemons.")
	}
	return nil
}

// printEmptyBaseSweep renders the result of `marvel reap --empty-bases`.
func printEmptyBaseSweep(raw json.RawMessage) error {
	var sw session.EmptyBaseSweep
	if err := json.Unmarshal(raw, &sw); err != nil {
		return fmt.Errorf("parse reap result: %w", err)
	}
	kept := 0
	for _, b := range sw.Bases {
		switch {
		case b.Removed:
			fmt.Printf("  removed  %s\n", b.Path)
		case b.State == session.BaseEmpty:
			fmt.Printf("  empty    %s\n", b.Path)
		default:
			kept++
			fmt.Printf("  kept     %s: %s\n", b.Path, b.Why)
		}
	}
	fmt.Printf("\n%d empty, %d kept, among %d other layout base(s) under %s.\n", sw.Empty, kept, len(sw.Bases), sw.Root)
	if sw.Confirmed {
		fmt.Printf("Removed %d empty base(s).\n", sw.Removed)
	} else {
		fmt.Println("Dry run: nothing was changed. Re-run with --confirm to remove the empty bases.")
	}
	return nil
}

// orphansCmd reports the orphaned agents heartbeating against session keys
// the daemon owns — a live process presenting a token minted for an
// earlier incarnation of the key. It is the positive, self-announcing
// counterpart to `reap`'s pane scan: the orphan names itself on the
// daemon's own socket (aae-orc-m4of, k58k).
//
// Read-only by design. Marvel reports orphans and never kills them
// (operator ruling 2026-08-09); an orphan is a process the operator owns,
// and the never-destroy-what-marvel-did-not-create rule stands. Stop one
// yourself, or clear its pane with `marvel reap --confirm` once no live
// session depends on it.
func orphansCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "orphans",
		Short: "List agents heartbeating against session keys this daemon owns with a stale token",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := send(daemonrpc.Request{Method: "orphans"})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}

			var result struct {
				Orphans []daemon.OrphanRecord `json:"orphans"`
			}
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				return fmt.Errorf("parse orphans result: %w", err)
			}

			if len(result.Orphans) == 0 {
				fmt.Println("No orphaned agents: every heartbeat is from a session this daemon minted.")
				return nil
			}

			now := time.Now()
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "SESSION\tWORKSPACE\tTEAM\tROLE\tFIRST SEEN\tLAST SEEN\tREFUSALS")
			for _, o := range result.Orphans {
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\n",
					o.SessionKey,
					orDash(o.Workspace), orDash(o.Team), orDash(o.Role),
					relTime(now, o.FirstSeen), relTime(now, o.LastSeen), o.Count)
			}
			if err := w.Flush(); err != nil {
				return err
			}
			fmt.Printf("\n%d orphaned agent(s), reported not reaped. These are processes you own; "+
				"stop them yourself, or clear a freed pane with 'marvel reap --confirm'.\n",
				len(result.Orphans))
			return nil
		},
	}
}

// orDash renders an empty coordinate as a dash so a column never collapses.
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// relTime renders t as a short "Ns ago" relative to now, the form an
// operator reads for freshness. A last-seen a few seconds old means the
// orphan is still beating; minutes old means it has likely stopped.
func relTime(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
}

func workCmd() *cobra.Command {
	var prune bool
	cmd := &cobra.Command{
		Use:   "work <manifest.toml>",
		Short: "Load a manifest and reconcile desired state",
		Long: `Load a manifest and reconcile desired state.

With --prune, the apply also removes the teams this file put there and no
longer names, as the prune set stands when the apply runs. marvel plan -f
<manifest> --prune previews that set; running it first is optional.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read manifest: %w", err)
			}

			// The bytes go up untouched. The workspace root marvel work
			// resolves from the manifest file's directory rides beside them,
			// and so does the manifest's source, its host and resolved path,
			// which the daemon records as the owner of the teams it names
			// (docs/design/work-prune.md section 3.1).
			p := map[string]any{"manifest_data": data}
			if root := workspaceRootFor(args[0], declaredWorkspaceRoot(data)); root != "" {
				p["workspace_root"] = root
			}
			if src, err := manifestSource(args[0]); err != nil {
				if prune {
					return &exitError{Code: 1, Msg: fmt.Sprintf("could not compute manifest source (%v); nothing can be pruned without one, and nothing was applied", err), Err: err}
				}
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not compute manifest source (%v); teams applied now are never pruned\n", err)
			} else {
				p["manifest_source"] = src
			}
			if prune {
				p["prune"] = true
			}
			params, _ := json.Marshal(p)
			resp, err := send(daemonrpc.Request{
				Method: "apply",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}

			var result struct {
				Workspace  string   `json:"workspace"`
				Advisories []string `json:"advisories"`
				Behind     int      `json:"behind"`
				Held       []string `json:"held"`
				HeldLine   string   `json:"held_line"`
			}
			_ = json.Unmarshal(resp.Result, &result)
			for _, a := range result.Advisories {
				fmt.Fprintf(os.Stderr, "warning: %s\n", a)
			}
			fmt.Printf("workspace/%s ready\n", result.Workspace)
			fmt.Print(heldLines(result.Held, result.HeldLine))
			if line := behindLine(result.Behind); line != "" {
				fmt.Println(line)
			}
			if prune {
				return reportPrune(cmd.OutOrStdout(), resp.Result)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&prune, "prune", false, "also remove the teams this file no longer names; marvel plan -f <manifest> --prune previews them")
	return cmd
}

func getCmd() *cobra.Command {
	var watchSec, columns, output string
	var getArgs []string // the arguments left once -w has taken its value
	var noTrunc, header, load, allClusters bool
	var account string
	var since time.Duration
	cmd := &cobra.Command{
		Use:   "get <resource-type>",
		Short: "List resources (" + strings.Join(daemonrpc.GetKindNames(), ", ") + ")",
		Long: `List resources (` + strings.Join(daemonrpc.GetKindNames(), ", ") + `).

get account-readings lists the stamped readings of each account window the daemon holds: the percent
used, the reset time in UTC, when it was observed and the session that reported it. They are kept
on disk and read back at start, so the list and the stale rows of get budgets survive a restart.
--account keeps the accounts whose key contains the text, and --since 1h keeps readings no older
than that. -o json prints the same list. It reads the history only and asks nothing of any
harness; nothing gates or acts on it.

get account-logins lists each login's expiry state as the daemon's login expiry service last read it:
the state (ok, expiring, lapsed or unreadable), the expiry in UTC, whole hours left, when it was last
read, and why a read failed and since when. It reads the daemon's memory only and asks nothing of any
harness; -o json prints the same document. Login expiry is off unless the cluster config sets
login_expiry.

get vitals shows the daemon's latest host vitals sample (swap as GiB used with the swap-ins since the
last sample where the host keeps a counter, memory pressure, the seats' summed RSS against physical
memory, the free space of the volumes that hold marvel's home and the teams' work directories,
fseventsd RSS and the largest process's RSS, orphan CPU and orphan memory), its time, each threshold
with its state, the top processes by RSS (command name only, never arguments, with the seat each
belongs to), the orphans (processes that lost their marvel parent, each with its RSS, start time and
parent chain), and a GAP line for each vital the design lists and the
sampler does not hold yet. It reads the daemon's memory only, and -o json prints the same record as a
document. It is diagnostic: nothing gates or acts on it. host vitals is off unless the cluster
config sets host_vitals. A cluster sets host_vitals_orphan_exclude to a list of
bundle or executable paths whose processes are never counted as orphans; it is empty by default.

A value that is the literal redaction marker a tracked copy of a manifest carries (<value>)
shows as unset (placeholder) in the workdir, home, login and account cells, and marvel doctor
warns for each seat whose env holds it.

BLOCKED (opt-in) is why a session is blocked. A - there speaks of trust and permission
dialogs only, and n/m means marvel cannot tell.

AGE is the time since the session was created, as 45s, 9m, 2h9m or 3d4h; a - means
the row has no creation time.

The account columns (opt-in; the set acct names account, 7d, 7d-reset and read, and wide
holds the same four; 5h and 5h-reset are not in acct; add them by name) each carry one fact: ACCOUNT is the display name display.account_names
gives the account, else the label the role declared, else a short key; 5H% and 7D% are
the percent used, with a trailing ? once the reading is stale (the number is kept);
5H-RESET and 7D-RESET are the time to reset as +2d3h or +47m, now once past; READ is
the age of the reading. A - means no reading. Sessions on one account repeat the same
cells; nothing is summed or averaged across rows. On a cluster-set read the ACCOUNT
key folds in the cluster, so its keys differ from a single-cluster read.

SERVICE (opt-in, --columns service) is a set: RUNTIME, BACKEND, CRED, AUTHHOME and LOGIN,
which say in words which account a session spends against: harness, backend,
credential source, the account home, then the login label the role or team declared
with account_label. The backend is the one the environment resolved to, written
backend!intent where the role declared another. The home is its last element, or the
whole path where another home on the same cluster shares that element.
The label is declared, never checked against the login. Every one of these cells
is diagnostic only: nothing gates or acts on it. They are the first columns cut on a narrow terminal when
they came from rest. KEY and CLUSTER are columns too: on a cluster-set read KEY leads
the table when no column list is given, and a list decides whether it prints.
HOSTNAME is the computer the answering daemon says it runs on, - when it sends none.
CLUSTER on a one-cluster read is - by design where the address is no cluster's own: through
--socket or MARVEL_SOCKET, when no cluster is named and current_cluster is unset, and for a
named cluster with no socket or server in the client config, which is read on the default
socket. The - there does not mean the read failed.
On a terminal the default table leaves out a column that is blank in every row; in -w a column
the watch has shown stays shown while it runs. A column list is never thinned.
For a session on the operator's own login the source reads ambient:api-key+oauth-token
when those variable names were set in the tmux environment at spawn (names only, never
values); plain ambient means none were seen or the session was spawned before it was
recorded, and ambient:? means tmux could not say.
Where a role or declared account names a login home, login-dir means the names
were checked at spawn and none was seen, so the seat uses the declared home,
ambient:<kind>!login-dir means one was seen that outranks it, and login-dir:?
means marvel does not know.
login-dir is a declaration: marvel does not open that directory, and marvel get
does not ask the harness who is signed in. Claude Code's documentation
(code.claude.com/docs/en/authentication, read 2026-12-17; not tested here) ranks
these above the stored login: ANTHROPIC_AUTH_TOKEN, ANTHROPIC_API_KEY,
CLAUDE_CODE_OAUTH_TOKEN, an apiKeyHelper setting, and a cloud provider selected with
CLAUDE_CODE_USE_BEDROCK, CLAUDE_CODE_USE_VERTEX or CLAUDE_CODE_USE_FOUNDRY. It says
a settings file can set CLAUDE_CODE_OAUTH_TOKEN, and that a Claude apps gateway
sign-in is used in place of all of them. This is marvel's reading, not on the cited
page: marvel does not see what a settings file, a launch wrapper or a shell startup
file sets. Console sign-ins made without an API key are stored outside the
configuration directory, so two directories do not keep them apart.
CRED reads ? for a codex seat on an ambient source, since marvel cannot tell how
codex obtains its credential. AUTHHOME reads <name> (tmux) where a claude seat's
role and account named no home and the tmux environment held CLAUDE_CONFIG_DIR at
spawn. AUTHHOME reads ? where marvel cannot tell: tmux could not say, or the seat
was spawned before the home was recorded and its role env names none.
For a codex seat AUTHHOME is the home its auth.json is linked from (the daemon's
CODEX_HOME or ~/.codex), not the seat's private home.
Absence is not proof of no key. To list seats that inherited a key:
  marvel get sessions -o json | jq '.[] | select(.ambient_bearer // "" | test("^(api-key|auth-token|oauth-token)"))'

ACTIVE% is the share of the last 15 minutes of daemon ticks that found the seat
not quiet, under the role's activity_timeout or the cluster quiet window. It
says "not quiet", not busy: a seat in a long tool call can read low. It is a -
until the daemon has watched for the whole 15 minutes, and for a seat with no
activity channel. A seat that has not reported a context reading shows a - too, and is
left out of the --load mean. Besides a seat whose feed has not fired yet, two working
seats read - this way: a headless codex exec seat, whose stream carries spend and no
context reading; and a headless seat the daemon adopted across a restart, whose stream
marvel does not reopen, so it reads - until the seat is relaunched. A heartbeat-fed seat
keeps its last reading across a restart.

For a seat with a statusline feed, ACTIVE% is provisional: the share of the last 15
minutes the seat spent waiting on model responses (API time), read from the same
statusline totals as COST. Tool runs count as inactive, so a busy seat can read
low and a seat in a long build near 0%. The definition is still being developed. It
is a - until 15 minutes of samples exist (including the first 15 minutes after the
total drops), and a ? once the feed has been silent past the window or went silent
for over three minutes inside it, as cost_rate does. Every other seat keeps the tick
reading above, and --load averages whatever each seat shows.

TOUT is output tokens, and RATE is output tokens a second. Both fill from the token
stream of a headless seat. An interactive claude seat fills TOUT from the output
tokens in its transcript (the main file only; subagent transcripts are not counted),
and RATE stays a -. An interactive codex seat fills TOUT from the output total in
its rollout, and RATE stays a -. A seat with neither shows a - in both. A trailing +
on TOUT marks a lower bound: the sum began partway through the session, or the
reader lost its place (the file shrank or was replaced). Sorting by RATE orders the
seats that have a number; a seat showing - or ? sorts below them.

Dollars are not in TOUT or RATE. COST (opt-in, --columns cost) is Claude Code's own
running cost total for a seat with a statusline feed, as ~$4.12, or a - when the
feed never carried one. The ~ marks an estimate: it is the harness's list-price
figure, not a bill, and under a subscription it measures usage, not money. The
per-minute change in that total has no column; marvel describe session carries it
as cost_rate (~$0.11/m). It shows a - until a full quiet window of readings exists,
which includes the first window after the total drops (a restart, /clear or a new
session starts a fresh baseline), a ? once the feed has been silent past the window
or while a silence of over three minutes is inside it, and never a negative figure.

The totals line sits under the daemon header, on a terminal or with --header, and
never in a pipe or in -o json or yaml. It sums the columns shown, so --columns brings a
field back. Each field counts only the rows whose cell shows a value, and prints how
many in parentheses; a row with no value is left out and never counted as zero, and a
field no row has a value for is a -. mCPU is the sum of the seats' millicpu. RSS is the
sum of resident set sizes, which counts shared pages once per process, so it overstates
memory. TOUT, TIN, CR, CW and PROMPT are sums of the cumulative counts since each seat
started, and a trailing + means a lower bound: the count names how many rows were
partial. RATE is the sum of fresh rates only, a ? or - adding nothing, since each
seat's rate is judged under its own window; it is not a cluster rate. COST is the sum
of the seats' running estimates at list price, with the ~ the column carries; it is not
a bill and covers statusline seats only. HIT% is never summed. TOUT and COST are
separate fields and nothing converts tokens to dollars. A wide line breaks between
fields onto a second totals line. Every total is diagnostic only: nothing gates or acts
on it.

With --all-clusters or a cluster list, the one-shot read prints a summary table above the
merged sessions table instead, on a terminal or with --header: one aligned row per
cluster that answered, a TOTAL row, and a note under it for each column, for a + lower
bound, for a column that covers fewer sessions than its row, for a cluster that was
still starting and for a cluster that shares a daemon with another. A cluster that
answered gets no status line on stderr then; every other outcome keeps its line, and the
lines follow the table. The watch across clusters draws the same table and TOTAL row
without the per-column notes, and a note for each cluster that has not answered or holds
an old read. The single-cluster line is unchanged.

A trailing * on a LAST-ACTIVE or ACTIVE% value means a statusline or heartbeat reported
it, which is weaker than token flow: * reported by statusline or heartbeat,
not token flow. A value from the token stream carries no mark. On a terminal
one legend line under the header says so when a mark is on screen; piped
output keeps the mark and drops the legend. A - means never measured.

--load (get teams only) prints one row per team: SEATS running of declared,
ACTIVE% as the mean over the seats that have a reading with how many that is
("62% (4 of 5)"), and LIMITED seats. It reads the daemon you reach, one cluster.
A row follows the sessions cells' three states: a value while fresh, ? once the
daemon stopped computing it, - when it never did. A team with no seat that has a
reading prints - for ACTIVE%, never 0%. With two or more teams a last row, all teams,
sums the fresh team rows: SEATS and LIMITED are sums, and ACTIVE% is the mean over every
measured seat, not a mean of the team means. Its cell reads (measured of running): the
measured seats against the running seats of every fresh team, so a fresh team with no
measured seat adds its running seats and nothing to the mean. A stale or never-observed
team adds nothing, and the label then counts the teams, as in all teams (2 of 4) for two
fresh teams of four shown. Diagnostic only: nothing gates on it.

-o json|yaml (get team, get workspace and get sessions) prints a document instead of
the table. For get team and get workspace it is two labelled sections.
desired is the store's record after scale and similar edits; it is not the file
that was applied, and no round trip to that file is promised. observed is the
live sessions at read time and is not for re-apply. Secret-looking Env values
show as (redacted) in both.

For get sessions, -o json prints the sessions as a list. With --cluster a,b or
--all-clusters it prints one object, {"clusters": [...], "sessions": [...]}: one
record per cluster with its outcome (the names the status lines use), and the
rows of the clusters that gave rows, each with a cluster field. The exit code is
the table's. Nothing is replaced for display: a name holding control or bidi
characters, which the table draws as U+FFFD, appears as the daemon sent it, so -o output is raw: a
terminal may act on such characters, and piping it through cat -v shows them.
Secret-looking Env values show as (redacted), as in the team document.

With -w, get sessions is a live view. j and k, or the down and up arrow keys, move
the cursor. Enter opens the selected session; on a remote cluster's row it
prints the attach command and runs nothing. The status line shows the marvel
attach command for the session; i shows the tmux command behind it. To leave a
session without stopping its agent, press Ctrl-B, then d; typing exit or Ctrl-D in it stops the agent.
Inside tmux the keys differ: see marvel attach --help. The column letters listed
under ? sort, ? lists every key, q quits.`,
		Args: func(cmd *cobra.Command, args []string) error {
			// The value of a bare -w is split off once, here, and RunE reads
			// the result: a second split would see the interval already moved
			// into watchSec and leave it among the arguments.
			getArgs, watchSec = splitWatchValue(cmd.Flags().Changed("watch"), watchSec, args)
			return cobra.ExactArgs(1)(cmd, getArgs)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			watching := cmd.Flags().Changed("watch")
			args := getArgs
			kind, ok := daemonrpc.FindGetKind(args[0])
			if !ok || kind.Hidden {
				return errors.New(daemonrpc.UnknownGetKindError(args[0]))
			}
			// --load has its own refusals for -w, below, which name --load.
			if watching && !kind.Watch && !load {
				return fmt.Errorf("get %s does not support --watch; it works for %s", kind.Name, strings.Join(daemonrpc.WatchKindNames(), ", "))
			}
			names, fan, err := clusterSet(args[0], allClusters)
			if err != nil {
				return err
			}
			if fan && args[0] == "vitals" {
				return runFanOutVitals(cmd, names, output, cmd.Flags().Changed("output"), watching, columns, load)
			}
			if fan && kind.Name == "teams" {
				return runFanOutTeams(cmd, names, output, cmd.Flags().Changed("output"), columns, load)
			}
			if fan && kind.Name == "workspaces" {
				return runFanOutWorkspaces(cmd, names, output, cmd.Flags().Changed("output"), columns, load)
			}
			if fan && kind.Name == "schedules" {
				return runFanOutSchedules(cmd, names, output, cmd.Flags().Changed("output"), columns, load)
			}
			if fan {
				interval, err := time.Duration(0), error(nil)
				if watching {
					if interval, err = watchInterval(watchSec); err != nil {
						return err
					}
				}
				return runFanOutGet(cmd, names, columns, output, noTrunc, watching, interval, cmd.Flags().Changed("output"), load)
			}
			if (account != "" || cmd.Flags().Changed("since")) && args[0] != "account-readings" {
				return fmt.Errorf("--account and --since apply to get account-readings only")
			}
			if args[0] == "account-readings" {
				switch {
				case load:
					return fmt.Errorf("--load applies to get teams only")
				case columns != "":
					return fmt.Errorf("--columns applies to get sessions only")
				}
				format := ""
				if cmd.Flags().Changed("output") {
					format = output
				}
				return getAccountReadings(cmd.OutOrStdout(), account, since, format)
			}
			if args[0] == "account-logins" {
				switch {
				case load:
					return fmt.Errorf("--load applies to get teams only")
				case columns != "":
					return fmt.Errorf("--columns applies to get sessions only")
				}
				format := ""
				if cmd.Flags().Changed("output") {
					format = output
				}
				return getAccountLogins(cmd.OutOrStdout(), format)
			}
			if args[0] == "vitals" {
				switch {
				case load:
					return fmt.Errorf("--load applies to get teams only")
				case columns != "":
					return fmt.Errorf("--columns applies to get sessions only")
				}
				format := ""
				if cmd.Flags().Changed("output") {
					format = output
				}
				return getVitals(cmd.OutOrStdout(), format)
			}
			if load {
				switch {
				case args[0] != "teams" && args[0] != "team":
					return fmt.Errorf("--load applies to get teams only")
				case cmd.Flags().Changed("output"):
					return fmt.Errorf("--load and -o cannot be combined")
				case watching:
					return fmt.Errorf("--load and --watch cannot be combined")
				case columns != "":
					return fmt.Errorf("--load and --columns cannot be combined")
				}
				return getTeamLoad()
			}
			if cmd.Flags().Changed("output") {
				if watching {
					return fmt.Errorf("-o and --watch cannot be combined")
				}
				return getWithOutput(args[0], output)
			}
			sessions := args[0] == "sessions" || args[0] == "session"
			var cols []sessionColumn
			var explicit bool
			switch {
			case sessions || watching:
				var err error
				if cols, explicit, err = loadSessionColumnsSel(columns); err != nil {
					return err
				}
			case columns != "":
				return fmt.Errorf("--columns applies to get sessions only")
			}
			if watching {
				interval, err := watchInterval(watchSec)
				if err != nil {
					return err
				}
				return watchSessionsLoop(interval, cols, explicit, noTrunc)
			}
			headerText := ""
			if sessions && wantHeader(header) {
				headerText = renderHeader(collectHeader(), time.Now())
			}
			return getResources(args[0], cols, headerText, fitOptions{width: terminalWidth(), explicit: explicit, noTrunc: noTrunc})
		},
	}
	cmd.Flags().BoolVar(&allClusters, "all-clusters", false, "with get sessions, get teams, get workspaces, get schedules or get vitals: read every cluster in the client config, in parallel, each under its own 10 s timer")
	cmd.Flags().StringVar(&account, "account", "", "with get account-readings: keep the accounts whose key contains this text")
	cmd.Flags().DurationVar(&since, "since", 0, "with get account-readings: keep readings no older than this, as 1h or 90m, at least 1s (default: every reading held)")
	cmd.Flags().BoolVar(&load, "load", false, "with get teams: one row per team with seats, mean ACTIVE% and limited seats")
	cmd.Flags().BoolVar(&noTrunc, "no-trunc", false, "print RUNTIME and WORKDIR in full instead of cutting them to fit")
	f := cmd.Flags().VarPF(newOptionalString(&watchSec), "watch", "w", "watch sessions (optional: seconds, default 2)")
	f.NoOptDefVal = bareWatch
	cmd.Flags().StringVar(&columns, "columns", "",
		"sessions columns, comma-separated and in order (overrides display.session_columns); names: "+validColumnNames())
	cmd.Flags().BoolVar(&header, "header", false,
		"print the daemon header above the sessions table even when stdout is not a terminal")
	cmd.Flags().StringVarP(&output, "output", "o", "", "print get team or get workspace as json or yaml (desired and observed sections), get budgets as a list of rows with resets_at and reading_age_seconds, or get sessions as json or yaml (a list; with a cluster set, {clusters, sessions})")
	return cmd
}

// bareWatch is what the watch flag holds when it is given without a value. It
// is not empty because pflag reads an empty NoOptDefVal as "a value is
// required", which is what made a bare -w fail.
const bareWatch = "default"

// defaultWatchInterval is the poll interval of a bare -w.
const defaultWatchInterval = 2 * time.Second

// watchInterval turns the --watch flag's value into the poll interval.
func watchInterval(v string) (time.Duration, error) {
	if v == "" || v == bareWatch {
		return defaultWatchInterval, nil
	}
	secs, err := strconv.Atoi(v)
	if err != nil || secs < 1 {
		return 0, fmt.Errorf("invalid watch interval: %s", v)
	}
	return time.Duration(secs) * time.Second, nil
}

// splitWatchValue keeps "-w 5" meaning five seconds. A flag whose value is
// optional only takes a value written as -w=5, so after a bare -w the 5 lands
// among the positional arguments. When the flag was given bare and exactly one
// of two arguments is an integer, that argument is the interval (watchInterval
// refuses one below 1) and the other is the resource type. Resource types are never numbers, so nothing
// else is taken.
func splitWatchValue(watching bool, cur string, args []string) ([]string, string) {
	if !watching || cur != bareWatch || len(args) != 2 {
		return args, cur
	}
	for i, a := range args {
		if _, err := strconv.Atoi(a); err == nil {
			return []string{args[1-i]}, a
		}
	}
	return args, cur
}

// optionalString implements pflag.Value for a flag with an optional value.
type optionalString struct {
	val *string
}

func newOptionalString(p *string) *optionalString { return &optionalString{val: p} }
func (o *optionalString) String() string          { return *o.val }
func (o *optionalString) Set(s string) error      { *o.val = s; return nil }
func (o *optionalString) Type() string            { return "seconds" }

func getResources(resourceType string, cols []sessionColumn, header string, fit fitOptions) error {
	params, _ := json.Marshal(getRequest(resourceType, wantsComposer(cols)))
	resp, cluster, err := sendTimedNamed(daemonrpc.Request{
		Method: "get",
		Params: params,
	})
	if err != nil {
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("%s", resp.Error)
	}

	switch resourceType {
	case "sessions", "session":
		return printSessions(resp.Result, resp.DaemonHost, cluster, cols, header, fit)
	case "teams", "team":
		return printTeams(resp.Result)
	case "workspaces", "workspace":
		return printWorkspaces(resp.Result)
	case "endpoints", "endpoint":
		return printEndpoints(resp.Result)
	case "policies", "policy":
		return printPolicies(resp.Result)
	case "credentials", "credential":
		return printCredentials(resp.Result)
	case "budgets", "budget":
		return printBudgets(resp.Result)
	case "failovers", "failover":
		return printFailovers(resp.Result)
	case "schedules", "schedule":
		return printSchedules(resp.Result)
	case "register", "registers":
		// A table for register is a later ticket (aae-orc-isz15); until then
		// it prints the rows as the daemon sent them.
		fmt.Println(string(resp.Result))
		return nil
	default:
		return fmt.Errorf("get %s: no printer for this kind", resourceType)
	}
}

// planCmd is the read-only preview surface (aae-orc-nrk1): it prints the
// convergence delta the next reconcile tick would enact without spawning or
// deleting anything. It is both an operator preview and a spawn-free way to
// exercise the convergence decision in dev/test.
func planCmd() *cobra.Command {
	var (
		file            string
		prune, detailed bool
	)
	cmd := &cobra.Command{
		Use:   "plan [workspace/team]",
		Short: "Preview the convergence delta per team without spawning (dry run)",
		Long: `Print the plan the next reconcile tick would enact: desired vs alive
replica counts, sessions that would spawn, sessions that would scale down, and
any hold (crash-loop backoff or admission refusal), computed without applying
it. No session is spawned or deleted, so this is a spawn-free way to inspect
what the daemon is about to do.

With no argument every team is shown. An optional workspace/team narrows the
preview; a bare name matches that workspace or that team.

Teams mid-shift are omitted: their convergence runs at shift-aware
generations, which this steady-state preview does not model.

With -f <manifest> --prune it instead previews what marvel work --prune would
delete for that file, and why every other team is kept. It writes nothing
(docs/design/work-prune.md section 4).`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch {
			case file != "" && !prune:
				return fmt.Errorf("marvel plan -f needs --prune: the full manifest plan is not built yet (aae-orc-qawkf)")
			case prune && file == "":
				return fmt.Errorf("--prune needs -f <manifest>")
			case file != "" && len(args) > 0:
				return fmt.Errorf("marvel plan -f takes no workspace/team argument; the manifest names its teams")
			case prune:
				return planPrune(cmd, file, detailed)
			}
			filter := ""
			if len(args) == 1 {
				filter = args[0]
			}
			return planConvergence(filter)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "the manifest to plan (with --prune)")
	cmd.Flags().BoolVar(&prune, "prune", false, "preview what marvel work --prune would delete for -f <manifest>")
	cmd.Flags().BoolVar(&detailed, "detailed-exitcode", false, "with --prune, exit 2 when something would be deleted")
	return cmd
}

func planConvergence(filter string) error {
	resp, err := send(daemonrpc.Request{Method: "plan"})
	if err != nil {
		return err
	}
	if resp.Error != "" {
		return fmt.Errorf("%s", resp.Error)
	}
	var result struct {
		Plans []team.RolePlan `json:"plans"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return fmt.Errorf("parse plan: %w", err)
	}
	out, err := planOutput(result.Plans, filter)
	if err != nil {
		return err
	}
	fmt.Print(out)
	return nil
}

// planOutput is what `marvel plan [filter]` prints for the daemon's plans.
//
// A filter that matches nothing while the plan has teams is an error: the
// empty-table sentence would state something false about the cluster. With no
// teams in the plan at all, the sentence is true and stays.
func planOutput(plans []team.RolePlan, filter string) (string, error) {
	if filter != "" && len(plans) > 0 {
		matched := filterPlans(plans, filter)
		if len(matched) == 0 {
			return "", planFilterMiss(plans, filter)
		}
		plans = matched
	}
	return renderPlanTable(plans), nil
}

// planFilterMiss names the filter and the teams the plan does have. The
// daemon's plan leaves out a team in the middle of a shift, so the message
// cannot say the named team does not exist.
func planFilterMiss(plans []team.RolePlan, filter string) error {
	var keys []string
	for _, p := range plans {
		keys = append(keys, p.Workspace+"/"+p.Team)
	}
	slices.Sort(keys)
	msg := fmt.Sprintf("no team in the plan matches %q (a team mid-shift is not listed); teams in the plan: %s",
		filter, strings.Join(slices.Compact(keys), ", "))
	if looksLikePath(filter) {
		msg += "\nmarvel plan takes a workspace/team filter, not a file; marvel work <manifest.toml> is the command that takes a manifest"
	}
	return errors.New(msg)
}

// looksLikePath reports whether a plan filter was probably meant as a file. A
// team key has at most one slash and no leading dot, slash or tilde.
func looksLikePath(filter string) bool {
	switch {
	case strings.HasPrefix(filter, "/"), strings.HasPrefix(filter, "."), strings.HasPrefix(filter, "~"):
		return true
	case strings.Count(filter, "/") > 1:
		return true
	}
	ext := filepath.Ext(filter)
	return ext == ".toml" || ext == ".yaml" || ext == ".yml"
}

// filterPlans narrows a preview to a single workspace/team key. A key with a
// slash matches workspace and team exactly (the form Team.Key() prints); a
// bare token matches either the workspace or the team, so `marvel plan api`
// finds team api in any workspace.
func filterPlans(plans []team.RolePlan, filter string) []team.RolePlan {
	ws, tm, hasSlash := strings.Cut(filter, "/")
	var out []team.RolePlan
	for _, p := range plans {
		match := p.Workspace == filter || p.Team == filter
		if hasSlash {
			match = p.Workspace == ws && p.Team == tm
		}
		if match {
			out = append(out, p)
		}
	}
	return out
}

// renderPlanTable is the pure renderer for `marvel plan`, split out for the
// same reason renderSessionTable and renderBudgetTable are: the table's
// content and its empty-case wording are worth asserting without a daemon.
// Rows are sorted workspace, team, role for a deterministic preview, and a
// summary footer counts the verbs.
func renderPlanTable(plans []team.RolePlan) string {
	if len(plans) == 0 {
		return "no teams to plan (none declared, or all mid-shift)\n"
	}
	sorted := make([]team.RolePlan, len(plans))
	copy(sorted, plans)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Workspace != sorted[j].Workspace {
			return sorted[i].Workspace < sorted[j].Workspace
		}
		if sorted[i].Team != sorted[j].Team {
			return sorted[i].Team < sorted[j].Team
		}
		return sorted[i].Role < sorted[j].Role
	})

	var spawn, scaleDown, hold, steady int
	var tally undrawTally
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "WORKSPACE\tTEAM\tROLE\tGEN\tDESIRED\tACTUAL\tACTION\tSPAWN\tSCALE-DOWN\tHOLD\n")
	for _, p := range sorted {
		holdCell := p.HoldDetail
		if holdCell == "" {
			holdCell = "-"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%s\t%d\t%d\t%s\n",
			tally.key(p.Workspace), tally.key(p.Team), tally.draw(p.Role), p.Generation, p.Desired, p.Actual,
			p.Action, p.Spawn, len(p.Delete), tally.draw(holdCell))
		switch p.Action {
		case team.RoleSpawn:
			spawn++
		case team.RoleScaleDown:
			scaleDown++
		case team.RoleHold:
			hold++
		default:
			steady++
		}
	}
	_ = w.Flush()
	_, _ = fmt.Fprintf(&buf, "\n%d role(s): %d spawn, %d scale-down, %d hold, %d steady\n",
		len(sorted), spawn, scaleDown, hold, steady)
	return buf.String() + tally.line()
}

func describeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "describe <resource-type> <name> | describe daemon",
		Short: "Show detailed information about a resource, or the daemon that answers",
		Args:  describeArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == "daemon" {
				return describeDaemon(cmd.OutOrStdout())
			}
			params, _ := json.Marshal(map[string]string{
				"resource_type": args[0],
				"name":          args[1],
			})
			resp, err := sendTimed(daemonrpc.Request{
				Method: "describe",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}

			// A session with a stamp later than the client's clock allows
			// gains a clock_skew list that says why its cells read ?.
			result := resp.Result
			if args[0] == "session" || args[0] == "sessions" {
				marked, err := withClockSkew(result, lastActiveClock(), clockTolerance)
				if err != nil {
					return err
				}
				result = marked
				if result, err = withCostRate(result, rateClock()); err != nil {
					return err
				}
				if result, err = withTokenSource(result); err != nil {
					return err
				}
				if result, err = withSecretRepairs(result); err != nil {
					return err
				}
				if args[0] == "session" {
					if result, err = withBlockedSources(result); err != nil {
						return err
					}
				}
			}

			// Pretty print JSON.
			var v any
			_ = json.Unmarshal(result, &v)
			out, _ := json.MarshalIndent(v, "", "  ")
			fmt.Println(string(out))
			return nil
		},
	}
}

// credentialCmd is the operator surface for bus credentials (brief 9 S2, S3).
// put, list, and delete are reachable by a credential-push key; get is admin
// only. get --reveal returns the value, and the daemon serves it only on the
// local unix socket, never through the mrvl:// tunnel (brief 9 S3).
func credentialCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "credential",
		Short: "Manage bus credentials the daemon holds (transient, never persisted)",
	}

	var kind, audience, binding, valueFile string
	put := &cobra.Command{
		Use:   "put <name>",
		Short: "Push a bus credential to the daemon (value from --value-file, or - for stdin)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if valueFile == "" {
				return fmt.Errorf("--value-file is required (use - to read the value from stdin)")
			}
			var value []byte
			var err error
			if valueFile == "-" {
				value, err = io.ReadAll(os.Stdin)
			} else {
				value, err = os.ReadFile(valueFile)
			}
			if err != nil {
				return fmt.Errorf("read value: %w", err)
			}
			// A seed file usually ends in a newline; trim surrounding whitespace.
			value = bytes.TrimSpace(value)
			if len(value) == 0 {
				return fmt.Errorf("credential value is empty")
			}
			params, _ := json.Marshal(map[string]any{
				"name":     args[0],
				"kind":     kind,
				"audience": audience,
				"binding":  binding,
				"value":    value,
			})
			resp, err := send(daemonrpc.Request{Method: "credential.put", Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			fmt.Printf("credential %q stored, %d bytes sent\n", args[0], len(value))
			return nil
		},
	}
	put.Flags().StringVar(&kind, "kind", string(api.CredentialNATSNKeySeed), "credential kind")
	put.Flags().StringVar(&audience, "audience", "", "who the credential is for (for example the hub or a cluster)")
	put.Flags().StringVar(&binding, "binding", "", "display of the hub grant this credential carries")
	put.Flags().StringVar(&valueFile, "value-file", "", "file holding the credential value, or - for stdin (required)")
	cmd.AddCommand(put)

	var reveal bool
	get := &cobra.Command{
		Use:   "get <name>",
		Short: "Show a credential's metadata, or its value with --reveal (local socket only, and only when this cluster's config entry sets allow_credential_reveal: true)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]string{"name": args[0]})
			if reveal {
				resp, err := send(daemonrpc.Request{Method: "credential.reveal", Params: params})
				if err != nil {
					return err
				}
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				var rv struct {
					Value []byte `json:"value"`
				}
				if err := json.Unmarshal(resp.Result, &rv); err != nil {
					return fmt.Errorf("decode reveal: %w", err)
				}
				// Raw bytes, no added newline, so `$(marvel credential get x
				// --reveal)` captures the value exactly.
				_, err = os.Stdout.Write(rv.Value)
				return err
			}
			resp, err := send(daemonrpc.Request{Method: "credential.get", Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			var v any
			_ = json.Unmarshal(resp.Result, &v)
			out, _ := json.MarshalIndent(v, "", "  ")
			fmt.Println(string(out))
			return nil
		},
	}
	get.Flags().BoolVar(&reveal, "reveal", false, "print the secret value to stdout (served only on the local unix socket)")
	cmd.AddCommand(get)

	list := &cobra.Command{
		Use:   "list",
		Short: "List credentials (metadata only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := send(daemonrpc.Request{Method: "credential.list"})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			return printCredentials(resp.Result)
		},
	}
	cmd.AddCommand(list)

	del := &cobra.Command{
		Use:     "delete <name>",
		Aliases: []string{"rm"},
		Short:   "Delete a credential (its value is zeroed)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]string{"name": args[0]})
			resp, err := send(daemonrpc.Request{Method: "credential.delete", Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			fmt.Printf("credential %q deleted\n", args[0])
			return nil
		},
	}
	cmd.AddCommand(del)

	return cmd
}

func deleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <resource-type> <name>",
		Short: "Delete a resource",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]string{
				"resource_type": args[0],
				"name":          args[1],
			})
			resp, err := send(daemonrpc.Request{
				Method: "delete",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			fmt.Printf("%s/%s deleted%s\n", args[0], args[1], actedOn())
			return nil
		},
	}
}

func scaleCmd() *cobra.Command {
	var replicas int
	var role string
	cmd := &cobra.Command{
		Use:   "scale <workspace/team>",
		Short: "Scale a team role to N replicas",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]any{
				"team_key": args[0],
				"role":     role,
				"replicas": replicas,
			})
			resp, err := send(daemonrpc.Request{
				Method: "scale",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			fmt.Print(strings.Replace(scaledLines(args[0], role, replicas, resp.Result), "\n", actedOn()+"\n", 1))
			return nil
		},
	}
	cmd.Flags().IntVar(&replicas, "replicas", 1, "desired replica count")
	cmd.Flags().StringVar(&role, "role", "", "role to scale (required)")
	return cmd
}

// scaledLines is what scale prints: the change, then the hold line when the
// team is hibernated and nothing started.
func scaledLines(team, role string, replicas int, result json.RawMessage) string {
	out := fmt.Sprintf("team/%s role/%s scaled to %d replicas\n", team, role, replicas)
	var scaled struct {
		Held string `json:"held"`
	}
	_ = json.Unmarshal(result, &scaled)
	if scaled.Held != "" {
		out += scaled.Held + "\n"
	}
	return out
}

// heldLines is one hold line per hibernated team an apply touched.
func heldLines(teams []string, line string) string {
	var b strings.Builder
	for _, k := range teams {
		fmt.Fprintf(&b, "team/%s %s\n", k, line)
	}
	return b.String()
}

func convergeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "converge [workspace/team]",
		Short: "Release a team (or all teams) from the start-line hold and converge to desired",
		Long: "By default a daemon holds each team at the start line: it adopts surviving\n" +
			"panes but does not spawn toward a team's desired replica count until told to.\n" +
			"converge is that go-line. With no argument it converges every team; with a\n" +
			"workspace/team it converges just that one.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var teamKey string
			if len(args) == 1 {
				teamKey = args[0]
			}
			params, _ := json.Marshal(map[string]any{"team_key": teamKey})
			resp, err := send(daemonrpc.Request{Method: "converge", Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			var result struct {
				Posture string `json:"posture"`
				Teams   []string
				Roles   []struct {
					Team    string
					Role    string
					Action  string
					Spawn   int
					Desired int
					Actual  int
				}
			}
			_ = json.Unmarshal(resp.Result, &result)
			if len(result.Teams) == 0 {
				fmt.Println("no teams to converge")
				return nil
			}
			fmt.Printf("posture set to %q for %d team(s)\n", result.Posture, len(result.Teams))
			for _, r := range result.Roles {
				if r.Spawn > 0 {
					fmt.Printf("  %s role/%s: spawning %d (%d/%d)\n", r.Team, r.Role, r.Spawn, r.Actual, r.Desired)
				} else {
					fmt.Printf("  %s role/%s: %s (%d/%d)\n", r.Team, r.Role, r.Action, r.Actual, r.Desired)
				}
			}
			return nil
		},
	}
	return cmd
}

func runCmd() *cobra.Command {
	var workspace, team, role, script, workdir string
	var mode, promptFile, name, task string
	var envs []string
	var experimental bool
	cmd := &cobra.Command{
		Use:   "run <command> [args...]",
		Short: "Run a one-off agent session",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, f := range []string{"mode", "prompt-file", "env", "name"} {
				if cmd.Flags().Changed(f) {
					if err := requireExperimental(experimental, "--"+f); err != nil {
						return err
					}
				}
			}
			envMap, err := parseRunEnv(envs)
			if err != nil {
				return err
			}
			var prompt string
			if promptFile != "" {
				b, rerr := os.ReadFile(promptFile)
				if rerr != nil {
					return fmt.Errorf("read --prompt-file: %w", rerr)
				}
				prompt = string(b)
			}
			dir, isDefault, err := runWorkdir(workdir, cmd.Flags().Changed("workdir"), os.Getwd)
			if err != nil {
				return err
			}
			params, _ := json.Marshal(map[string]any{
				"workspace":       workspace,
				"team":            team,
				"role":            role,
				"runtime_command": args[0],
				"runtime_args":    args[1:],
				"script":          script,
				"workdir":         dir,
				"workdir_default": isDefault,
				"mode":            mode,
				"prompt":          prompt,
				"env":             envMap,
				"name":            name,
				"task":            task,
			})
			resp, err := send(daemonrpc.Request{
				Method: "run",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			printRunResult(cmd.OutOrStdout(), cmd.ErrOrStderr(), resp.Result)
			return nil
		},
	}
	cmd.Flags().StringVar(&workspace, "workspace", "default", "workspace name")
	cmd.Flags().StringVar(&workdir, "workdir", "", "directory the session runs in; default the current directory")
	cmd.Flags().StringVar(&team, "team", "adhoc", "team name")
	cmd.Flags().StringVar(&role, "role", "adhoc", "role name")
	cmd.Flags().StringVar(&script, "script", "", "Lua script path")
	cmd.Flags().StringVar(&mode, "mode", "", "launch mode: headless (experimental)")
	cmd.Flags().StringVar(&promptFile, "prompt-file", "", "file holding the prompt a headless run carries (experimental)")
	cmd.Flags().StringArrayVar(&envs, "env", nil, "KEY=VALUE for the session environment, repeatable (experimental)")
	cmd.Flags().StringVar(&name, "name", "", "session name, so the key is workspace/name; a reused name is refused (experimental)")
	cmd.Flags().StringVar(&task, "task", "", "the bd ticket or ask the session works on (its id, no spaces, up to 128 characters); the fleet's form of a2a.task.id, shown in get sessions -o json and carried in the session's events")
	cmd.Flags().BoolVar(&experimental, "experimental", false, "allow the experimental flags above")
	return cmd
}

// parseRunEnv turns repeated --env KEY=VALUE into a map. The value is
// everything after the first =.
func parseRunEnv(envs []string) (map[string]string, error) {
	if len(envs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(envs))
	for _, e := range envs {
		k, v, ok := strings.Cut(e, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--env %q: want KEY=VALUE", e)
		}
		out[k] = v
	}
	return out, nil
}

func killCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "kill <session-key>",
		Short: "Kill a session (alias for delete session)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]string{
				"resource_type": "session",
				"name":          args[0],
			})
			resp, err := send(daemonrpc.Request{
				Method: "delete",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			fmt.Printf("session/%s killed%s\n", args[0], actedOn())
			return nil
		},
	}
}

func shiftCmd() *cobra.Command {
	var role, session string
	var noHandoff bool
	cmd := &cobra.Command{
		Use:   "shift <workspace/team>",
		Short: "Initiate a rolling shift for a team",
		Long: `Initiate a rolling shift for a team.

A role that declares a handoff (shift.handoff and shift.handoff_marker) is asked
for it first: the seat is sent a notice, marvel waits up to handoff_window for
the marker, and the shift starts when it arrives. If the window ends without it,
the seat keeps running and marvel emits team.shift-handoff-missing; run the shift
again with --no-handoff to proceed without one. A shift of the whole team that
covers such a role is refused until you name the role with --role or pass
--no-handoff. A role that declares no handoff shifts at once.

With --session <key>, only that one seat is replaced: a successor starts at the
seat's own generation, and the seat is deleted once the successor is ready. Its
siblings keep running and the team's generation does not change. A role that
declares a handoff is asked for it first, as above. --session and --role are
exclusive.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]any{
				"team_key":   args[0],
				"role":       role,
				"session":    session,
				"no_handoff": noHandoff,
			})
			resp, err := send(daemonrpc.Request{
				Method: "shift",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			var out struct {
				Status string `json:"status"`
			}
			_ = json.Unmarshal(resp.Result, &out)
			if session != "" {
				if out.Status == "handoff_requested" {
					fmt.Printf("handoff requested from session/%s; the replacement starts when the seat writes it (marvel shift %s --session %s --no-handoff replaces it without one)%s\n",
						session, args[0], session, actedOn())
					return nil
				}
				fmt.Printf("replacement started for session/%s%s\n", session, actedOn())
				return nil
			}
			if out.Status == "handoff_requested" {
				fmt.Printf("handoff requested from team/%s role/%s; the shift starts when the seat writes it (marvel shift %s --role %s --no-handoff shifts without one)%s\n",
					args[0], role, args[0], role, actedOn())
				return nil
			}
			if role != "" {
				fmt.Printf("shift initiated for team/%s role/%s%s\n", args[0], role, actedOn())
			} else {
				fmt.Printf("shift initiated for team/%s (all roles)%s\n", args[0], actedOn())
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "shift only this role (default: all roles)")
	cmd.Flags().StringVar(&session, "session", "", "replace only this session, leaving its siblings running (excludes --role)")
	cmd.Flags().BoolVar(&noHandoff, "no-handoff", false, "shift without asking a role that declares a handoff for it")
	return cmd
}

func resetHealthCmd() *cobra.Command {
	var role string
	cmd := &cobra.Command{
		Use:   "reset-health <workspace/team>",
		Short: "Clear a role's crash-loop restart count and backoff without deleting the team",
		Long: `Clear a role's accumulated crash-loop state.

A role's RestartCount only ever climbs and drives the backoff window for its
next crash, so a long-lived healthy role that crashed a few times long ago
still gets a lifetime-sized backoff the next time it fails. Success-based decay
resets the count automatically after a role has run healthy for a while; this
verb is the operator override for when you know a role is fine now.

It is also the only way to thaw a role frozen by max_restarts saturation or
restart_policy=never, short of deleting and re-applying the whole team.

It also releases a role held after a refused library check, so the next start
checks the libraries again.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]any{
				"team_key": args[0],
				"role":     role,
			})
			resp, err := send(daemonrpc.Request{
				Method: "reset-health",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			var res struct {
				Cleared bool `json:"cleared"`
			}
			_ = json.Unmarshal(resp.Result, &res)
			if res.Cleared {
				fmt.Printf("reset health for team/%s role/%s\n", args[0], role)
			} else {
				fmt.Printf("no crash-loop state for team/%s role/%s (nothing to reset)\n", args[0], role)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "role to reset (required)")
	_ = cmd.MarkFlagRequired("role")
	return cmd
}

func injectCmd() *cobra.Command {
	var literal, enter, verify, clearDraft, allowBareDigit, ring bool
	var settle time.Duration
	var keys []string
	cmd := &cobra.Command{
		Use:   "inject <session-key> [text]",
		Short: "Send keystrokes to a session's pane (executive privilege)",
		Long: `Send keystrokes to a session's pane.

Text is sent literally by default, so a tmux key name given as text types the
characters rather than pressing the key. Use --key for a control key:

  marvel inject <session-key> --key Enter        press Enter
  marvel inject <session-key> '' --enter         submit an existing draft
  marvel inject <session-key> 'hello' --key Enter   type, then press Enter

A codex seat is checked before any input: while it shows its "Update available"
menu, where one Enter or a newline runs the vendor's installer, the inject is
refused and nothing is typed. Escape alone is delivered, and skips the update
once (marvel#477).

--verify reads the composer after the keys went in (a nudge to repaint, a
settle, a capture) and says whether the effect was seen: submitted text should
leave the composer empty or the harness mid-turn, staged text should leave it
holding the text. It prints "confirmed" or exits non-zero with the composer
state ("unconfirmed"), and the daemon records session.inject-unconfirmed. A
harness without a reader reads "unknown", which never confirms, and a shell in
the foreground reads "shell" (no harness is running).

--clear discards a staged draft before the text is sent, with one C-c, and only
when a reader sees text in an idle composer. That works for claude today
(measured on 2.1.288), and only for a draft beside a finished turn's done line:
a pane whose reply has scrolled off carries no marker that shows it idle, so it
reads unknown. It is refused, with nothing typed, whenever the composer reads
empty (C-c would arm the exit prompt), mid-turn or streaming (C-c would
interrupt the turn), or unknown, and for codex and opencode, which exit on C-c
at an empty composer and have no reader that can see a draft yet.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var text string
			hasText := len(args) == 2
			if hasText {
				text = args[1]
			}
			steps, err := resolveInject(text, hasText, keys, literal, enter, cmd.Flags().Changed("literal"))
			if err != nil {
				return err
			}
			steps = applyInjectOptions(steps, verify, clearDraft, settle)
			steps = withAllowBareDigit(steps, allowBareDigit)
			steps, err = withRing(steps, ring, hasText)
			if err != nil {
				return err
			}
			var unconfirmed error
			for _, step := range steps {
				params, _ := json.Marshal(injectRequestParams(args[0], step))
				resp, err := send(daemonrpc.Request{
					Method: "inject",
					Params: params,
				})
				if err != nil {
					return err
				}
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				if step.Verify {
					unconfirmed = unconfirmedError(args[0], resp.Result)
					fmt.Fprintln(os.Stderr, verifyLine(resp.Result))
				}
			}
			fmt.Println(describeInject(args[0], steps) + actedOn())
			return unconfirmed
		},
	}
	cmd.Flags().BoolVar(&verify, "verify", false, "read the composer afterwards and exit non-zero if the effect was not seen")
	cmd.Flags().BoolVar(&allowBareDigit, "allow-bare-digit", false, "send a bare 1, 2 or 3 to a claude pane that might be showing a usage-limit menu (it never answers a menu marvel can see)")
	cmd.Flags().BoolVar(&ring, "ring", false, "mark this inject as a ring: write the seat's ring claim first, and be refused while another ring holds it")
	cmd.Flags().BoolVar(&clearDraft, "clear", false, "clear a staged draft first (refused wherever no reader can vouch for it)")
	cmd.Flags().DurationVar(&settle, "settle", 0, "with --verify or --clear, how long to wait for a redraw (default is the repaint default)")
	cmd.Flags().BoolVarP(&literal, "literal", "l", true, "send keys literally (no special key interpretation)")
	cmd.Flags().BoolVarP(&enter, "enter", "e", false, "append Enter keystroke after text")
	cmd.Flags().StringArrayVarP(&keys, "key", "k", nil, "press a tmux key by name (Enter, Escape, C-c); repeatable, never sent as literal text")
	return cmd
}

// captureOpts are the capture command's flags as given.
type captureOpts struct {
	start, end         int
	startSet, endSet   bool
	repaint, settleSet bool
	escapes, composer  bool
	settle             time.Duration
}

// captureRequest builds the capture RPC's params. Only the bounds actually
// given are sent: a defaulted end of 0 would pin the span to the TOP visible
// line (marvel#114).
func captureRequest(key string, o captureOpts) map[string]any {
	p := map[string]any{"session_key": key}
	if o.startSet {
		p["start"] = o.start
	}
	if o.endSet {
		p["end"] = o.end
	}
	if o.repaint {
		p["repaint"] = true
	}
	// --settle holds the one nudge, which --composer also makes.
	if (o.repaint || o.composer) && o.settleSet {
		p["settle_ms"] = o.settle.Milliseconds()
	}
	if o.escapes {
		p["escapes"] = true
	}
	if o.composer {
		p["composer"] = true
	}
	return p
}

// writeCaptureNotes writes the capture result's side reports to w, which is
// stderr: the repaint status, the composer state, and nothing on stdout.
func writeCaptureNotes(w io.Writer, result map[string]string) {
	if status := result["repaint"]; status != "" {
		if target := result["repaint_target"]; target != "" {
			status += " (foreground: " + target + ")"
		}
		_, _ = fmt.Fprintf(w, "repaint: %s\n", status)
	}
	if state := result["composer"]; state != "" {
		if cerr := result["composer_error"]; cerr != "" {
			state += " (" + cerr + ")"
		}
		_, _ = fmt.Fprintf(w, "composer: %s\n", state)
	}
	// The daemon sets this only for a plain capture. stdout is unchanged; this
	// is the one line that says what the plain form dropped (marvel#941).
	if result["dim_removed"] == "true" {
		_, _ = fmt.Fprintln(w, "capture: dim text removed; use -e or --composer to tell a suggestion from a draft")
	}
}

func captureCmd() *cobra.Command {
	var start, end int
	var repaint, escapes, composerState bool
	var settle time.Duration
	cmd := &cobra.Command{
		Use:   "capture <session-key>",
		Short: "Capture a session's pane content",
		Long: `Capture a session's pane content.

Without flags, captures the visible area. -S with a negative value reaches
into scrollback; an omitted -E defaults to the bottom of the visible area.

Full-screen TUI harnesses (interactive claude and friends) run on the tmux
alternate screen, which has no scrollback, so captures of those sessions cap
at the visible screen regardless of -S.

A capture is what the program last painted, not necessarily what is on its
screen now: a TUI may repaint only on input or on a resize. --repaint asks the
program to redraw first: marvel widens the pane's own terminal by one column,
holds for --settle, puts the size back, waits --settle again, and then reads.
The programs repaint on a change of size, not on a bare SIGWINCH, and nothing is
signalled by process id or changed in tmux. It reports "repaint: signalled"
(the size was nudged), "repaint: signalled, restore skipped: size changed
underneath" (something else resized the pane meanwhile, so the original size
was left alone) or "repaint: unavailable: <reason>" on stderr, with the name of
the foreground program. A nudge is not a redraw seen: whether a given harness
repaints is its own behavior (measured for claude, codex and opencode; not for
others). A seat sitting at a shell prompt has nothing to repaint; the result
names the shell. A failed repaint never fails the capture.

-e/--escapes keeps the pane's escape sequences (tmux capture-pane -e), byte for
byte on stdout, so text drawn dim, such as a composer suggestion, can be told
from a typed draft. --composer reports the composer state marvel's own reader
gives the session ("composer: empty", "holds_text", "mid_turn", "unknown", ...)
on stderr. It types nothing. It nudges the pane's size once (with or without
--repaint), because the reader repaints before it reads; --settle applies to
that one nudge. The state is read from a capture in the reader's mode (escapes
for claude). With --escapes the content is that same capture, so content and
state cannot disagree. Without --escapes on claude the plain content is a
second capture taken straight after, and the two can differ if the pane changed
between them. A runtime with no reader reads unknown.

A plain capture drops dim text's attribute. When it did, it writes one line to
stderr ("capture: dim text removed; ...") and leaves stdout as it was; -e and
--composer carry no such line, since they already answer the question. The line
comes from a second read of the pane taken straight after the plain one, so a
pane that changed between the two reads can give a line with no dim text in
what you got, or miss one. Treat it as a hint to ask with -e, not as a verdict.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := captureRequest(args[0], captureOpts{
				start: start, end: end,
				startSet: cmd.Flags().Changed("start"), endSet: cmd.Flags().Changed("end"),
				repaint: repaint, settle: settle, settleSet: cmd.Flags().Changed("settle"),
				escapes: escapes, composer: composerState,
			})
			params, _ := json.Marshal(p)
			resp, err := send(daemonrpc.Request{
				Method: "capture",
				Params: params,
			})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}

			var result map[string]string
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				return fmt.Errorf("parse result: %w", err)
			}
			fmt.Print(result["content"])
			writeCaptureNotes(os.Stderr, result)
			return nil
		},
	}
	cmd.Flags().IntVarP(&start, "start", "S", 0, "start line (negative for scrollback; default top of visible)")
	cmd.Flags().IntVarP(&end, "end", "E", 0, "end line (default bottom of visible)")
	cmd.Flags().BoolVar(&repaint, "repaint", false, "ask the program to redraw first (widen the pane one column and restore it), then read")
	cmd.Flags().DurationVar(&settle, "settle", 300*time.Millisecond, "with --repaint or --composer, how long to wait for the redraw before reading")
	cmd.Flags().BoolVarP(&escapes, "escapes", "e", false, "keep the pane's escape sequences (dim text, colours), byte for byte")
	cmd.Flags().BoolVar(&composerState, "composer", false, "also report the composer state marvel's reader gives (types nothing; nudges the pane's size)")
	return cmd
}

func versionCmd() *cobra.Command {
	var capabilities, asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print marvel version and channel",
		Run: func(cmd *cobra.Command, args []string) {
			if capabilities {
				// Local only: no daemon is dialed. The departing daemon asks the
				// binary it is about to exec whether it can read the credential
				// handoff (aae-orc-4h9xp).
				if asJSON {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "{\"reexec_handoff\":%d}\n", daemon.ReexecHandoffFormat)
				} else {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "reexec_handoff: %d\n", daemon.ReexecHandoffFormat)
				}
				return
			}
			versionReport(cmd.OutOrStdout(), thisBuild(),
				func() (*daemon.BuildInfo, error) {
					return boundedQuery(versionQueryTimeout, queryDaemonBuild)
				})
		},
	}
	cmd.Flags().BoolVar(&capabilities, "capabilities", false, "print what this binary can do for a daemon that execs into it, and exit (local; no daemon is asked)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "with --capabilities, print one JSON object")
	return cmd
}

// runUpgrade is the install step of marvel upgrade. A variable so a test can
// prove a refusal comes before it, without ever reaching the network or the
// running binary.
var runUpgrade = upgrade.Run

func upgradeCmd() *cobra.Command {
	var targetVersion string
	var reexecDaemon bool
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade marvel to the latest version",
		Long: `Upgrade marvel to the latest version.

If installed via Homebrew, delegates to brew upgrade. Homebrew installs only
the tap's current formula, so --version is refused there unless it names that
build. Otherwise downloads the latest release from GitHub; --version takes an
exact release tag and nothing else. A dev build is not upgraded. A direct
download is checked against the release's checksums.txt when it publishes
one, and the build it replaces is kept under the marvel home in versions/.

A direct download carries marvel alone. When a marvel-simulator on PATH is
then a different build from the marvel just installed, upgrade prints one
note; it downloads nothing. A Homebrew install replaces both programs.

This replaces the binary on disk. A running daemon keeps executing the
old image until it restarts. Pass --daemon to tell the running daemon to
re-exec in place after the install, adopting its live panes so agents
keep running (see 'marvel daemon reexec'). The daemon is re-executed only
when the installed binary actually changed.

A failed brew upgrade, and a binary owned by a system package manager,
exit non-zero. --daemon is refused, before anything is upgraded, on a
Homebrew install on Linux, where the daemon cannot re-exec into the new build.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := upgrade.RefuseDev(version); err != nil {
				return err
			}
			if reexecDaemon {
				if err := upgrade.ReexecRefusal(); err != nil {
					return err
				}
			}
			res, err := runUpgrade(version, channel, targetVersion)
			if err != nil {
				return err
			}
			noteStaleSimulator(cmd.OutOrStdout(), res, exec.LookPath,
				func(path string) (string, error) { return runSimulatorVersion(path, versionProbeTimeout) },
				func(path string) (string, error) { return runInstalledVersion(path, versionProbeTimeout) })
			return afterUpgrade(res, reexecDaemon, func() error {
				if err := preflightReexec(cmd.ErrOrStderr()); err != nil {
					return err
				}
				req, sent := reexecRequest()
				obs := newReexecObserver()
				before, _ := obs.startedAt()
				resp, err := reexecSend(req)
				if err != nil {
					return fmt.Errorf("sending daemon re-exec: %w", err)
				}
				if resp.Error != "" {
					return fmt.Errorf("%s", resp.Error)
				}
				if note := reexecNote(resp, sent); note != "" {
					fmt.Fprintln(os.Stderr, note)
				}
				return checkAfterReexec(cmd.OutOrStdout(), before, reexecHandoffOutcome(resp), obs)
			}, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&targetVersion, "version", "", "exact release tag to install (default: latest)")
	cmd.Flags().BoolVar(&reexecDaemon, "daemon", false,
		"after installing, tell the running daemon to re-exec in place so it adopts the new binary without stopping agents")
	return cmd
}

func configCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage marvel cluster configuration",
	}

	cmd.AddCommand(configCompaniesCmds()...)

	cmd.AddCommand(&cobra.Command{
		Use:   "tmux-server",
		Short: "Print the tmux server name this HOME's daemon uses",
		Long: `Print the tmux server name (` + "`tmux -L <name>`" + `) for this HOME.

Since marvel #128 each HOME gets its own tmux server, so a bare
` + "`tmux kill-session -t marvel-<workspace>`" + ` reaches the wrong server. Scripts
and runbooks use this to get the name instead of recomputing it:

  tmux -L "$(marvel config tmux-server)" kill-session -t '=marvel-demo'

MARVEL_TMUX_SOCKET overrides the derived name and is reported as-is.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := tmux.SocketName()
			if err != nil {
				return err
			}
			fmt.Println(name)
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured clusters",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil && !errors.Is(err, config.ErrInvalidClusterName) {
				return err
			}
			if err != nil {
				// List anyway: the operator needs to see the offender to fix it.
				fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "   \tNAME\tADDRESS\tIDENTITY")
			for _, cl := range cfg.Clusters {
				marker := "  "
				if cl.Name == cfg.CurrentCluster {
					marker = "* "
				}
				// A cluster with neither field set resolves to the
				// layout default at use time. Show what it resolves to,
				// marked, rather than an empty cell: the address column
				// is where an operator checks which daemon they are
				// pointed at, and blank reads as broken.
				addr := cl.Socket
				if cl.Server != "" {
					addr = cl.Server
				}
				if addr == "" {
					addr = config.ResolveSocket() + "  (default)"
				}
				identity := cl.Identity
				if identity == "" {
					identity = "-"
				}
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", marker, cl.Name, addr, identity)
			}
			return w.Flush()
		},
	})

	var addIdentity string
	var addIdentityDefault bool
	addCluster := &cobra.Command{
		Use:   "add-cluster <name> <address>",
		Short: "Add or update a cluster",
		Long: `Add a named cluster to ~/.marvel/config.yaml.

Examples:
  marvel config add-cluster kinu mrvl://kinu
  marvel config add-cluster staging mrvl://deploy@staging.example.com:7000 --identity ~/.marvel/keys/staging_ed25519
  marvel config add-cluster dev ~/.marvel/run/dev.sock

For remote (mrvl:// or ssh://) clusters without an --identity flag,
marvel defaults to ~/.marvel/keys/client_ed25519 when that key exists.
Use --no-default-identity to opt out and fall back to SSH_AUTH_SOCK
or ~/.ssh/ keys.

Use a DNS name for a remote host. An IPv4 literal is written, with a
warning, because a literal keeps dialing the old address after the host moves.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			identity := addIdentity
			if identity == "" && !addIdentityDefault && (strings.HasPrefix(args[1], "mrvl://") || strings.HasPrefix(args[1], "ssh://")) {
				layout, err := paths.Default()
				if err == nil {
					if _, statErr := os.Stat(layout.DefaultClientKey()); statErr == nil {
						identity = layout.DefaultClientKey()
					}
				}
			}
			err := config.Update(func(cfg *config.Config, loadErr error) error {
				if loadErr != nil {
					return loadErr
				}
				if err := cfg.AddCluster(args[0], args[1], identity); err != nil {
					return err
				}
				if w := config.DialLiteralWarning(args[1]); w != "" {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), w)
				}
				return nil
			})
			if err != nil {
				return err
			}
			if identity != "" {
				fmt.Printf("Cluster %q configured: %s (identity: %s)\n", args[0], args[1], identity)
			} else {
				fmt.Printf("Cluster %q configured: %s\n", args[0], args[1])
			}
			return nil
		},
	}
	addCluster.Flags().StringVar(&addIdentity, "identity", "", "private key file to use for SSH auth on this cluster")
	addCluster.Flags().BoolVar(&addIdentityDefault, "no-default-identity", false, "do not auto-attach ~/.marvel/keys/client_ed25519")
	cmd.AddCommand(addCluster)
	cmd.AddCommand(repointCmd())

	cmd.AddCommand(&cobra.Command{
		Use:   "remove-cluster <name>",
		Short: "Remove a cluster",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return config.Update(func(cfg *config.Config, loadErr error) error {
				// A bad name is exactly what remove-cluster is for; proceed.
				if loadErr != nil && !errors.Is(loadErr, config.ErrInvalidClusterName) {
					return loadErr
				}
				return cfg.RemoveCluster(args[0])
			})
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "use-cluster <name>",
		Short: "Set the current cluster",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := config.Update(func(cfg *config.Config, loadErr error) error {
				if loadErr != nil {
					return loadErr
				}
				// Verify it exists.
				if _, err := cfg.ResolveCluster(args[0]); err != nil {
					return err
				}
				cfg.CurrentCluster = args[0]
				return nil
			})
			if err != nil {
				return err
			}
			fmt.Printf("Switched to cluster %q\n", args[0])
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "current",
		Short: "Show the current cluster",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			addr, err := cfg.ResolveCluster("")
			if err != nil {
				return err
			}
			fmt.Printf("%s (%s)\n", cfg.CurrentCluster, addr)
			return nil
		},
	})

	return cmd
}

func keysCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "Manage SSH keys for marvel clients and the daemon",
		Long: `Manage marvel SSH key material.

Client-side (on your machine, for connecting to a daemon):
  marvel keys generate          # create ~/.marvel/keys/client_ed25519
  marvel keys show              # print your public key (to send to the admin)
  marvel keys list              # list keys under ~/.marvel/keys/
  marvel keys doctor            # audit and fix ~/.marvel/ permissions

Daemon-side (on the machine running marvel daemon):
  marvel keys authorize <file>  # add a client's pubkey (--scope admin|credential-push|file)
  marvel keys authorized        # list authorized clients and their scope
  marvel keys revoke <fp>       # remove a client by fingerprint
  marvel keys host-fingerprint  # print this daemon's host key fingerprint`,
	}

	// Client-side: keys generate
	var genName, genType, genComment string
	var genForce bool
	generate := &cobra.Command{
		Use:   "generate",
		Short: "Generate a new client keypair under ~/.marvel/keys/",
		RunE: func(cmd *cobra.Command, args []string) error {
			layout, err := paths.Default()
			if err != nil {
				return err
			}
			ck, err := keys.GenerateClient(layout, keys.GenerateOptions{
				Name:    genName,
				Type:    keys.KeyType(genType),
				Comment: genComment,
				Force:   genForce,
			})
			if err != nil {
				return err
			}
			fmt.Printf("Generated %s keypair\n", ck.Type)
			fmt.Printf("  private: %s\n", ck.PrivatePath)
			fmt.Printf("  public:  %s\n", ck.PublicPath)
			fmt.Printf("  fingerprint: %s\n", ck.Fingerprint)
			fmt.Printf("  comment: %s\n", ck.Comment)
			fmt.Println()
			fmt.Println("Share your public key with the daemon admin:")
			fmt.Printf("  marvel keys show%s | pbcopy\n", nameArg(ck.Name))
			fmt.Println("Then on the daemon machine:")
			fmt.Printf("  marvel keys authorize <your-pubkey.pub>\n")
			return nil
		},
	}
	generate.Flags().StringVar(&genName, "name", paths.DefaultClientKeyName, "key name (filename under ~/.marvel/keys/)")
	generate.Flags().StringVar(&genType, "type", string(keys.KeyTypeEd25519), "key type (ed25519)")
	generate.Flags().StringVar(&genComment, "comment", "", "embedded comment (default: user@host)")
	generate.Flags().BoolVar(&genForce, "force", false, "overwrite an existing key")
	cmd.AddCommand(generate)

	// Client-side: keys show
	var showName string
	show := &cobra.Command{
		Use:   "show",
		Short: "Print a client public key (to share with the daemon admin)",
		RunE: func(cmd *cobra.Command, args []string) error {
			layout, err := paths.Default()
			if err != nil {
				return err
			}
			ck, err := keys.LoadClient(layout, showName)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(ck.PublicPath)
			if err != nil {
				return err
			}
			fmt.Print(string(data))
			return nil
		},
	}
	show.Flags().StringVar(&showName, "name", paths.DefaultClientKeyName, "key name")
	cmd.AddCommand(show)

	// Client-side: keys list
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List client keypairs under ~/.marvel/keys/",
		RunE: func(cmd *cobra.Command, args []string) error {
			layout, err := paths.Default()
			if err != nil {
				return err
			}
			clients, err := keys.ListClient(layout)
			if err != nil {
				return err
			}
			if len(clients) == 0 {
				fmt.Println("No client keys. Create one with: marvel keys generate")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "NAME\tTYPE\tFINGERPRINT\tCOMMENT")
			for _, k := range clients {
				comment := k.Comment
				if comment == "" {
					comment = "(no comment)"
				}
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", k.Name, k.Type, k.Fingerprint, comment)
			}
			return w.Flush()
		},
	})

	// Client-side: keys doctor
	var fix bool
	doctor := &cobra.Command{
		Use:   "doctor",
		Short: "Audit (and optionally fix) permissions under ~/.marvel/",
		RunE: func(cmd *cobra.Command, args []string) error {
			layout, err := paths.Default()
			if err != nil {
				return err
			}
			issues, err := layout.Audit()
			if err != nil {
				return err
			}
			if len(issues) == 0 {
				fmt.Printf("OK — %s\n", layout.Home)
				return nil
			}
			fmt.Printf("Found %d permission issue(s) in %s:\n", len(issues), layout.Home)
			for _, i := range issues {
				fmt.Printf("  %s: mode %o, want %o (%s)\n", i.Path, i.Got, i.Want, i.Reason)
			}
			if !fix {
				fmt.Println("\nRun 'marvel keys doctor --fix' to repair.")
				return fmt.Errorf("permission issues found")
			}
			remaining := layout.Repair(issues)
			if len(remaining) > 0 {
				for _, i := range remaining {
					fmt.Printf("  FAILED: %s\n", i.Error())
				}
				return fmt.Errorf("%d issue(s) could not be repaired", len(remaining))
			}
			fmt.Println("Repaired.")
			return nil
		},
	}
	doctor.Flags().BoolVar(&fix, "fix", false, "repair permissions to their expected modes")
	cmd.AddCommand(doctor)

	// Daemon-side: keys authorize (formerly: add)
	var authScope string
	authorize := &cobra.Command{
		Use:     "authorize <public-key-file>",
		Aliases: []string{"add"},
		Short:   "Authorize a client's public key on this daemon",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			scope, err := daemon.ParseScope(authScope)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read key file: %w", err)
			}
			comment := args[0]
			fp, err := daemon.EnrollAuthorizedKey(data, comment, scope)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "authorized %s scope=%s\n", fp, scope)
			return err
		},
	}
	authorize.Flags().StringVar(&authScope, "scope", string(daemon.ScopeAdmin),
		"authority for this key: admin (every method), credential-push (push, list, delete credentials only) or file (file.put and file.get only)")
	cmd.AddCommand(authorize)

	// Daemon-side: keys authorized (formerly: list)
	cmd.AddCommand(&cobra.Command{
		Use:     "authorized",
		Aliases: []string{"list-authorized"},
		Short:   "List clients authorized on this daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			authed, err := daemon.ListAuthorizedKeys()
			if err != nil {
				return err
			}
			if len(authed) == 0 {
				fmt.Println("No authorized keys. Add one with: marvel keys authorize <pubkey-file>")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "FINGERPRINT\tTYPE\tSCOPE\tCOMMENT")
			for _, k := range authed {
				comment := k.Comment
				if comment == "" {
					comment = "(no comment)"
				}
				scope := k.Scope
				if scope == "" {
					scope = string(daemon.ScopeAdmin)
				}
				_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", k.Fingerprint, k.Type, scope, comment)
			}
			return w.Flush()
		},
	})

	// Daemon-side: keys revoke (formerly: remove)
	cmd.AddCommand(&cobra.Command{
		Use:     "revoke <fingerprint>",
		Aliases: []string{"remove"},
		Short:   "Revoke a client by fingerprint",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return daemon.RemoveAuthorizedKey(args[0])
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "host-fingerprint",
		Short: "Print this daemon's SSH host key fingerprint",
		RunE: func(cmd *cobra.Command, args []string) error {
			fp, err := daemon.HostKeyFingerprint()
			if err != nil {
				return err
			}
			fmt.Println(fp)
			return nil
		},
	})

	// keys trust: add a cluster's host key to ~/.marvel/known_hosts. It
	// shows the presented key's fingerprint and asks first; --yes skips the
	// question for non-interactive bootstraps where the admin has already
	// confirmed the fingerprint out-of-band (marvel#838).
	var trustYes bool
	trust := &cobra.Command{
		Use:   "trust [cluster]",
		Short: "Trust and record a cluster's host key in ~/.marvel/known_hosts",
		Long: `Connect to the named cluster (or the current one) and add its
host key to ~/.marvel/known_hosts.

The command prints the key type and SHA256 fingerprint the daemon
presented and asks before it records the key. Run
'marvel keys host-fingerprint' on the daemon machine and compare the
two before answering y.

With --yes it records the key without asking, still printing the
fingerprint. Use that in scripted bootstraps where the fingerprint was
checked out of band. Without a terminal and without --yes the command
refuses and names the fingerprint.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := clusterName
			if len(args) == 1 {
				name = args[0]
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			cl, err := cfg.GetCluster(name)
			if err != nil {
				return err
			}
			if cl == nil || cl.Server == "" {
				return fmt.Errorf("cluster %q has no mrvl:// address; nothing to trust", name)
			}
			addr := cl.Server
			opts := keysTrustDialOptions(cl.Identity, trustYes)
			if identityPath != "" {
				opts.Identity = identityPath
			}
			resp, err := keysTrustSend(addr, daemonrpc.Request{
				Method: "get",
				Params: json.RawMessage(`{"resource_type":"workspaces"}`),
			}, opts)
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			fmt.Printf("Host key for %s trusted and recorded.\n", addr)
			return nil
		},
	}
	trust.Flags().BoolVar(&trustYes, "yes", false, "record the host key without asking (the fingerprint is still printed)")
	cmd.AddCommand(trust)

	return cmd
}

// keysTrustSend is the request keys trust makes; a test replaces it so the
// command's dial options can be read without a network or a daemon.
var keysTrustSend = daemonrpc.SendRequestWith

// keysTrustDialOptions builds the dial options for keys trust. Only --yes lets
// the dial record an unknown host key unasked; without it the dial uses the
// prompt path, which shows the fingerprint and asks.
func keysTrustDialOptions(identity string, yes bool) daemonrpc.DialOptions {
	return daemonrpc.DialOptions{Identity: identity, TrustUnknownHost: yes}
}

// nameArg returns " --name <name>" for the default help string when the
// key is non-default, and "" otherwise.
func nameArg(name string) string {
	if name == "" || name == paths.DefaultClientKeyName {
		return ""
	}
	return " --name " + name
}

func stopCmd() *cobra.Command {
	var teardown, keepBus bool
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop the marvel daemon, leaving agents running",
		Long: `Stop the marvel daemon.

By default this detaches: the daemon checkpoints its state and exits
while every agent keeps running in its tmux pane. The next
'marvel daemon' start reads that state back and adopts the live panes,
so a restart or an upgrade costs no agent context.

Use --teardown when you want the machine clean. Every session this
daemon recorded is deleted and every recorded workspace's tmux session
killed before it exits, so it leaves nothing of its own to adopt.
marvel-* tmux state it never recorded is reported rather than
destroyed; 'marvel daemon --reclaim' and 'marvel reap --confirm' are
the acts that destroy that.`,
		Example: `  marvel stop              # detach, agents keep running
  marvel stop --keep-bus   # detach and leave a managed nats-server up for the next daemon
  marvel stop --teardown   # end every agent, then stop`,
		// A positional argument reads as "stop this session", and the
		// daemon would take it as "stop yourself". Refuse it before any
		// dial and point at the verb that stops one session.
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return nil
			}
			return fmt.Errorf("marvel stop takes no arguments, and stops the whole daemon (got %q); to stop one session use: marvel delete session <workspace/name>", strings.Join(args, " "))
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			params, _ := json.Marshal(map[string]bool{"teardown": teardown, "keep_bus": keepBus})
			resp, err := send(daemonrpc.Request{Method: "stop", Params: params})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			if !teardown {
				if keepBus {
					fmt.Println("marvel daemon detaching, agents keep running, bus left up for the next daemon")
					var result daemon.StopResult
					if len(resp.Result) > 0 {
						_ = json.Unmarshal(resp.Result, &result)
					}
					if note := stopKeepBusNotice(result.TransientCredentials); note != "" {
						fmt.Fprintln(os.Stderr, note)
					}
				} else {
					fmt.Println("marvel daemon detaching, agents keep running")
				}
				return nil
			}
			fmt.Println("marvel daemon stopping, agents torn down")
			// A daemon old enough to send no body has nothing to report,
			// and the teardown it just ran still happened: do not turn
			// that into a failed command.
			if len(resp.Result) == 0 {
				return nil
			}
			var result daemon.StopResult
			if uerr := json.Unmarshal(resp.Result, &result); uerr != nil {
				return fmt.Errorf("decode stop result: %w", uerr)
			}
			if w := stopWarning(result.Unowned); w != "" {
				fmt.Fprintln(os.Stderr, w)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&teardown, "teardown", false,
		"delete every session and kill its tmux session before stopping")
	cmd.Flags().BoolVar(&keepBus, "keep-bus", false,
		"leave a managed nats-server running for the next daemon to adopt (ignored with --teardown)")
	return cmd
}

func busCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "bus",
		Short: "Inspect the cluster's message bus",
		Long: `Inspect the cluster's message bus.

A cluster with 'bus.managed: true' in the client config runs nats-server
as a child of the daemon. The daemon starts it, restarts it under the
same crash-loop backoff roles get, reloads its authorization when teams
change, and holds new sessions while it is down. A cluster with
'bus.managed: false' only hands sessions the configured URL.`,
	}
	var requireLeaf bool
	status := &cobra.Command{
		Use:   "status",
		Short: "Show the broker: pid, listener, readiness, hub leaf link",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := send(daemonrpc.Request{Method: "bus.status"})
			if err != nil {
				return err
			}
			return busStatusResult(os.Stdout, resp, requireLeaf, time.Now())
		},
	}
	status.Flags().BoolVar(&requireLeaf, "require-leaf", false,
		"exit nonzero unless a hub is configured and the leaf is attached and up on a current reading, saying why")
	cmd.AddCommand(status)

	leafToggle := func(method string) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			resp, err := send(daemonrpc.Request{Method: method})
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}
			var st bus.Status
			if err := json.Unmarshal(resp.Result, &st); err != nil {
				return fmt.Errorf("decode bus status: %w", err)
			}
			printBusStatus(os.Stdout, st)
			return nil
		}
	}
	leaf := &cobra.Command{
		Use:   "leaf",
		Short: "Connect or disconnect the local broker's leaf link to the hub",
		Long: `Connect or disconnect the local broker's leaf link to the hub.

Both toggle the leafnodes remote in the broker's config and reload it with
SIGHUP, so the broker and every local session stay up. The leaf seed stays
enrolled across a disconnect, so a later connect needs no re-enrollment.
The link comes up only when a bus/leaf seed is enrolled; connect on a cluster
with no seed records the intent and the link comes up when a seed is pushed.`,
	}
	leaf.AddCommand(&cobra.Command{
		Use:   "connect",
		Short: "Attach the leaf to the hub without bouncing the broker",
		Args:  cobra.NoArgs,
		RunE:  leafToggle("bus.leaf.connect"),
	})
	leaf.AddCommand(&cobra.Command{
		Use:   "disconnect",
		Short: "Detach the leaf from the hub without bouncing the broker",
		Args:  cobra.NoArgs,
		RunE:  leafToggle("bus.leaf.disconnect"),
	})
	cmd.AddCommand(leaf)
	cmd.AddCommand(busAuditCmd())
	return cmd
}

// printBusStatus renders the status as aligned key/value lines; the fields
// a reader acts on (ready, leaf, backoff) sit where the eye lands first.
func printBusStatus(w io.Writer, st bus.Status) {
	record := func() {
		// The Services record's common fields, first, so the operator
		// reads what the entry declares before what the broker is doing.
		if st.Class != "" {
			_, _ = fmt.Fprintf(w, "class:    %s\nprovider: %s\nmode:     %s\n", st.Class, st.Provider, st.Mode)
		}
		if st.CallerIdentity != "" {
			_, _ = fmt.Fprintf(w, "caller:   %s\n", st.CallerIdentity)
		}
	}
	if !st.Managed {
		record()
		_, _ = fmt.Fprintf(w, "managed:  false\nurl:      %s\n", st.URL)
		return
	}
	ready := "no"
	if st.Ready {
		ready = "yes"
	}
	record()
	leaf := st.Leaf
	if st.LeafFor != "" {
		leaf += " for " + st.LeafFor
	}
	_, _ = fmt.Fprintf(w, "managed:  true\nready:    %s\nleaf:     %s\n", ready, leaf)
	_, _ = fmt.Fprint(w, leafSourceRows(st))
	if s := st.Structure; s != nil {
		// The structural reading (aae-orc-vy6k7): what ready is made of
		// beyond the listener, so a "no" above has its reason right here.
		yn := func(b bool) string {
			if b {
				return "yes"
			}
			return "no"
		}
		prov := yn(s.Provisioned)
		if !s.Provisioned {
			prov += " (missing " + strings.Join(s.Missing, ", ") + ")"
		}
		_, _ = fmt.Fprintf(w, "provisioned: %s\nauthorized:  %s\ntls:         %s\n", prov, yn(s.Authorized), yn(s.TLS))
	}
	_, _ = fmt.Fprintf(w, "url:      %s\nlisten:   %s\ndomain:   %s\n", st.URL, st.Listen, st.Domain)
	if st.Version != "" {
		_, _ = fmt.Fprintf(w, "version:  %s\n", st.Version)
	}
	printBusBinary(w, st)
	if st.Seat != "" {
		_, _ = fmt.Fprintf(w, "seat:     %s (user director, password at %s)\n", st.Seat, st.SeatPassFile)
	}
	_, _ = fmt.Fprintf(w, "pid:      %d", st.PID)
	if st.Adopted {
		_, _ = fmt.Fprint(w, " (adopted)")
	}
	_, _ = fmt.Fprintln(w)
	if st.Pidfile != "" {
		// What the bus pidfile proved at the last start: proven, stale, legacy
		// or none (docs/design/bus-pidfile-identity.md section 6).
		_, _ = fmt.Fprintf(w, "pidfile:  %s\n", st.Pidfile)
	}
	_, _ = fmt.Fprintf(w, "restarts: %d\n", st.Restarts)
	if st.BackoffUntil != "" {
		_, _ = fmt.Fprintf(w, "backoff:  until %s\n", st.BackoffUntil)
	}
	_, _ = fmt.Fprintf(w, "conf:     %s\n", st.ConfPath)
	// The hub's leaf list, as diagnostic lines and never an alert (aae-orc-stqn9).
	for _, l := range st.HubStatus {
		_, _ = fmt.Fprintln(w, l)
	}
}

// stopWarning renders what a teardown leaves standing. Returns an empty
// string when there is nothing to report, so the common case stays quiet.
//
// Teardown removes what the daemon recorded; marvel-* tmux state it never
// recorded survives by design (docs/design/daemon-isolation.md Decision
// 5). Saying so is the difference between "agents torn down" being a
// report and being a guess. See ArcavenAE/marvel#92.
func stopWarning(unowned []string) string {
	if len(unowned) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "warning: teardown removes only what this daemon recorded; %d marvel tmux item(s) survive it:\n",
		len(unowned))
	for _, item := range unowned {
		fmt.Fprintf(&b, "  %s\n", item)
	}
	fmt.Fprint(&b, "clear them with 'marvel daemon --reclaim' or 'marvel reap --confirm'")
	return b.String()
}

// --- Watch mode ---

type watchSort struct {
	column       string
	desc         bool
	showHelp     bool
	lastSessions []api.Session
	columns      []sessionColumn
	explicit     bool            // the operator named the columns
	shownCols    map[string]bool // default columns this watch has drawn; they stay drawn
	noTrunc      bool            // --no-trunc
	showHeader   bool            // print the daemon header on each frame

	// The cursor (slice 1 of the jump key): the selected session by
	// identity, the status line under the table, the screen height the frame
	// must fit (0 means no limit), and what Enter resolves a desk against.
	sel    watchSelection
	status string
	height int
	target func(cluster string) (attachTarget, error)
	// exec runs a plan's argv when Enter opens a session: a short child on its
	// own, or an in-place child with the terminal handed over (openPending).
	// openInPlace sets it to runAttachChild; a test sets a fake.
	exec func(argv []string) error
	// term hands the terminal to a child that runs in place, and takes it
	// back. Nil means Enter only shows the plan and opens nothing: the view
	// has no terminal of its own to hand over (a test of the cursor).
	term terminalHandoff
	// pending is the plan Enter just resolved and may open; pendingLabel names
	// its session. refreshing is set from the return of a child until a fresh
	// fetch answers, and wantRefresh asks the loop for that fetch.
	pending      *attachPlan
	pendingLabel string
	// pendingShort is the marvel attach line of the pending plan, for the
	// failure message. detail is the raw tmux command of the plan Enter last
	// resolved, which the i key shows; it is dropped when the cursor moves.
	pendingShort string
	detail       string
	// cluster is the one cluster the watch was given with --cluster, or empty.
	// A single named cluster is not a fan-out, so its rows carry no cluster of
	// their own, and the short line needs the name to reach the same daemon.
	cluster string
	// drainKeys discards the keys the loop's parser still holds. The loop sets
	// it; openPending calls it with the reader parked.
	drainKeys   func()
	refreshing  bool
	wantRefresh bool
	// heightFn, when set, reads the screen height for each frame, so a resize
	// shows on the next draw; height is used when it is nil.
	heightFn func() int
	// top is the first table row on screen, kept between frames so the view
	// scrolls only as far as the selection needs.
	top int

	// What the last fetch brought back; the frame is drawn from this, not
	// from a call to the daemon.
	header       headerInfo
	disconnected bool      // the last fetch failed
	asOf         time.Time // when lastSessions was read
	late         bool      // a fetch is in flight past its deadline
	fetched      bool      // a fetch has finished at least once
}

// watchData is what one fetch for the watch view brings back: the sessions
// and, when the view shows it, the daemon header. Either read can block on a
// daemon that is not answering, so both belong to the fetch and neither to the
// key loop.
type watchData struct {
	sessions []api.Session
	header   headerInfo
	err      error
	at       time.Time
}

// fetchWatchData reads the sessions, and the header when asked.
func fetchWatchData(wantHeader, composer bool) watchData {
	var d watchData
	if wantHeader {
		d.header = collectHeader()
	}
	d.sessions, d.err = fetchSessionsWith(composer)
	d.at = time.Now()
	return d
}

// apply takes a finished fetch into the view. A failed fetch keeps the last
// good sessions on screen.
func (ws *watchSort) apply(d watchData) {
	ws.late, ws.fetched, ws.refreshing = false, true, false
	ws.header = d.header
	if d.err != nil {
		ws.disconnected = true
		return
	}
	ws.disconnected = false
	ws.lastSessions = d.sessions
	ws.asOf = d.at
	ws.reconcileSelection()
}

func toggleSort(ws *watchSort, col string, descFirst bool) {
	if ws.column == col {
		ws.desc = !ws.desc
	} else {
		ws.column = col
		ws.desc = descFirst
	}
}

func sortSessions(sessions []api.Session, ws *watchSort) {
	now := rateClock()
	primary := func(i, j int) bool {
		var less bool
		switch ws.column {
		case "":
			// No chosen column: every pair ties, and the tiebreak orders.
		case "rate":
			ki, kj := rateSortKey(sessions[i], now), rateSortKey(sessions[j], now)
			if ki != kj {
				less = ki < kj
			} else {
				less = sessions[i].Name < sessions[j].Name
			}
		case "context":
			less = sessions[i].ContextPercent < sessions[j].ContextPercent
		case "cpu":
			less = sessions[i].CPUPercent < sessions[j].CPUPercent
		case "rss":
			less = sessions[i].RSSBytes < sessions[j].RSSBytes
		case "name":
			less = sessions[i].Name < sessions[j].Name
		case "team":
			less = sessions[i].Team < sessions[j].Team
		case "role":
			less = sessions[i].Role < sessions[j].Role
		case "generation":
			less = sessions[i].Generation < sessions[j].Generation
		case "workspace":
			less = sessions[i].Workspace < sessions[j].Workspace
		case "state":
			less = string(sessions[i].State) < string(sessions[j].State)
		case "runtime":
			ai, aj := sessions[i].Runtime.Name, sessions[j].Runtime.Name
			if ai == "" {
				ai = sessions[i].Runtime.Command
			}
			if aj == "" {
				aj = sessions[j].Runtime.Command
			}
			less = ai < aj
		case "llm":
			less = sessions[i].ContextModel < sessions[j].ContextModel
		case "health":
			hi, hj := string(sessions[i].HealthState), string(sessions[j].HealthState)
			if hi == "" {
				hi = "unknown"
			}
			if hj == "" {
				hj = "unknown"
			}
			less = hi < hj
		case "desk":
			less = deskLess(sessions[i].PaneID, sessions[j].PaneID)
		default:
			less = sessions[i].Name < sessions[j].Name
		}
		return less
	}
	// A tie on the chosen column falls to the full order in both directions,
	// so the comparator is a strict weak order and tied rows keep one place.
	sort.SliceStable(sessions, func(i, j int) bool {
		forward, backward := primary(i, j), primary(j, i)
		if forward != backward {
			if ws.desc {
				return backward
			}
			return forward
		}
		return sessionTieLess(sessions[i], sessions[j])
	})
}

// deskLess orders desk ids (tmux pane ids, "%29") by their number, so %100
// follows %29. A desk with no number (empty, or not a number) sorts first
// ascending and last descending, as rateSortKey treats a missing rate, and
// two such desks compare as text.
func deskLess(a, b string) bool {
	na, aok := deskNumber(a)
	nb, bok := deskNumber(b)
	switch {
	case aok != bok:
		return bok
	case aok && na != nb:
		return na < nb
	default:
		return a < b
	}
}

func deskNumber(paneID string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(paneID, "%"))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// sessionTieLess is the order rows take when nothing else separates them:
// workspace, then name, then the rest of what tells two sessions apart. Two
// daemons answering in different orders still draw the same table.
func sessionTieLess(a, b api.Session) bool {
	return sessionTieCompare(a, b) < 0
}

func sessionTieCompare(a, b api.Session) int {
	return cmp.Or(
		cmp.Compare(a.Cluster, b.Cluster),
		cmp.Compare(a.Workspace, b.Workspace),
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.Team, b.Team),
		cmp.Compare(a.Role, b.Role),
		cmp.Compare(a.Generation, b.Generation),
		cmp.Compare(a.PaneID, b.PaneID),
		a.CreatedAt.Compare(b.CreatedAt),
	)
}

func fetchSessions() ([]api.Session, error) { return fetchSessionsWith(false) }

// getRequest is the get RPC's params. composer asks the daemon for the
// COMPOSER column, which reads each seat's pane, so it is set only when that
// column is selected.
func getRequest(resourceType string, composer bool) map[string]any {
	p := map[string]any{"resource_type": resourceType}
	if composer {
		p["composer"] = true
	}
	return p
}

// fetchSessionsWith reads the sessions, with the COMPOSER verdicts when asked.
func fetchSessionsWith(composer bool) ([]api.Session, error) {
	params, _ := json.Marshal(getRequest("sessions", composer))
	resp, cluster, err := sendNamed(daemonrpc.Request{
		Method: "get",
		Params: params,
	})
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("%s", resp.Error)
	}
	var sessions []api.Session
	if err := json.Unmarshal(resp.Result, &sessions); err != nil {
		return nil, err
	}
	stampRead(sessions, resp.DaemonHost, cluster)
	return sessions, nil
}

// stampRead gives each row what is known of the read that brought it: the
// computer name its reply carried and the cluster whose address was used.
func stampRead(sessions []api.Session, host, cluster string) {
	for i := range sessions {
		sessions[i].Host, sessions[i].AskedCluster = host, cluster
	}
}

// formatBytes renders a byte count in the units an operator scanning a
// column wants: three significant figures at most, no padding.
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	value := float64(n)
	for _, suffix := range []string{"K", "M", "G", "T"} {
		value /= unit
		if value < unit {
			if value < 10 {
				return fmt.Sprintf("%.1f%s", value, suffix)
			}
			return fmt.Sprintf("%.0f%s", value, suffix)
		}
	}
	return fmt.Sprintf("%.0fP", value/unit)
}

// sessionRow is one session's cells, computed once so every selectable
// column reads the same values the fixed table always printed.
type sessionRow struct {
	key                                                                            string
	workspace, team, role, generation, name                                        string
	state, health, context, cpu, rss                                               string
	desk, runtime, llm, workdir, tout, rate, prompt, lastActive, age, active, spec string
	// The split account columns (I-450).
	account, fiveH, sevenD, fiveReset, sevenReset, read, backend, cred, home, login, cluster string
	lastTurn                                                                                 string
	cost                                                                                     string
	// The cache split of PROMPT (I-477 slice 2).
	tin, cr, cw, hit string
	blocked          string
	composer         string
	pane             string
	hostname         string
}

// newSessionRow derives a session's cells. The absence rules live here, in
// one place, whichever columns are selected: "-" is never measured, "?" is
// a reading whose window could not be resolved.
func newSessionRow(s api.Session, homes serviceHomes) sessionRow {
	runtimeName := s.Runtime.Name
	if runtimeName == "" {
		runtimeName = s.Runtime.Command
	}
	// LLM is the model as the metering producer named it: the
	// stream accountant's raw model for headless sessions, the
	// statusline feed's display name for interactive ones.
	llm := s.ContextModel
	if llm == "" {
		llm = "-"
	}
	// CTX% has two producers: the cooperative heartbeat RPC (the
	// statusline/codex feeds and the simulator) and the usage
	// accountant fed by adapter streams. Both stamp ContextAt, so that
	// is the single "measured" sentinel.
	//
	// Three states, not two. "-" means marvel never measured this
	// session's context: no stream, so an interactive launch, a pane
	// adopted from a prior daemon, or a non-stream adapter. "?" means
	// the tokens are real but the model's window could not be
	// resolved, so a percentage would be a fiction against a guessed
	// denominator. `marvel describe session` carries the reason, and
	// the fix is usually one runtime.context_window line.
	//
	// Keyed on the DECLARED producer (ContextSource), not on which
	// fields happen to be populated. The two producers report
	// different shapes, and an accountant reading with an unresolved
	// window is shaped like a heartbeat, so inferring from shape
	// rendered real cooperative readings as "?". See aae-orc-ibu9.
	ctx := "-"
	switch {
	case s.ContextAt.IsZero():
		if s.ContextInDoubt {
			ctx = "?"
		}
	case s.ContextAt.After(lastActiveClock().Add(rowTolerance(s))):
		// A stamp later than the client's clock allows: the reading's age
		// cannot be told, so it reads ? (aae-orc-nprld).
		ctx = "?"
	case s.ContextLimit == 0 && s.ContextSource != api.ContextSourceHeartbeat:
		// No window resolved, so a percentage would be a fiction.
		// The heartbeat is the one legitimate exception: a feed that
		// carries a window now resolves one (aae-orc-38yr) and lands in
		// the default branch like any measured reading, but a
		// percentage-only heartbeat (the simulator, a feed too young to
		// have classes) reports a figure the agent computed itself and
		// never needed a window to do. Stating the exception explicitly
		// is what stops that reading being rendered absent.
		ctx = "?"
	default:
		ctx = fmt.Sprintf("%.0f%%", s.ContextPercent)
		// The harness's own figure matched no window: shown, marked.
		if s.ContextInDoubt {
			ctx += "?"
		}
	}
	// Likewise for the sampler: a session the sampler has not
	// reached (no pid, or a platform with no process table reader)
	// shows absence rather than an idle-looking zero.
	cpu, rss := "-", "-"
	// A crashed, failed or succeeded row has no process left to read, and its
	// last in-memory reading is frozen (the sampler skips it), so it shows
	// absence too (aae-orc-wtavi).
	if metricsShown(s) {
		// mCPU is millicpu, as Kubernetes reads it: 1000 is one core. It is derived from
		// CPUPercent so a row from a daemon that predates the Millicpu field still reads.
		cpu = fmt.Sprintf("%d", api.MillicpuFromPercent(s.CPUPercent))
		rss = formatBytes(s.RSSBytes)
	}
	desk := strings.TrimPrefix(s.PaneID, "%")
	gen := fmt.Sprintf("%d", s.Generation)
	health := string(s.HealthState)
	if health == "" {
		health = "unknown"
	}
	// Activity is an orthogonal, restart-neutral advisory (aae-orc-9box).
	// HEALTH is liveness: alive means the process runs in a pane that exists
	// and no check beyond that ran, healthy means a heartbeat check passed.
	// A stalled session still reads alive/healthy/unknown here; the "(stalled)"
	// suffix says marvel has not observed it do work within its role's
	// activity_timeout, which liveness cannot tell you. Running sessions
	// only: a terminated session's last advisory is not news.
	if s.State == api.SessionRunning && s.ActivityState == api.ActivityStalled {
		health += " (stalled)"
	}
	// A seat whose beats and reports are refused for presenting no token reads
	// "(refused: <cause>)" on every healthcheck type: the daemon names the cause
	// from the recorded token file, and S3, S6 and S10 reuse this suffix for
	// their own conditions. Running sessions only, like the advisory above.
	if s.State == api.SessionRunning && s.RefusedCause != "" {
		health += " (refused: " + s.RefusedCause + ")"
	}
	// A secret file the daemon could not restore stays here until a restore
	// succeeds (token-not-held after a restart, write-failed). Same rule as
	// the refusal suffix: every healthcheck type, running sessions only.
	// A seat cast before the recorded-path change reads its legacy mark here in
	// place of token-not-held: the daemon cannot restore its token in place, and
	// the remedy is the re-cast that describe recommends (I-872 S6).
	if s.State == api.SessionRunning && s.LegacyPath != "" {
		health += " (" + s.LegacyPath + ")"
	}
	if s.State == api.SessionRunning && s.SecretRepairFailed != "" && (s.LegacyPath == "" || s.SecretRepairFailed != "token-not-held") {
		health += " (repair failed: " + s.SecretRepairFailed + ")"
	}
	// The harness-state watchdog's verdict (docs/design/harness-state-
	// watchdog-p1.md section 5): only a high-confidence logged-out shows
	// here; a low-confidence match is in describe. Advisory, no new column.
	if s.State == api.SessionRunning && s.HarnessState != nil && s.HarnessState.State == api.HarnessStateLoggedOut {
		health += " (logged-out)"
	}
	if s.State == api.SessionRunning && s.HarnessState != nil && s.HarnessState.State == api.HarnessStateParked && s.HarnessState.Reason != "" {
		health += " (parked: " + s.HarnessState.Reason + ")"
	}
	// A seat the watchdog cannot watch (no pattern covers its version, or every
	// pattern failed its control) reads healthy above, which is the failure the
	// watchdog exists to catch. describe session keeps the two states apart.
	if s.State == api.SessionRunning && s.HarnessState != nil && isUnwatched(s.HarnessState.State) {
		health += " (unwatched)"
	}
	// A launch whose bootstrap lost something (docs/design/seat-bootstrap.md
	// section 5b); describe session lists what.
	if s.State == api.SessionRunning && s.Bootstrap != nil && s.Bootstrap.Outcome == api.BootstrapDegraded {
		health += " (bootstrap: degraded)"
	}
	// A seat marvel can watch that was handed no first message and has shown no
	// work reads "(unprompted)". Only with no stored harness verdict, so it never
	// shares a cell with (logged-out), (parked: x) or (unwatched); the watchdog's
	// verdict names the cause, and this names the absence of any. It also reads
	// for a seat sitting at a dialog the watchdog has no pattern for.
	if s.State == api.SessionRunning && s.HarnessState == nil && api.NeverTookATurn(s) {
		health += " (unprompted)"
	}
	// A failed row carrying a projection Reason is TERMINAL: the role
	// will spawn no replacement. Without this suffix it is byte-identical
	// to an ordinary failure the reconciler is about to replace, so the
	// operator cannot tell "done trying" from "coming back": the whole
	// point of aae-orc-kj5bq. Same suffix idiom as HEALTH's "(stalled)",
	// and no new column or SessionState value. The short tag is the
	// Reason's own prefix; `describe session` carries the full text.
	state := string(s.State)
	// The limited condition reads in place of "running", the same width,
	// with no until-time and no reason: the table stays narrow and
	// `describe session` carries the rest. A script filtering on
	// "running" misses a limited seat; the JSON keeps state and
	// condition apart.
	if s.State == api.SessionRunning && s.Condition == api.ConditionLimited {
		state = string(api.ConditionLimited)
	}
	if s.State == api.SessionFailed && s.Reason != "" {
		if tag, _, found := strings.Cut(s.Reason, ":"); found {
			state += " (" + tag + ")"
		}
	}
	// The exit code rides the same suffix idiom on the rows the reap
	// path wrote it to. "succeeded (exit 0)" is a finished headless run
	// holding its slot (ADR-010); "crashed (exit 3)" tells a failed run
	// from a killed one, whose status tmux reports empty and which
	// therefore shows no suffix.
	if (s.State == api.SessionSucceeded || s.State == api.SessionCrashed) && s.ExitStatus != "" {
		state += " (exit " + s.ExitStatus + ")"
	}
	workdir := placeholderCell(s.WorkDir)
	if workdir == "" {
		workdir = "-"
	}
	tout, rate := toutMarked(s.SpendOut, s.SpendPartial), rateCell(s, rateClock())
	key := "-"
	if s.Cluster != "" {
		key = s.Cluster + ":" + s.Workspace + "/" + s.Name
	}
	return sessionRow{
		key:        key,
		workdir:    workdir,
		tout:       tout,
		cost:       costCell(s),
		rate:       rate,
		prompt:     toutMarked(s.SpendPromptTokens, s.SpendPartial),
		tin:        tinCell(s),
		cr:         crCell(s),
		cw:         cwCell(s),
		hit:        hitPctCell(s),
		lastActive: lastActiveCell(s, lastActiveClock()),
		lastTurn:   lastTurnCell(s, lastActiveClock()),
		age:        ageCell(s, lastActiveClock()),
		active:     activePctCell(s, lastActiveClock()),
		spec:       specCell(s),
		account:    accountCell(s),
		fiveH:      limitPercentCell(s, "five_hour"),
		sevenD:     limitPercentCell(s, "seven_day"),
		fiveReset:  limitResetCell(s, "five_hour", lastActiveClock()),
		sevenReset: limitResetCell(s, "seven_day", lastActiveClock()),
		read:       limitReadCell(s, lastActiveClock()),
		backend:    serviceBackend(s),
		cred:       serviceSource(s),
		home:       serviceHome(s, homes),
		login:      loginCell(s),
		cluster:    clusterCell(s),
		hostname:   dash(s.Host),
		composer:   composerCell(s),
		blocked:    blockedCell(s),
		pane:       paneCell(s),
		workspace:  s.Workspace, team: s.Team, role: s.Role, generation: gen,
		name: s.Name, state: state, health: health, context: ctx,
		cpu: cpu, rss: rss, desk: desk, runtime: runtimeName, llm: llm,
	}
}

// metricsShown reports whether the mCPU and RSS cells print a reading: the row
// was sampled and has a process left to read. The totals line sums the same rows.
func metricsShown(s api.Session) bool {
	gone := s.State == api.SessionCrashed || s.State == api.SessionFailed || s.State == api.SessionSucceeded
	return !s.MetricsAt.IsZero() && !gone
}

// specCell is the SPEC column: whether the session's runtime still equals its
// role's, and "-" where there is no role to compare against.
func specCell(s api.Session) string {
	if s.Spec == "" {
		return "-"
	}
	return s.Spec
}

// behindLine is the line `marvel work` prints after the ready line when an
// apply leaves sessions on an older runtime than their role's. Under operator
// ruling D4 a session takes the role's current spec at its next spawn, so this
// is information and not a warning. Nothing when none are behind.
func behindLine(n int) string {
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return "1 session is behind its role and takes the new spec at its next spawn"
	default:
		return fmt.Sprintf("%d sessions are behind their role and take the new spec at their next spawn", n)
	}
}

// renderSessionTable renders the default columns.
func renderSessionTable(sessions []api.Session) string {
	return renderSessionTableCols(sessions, defaultSessionColumns())
}

// renderWatch fetches once and draws the frame; the live view fetches off its
// key loop and draws with renderWatchFrame instead.
func renderWatch(ws *watchSort) string {
	if !ws.showHelp {
		ws.apply(fetchWatchData(ws.showHeader, wantsComposer(ws.columns)))
	}
	return renderWatchFrame(ws, time.Second, time.Now())
}

// renderWatchFrame draws the frame from what the last fetch brought back.
func renderWatchFrame(ws *watchSort, interval time.Duration, now time.Time) string {
	var buf bytes.Buffer

	fmt.Fprintf(&buf, "marvel get sessions    %s    (every %v)\n",
		now.Format("15:04:05"), interval)

	if ws.refreshing && !ws.showHelp {
		// Back from a child: no rows until a fresh fetch answers.
		fmt.Fprintf(&buf, "\nrefreshing...\n")
		if ws.status != "" {
			fmt.Fprintf(&buf, "%s\n", ws.status)
		}
		return buf.String()
	}

	if ws.showHelp {
		fmt.Fprintf(&buf, "\n")
		fmt.Fprintf(&buf, "  Sort keys (toggle asc/desc):\n")
		fmt.Fprintf(&buf, "    w  workspace      t  team          R  role\n")
		fmt.Fprintf(&buf, "    g  generation     n  agent name    s  state\n")
		fmt.Fprintf(&buf, "    c  context        d  desk          r  runtime\n")
		fmt.Fprintf(&buf, "    l  llm            h  health\n")
		fmt.Fprintf(&buf, "    p  cpu            m  memory (rss)\n")
		fmt.Fprintf(&buf, "    o  output rate\n")
		fmt.Fprintf(&buf, "\n")
		fmt.Fprintf(&buf, "  STATE \"failed (saturated)\" or \"failed (frozen)\" means the role will\n")
		fmt.Fprintf(&buf, "  spawn no replacement. Saturated hit max_restarts; frozen is\n")
		fmt.Fprintf(&buf, "  restart_policy=never. Plain \"failed\" is being replaced. Clear a\n")
		fmt.Fprintf(&buf, "  saturation freeze with `marvel reset-health`.\n")
		fmt.Fprintf(&buf, "  \"succeeded (exit 0)\" is a headless run that finished; it holds its\n")
		fmt.Fprintf(&buf, "  replica and is not re-run. \"crashed (exit N)\" carries the exit code.\n")
		fmt.Fprintf(&buf, "\n")
		fmt.Fprintf(&buf, "  HEALTH is liveness, not productivity. \"alive\" means the process runs\n")
		fmt.Fprintf(&buf, "  in a pane that exists and no check ran beyond that; \"healthy\" means a\n")
		fmt.Fprintf(&buf, "  heartbeat check passed. A live process at a login prompt still reads\n")
		fmt.Fprintf(&buf, "  alive or healthy. \"(stalled)\" marks a\n")
		fmt.Fprintf(&buf, "  session marvel has not seen do work within its role's activity_timeout.\n")
		fmt.Fprintf(&buf, "  \"(unprompted)\" marks a seat that was handed no first message and has\n")
		fmt.Fprintf(&buf, "  shown no work; it also reads for a seat waiting at a dialog marvel has no\n")
		fmt.Fprintf(&buf, "  pattern for. It shows only when marvel has an activity channel for the\n")
		fmt.Fprintf(&buf, "  seat and has stored no harness verdict.\n")
		fmt.Fprintf(&buf, "\n")
		fmt.Fprintf(&buf, "  Navigation:\n")
		fmt.Fprintf(&buf, "    j  or down arrow   cursor down      k  or up arrow   cursor up\n")
		fmt.Fprintf(&buf, "    Enter              open the selected session (a remote cluster's row prints the command)\n")
		fmt.Fprintf(&buf, "                       Leave it with Ctrl-B, then d: the agent keeps running.\n")
		fmt.Fprintf(&buf, "                       exit or Ctrl-D in it stops the agent. See marvel attach --help\n")
		fmt.Fprintf(&buf, "    i                  show the tmux command of the last Enter (the status line shows marvel attach)\n")
		fmt.Fprintf(&buf, "\n")
		fmt.Fprintf(&buf, "    ?  toggle help    q  quit\n")
		fmt.Fprintf(&buf, "\n")
		return buf.String()
	}

	sortLabel := ws.column
	if sortLabel == "" {
		sortLabel = "workspace, name"
	}
	if ws.desc {
		sortLabel += " desc"
	} else {
		sortLabel += " asc"
	}
	fmt.Fprintf(&buf, "sort: %s    ?:help  q:quit\n\n", sortLabel)

	// The header is read with every fetch, so a daemon whose bus reading has
	// expired or whose status changed is not shown stale; the width is read
	// on every frame, so a resize shows on the next tick.
	header := ""
	if ws.showHeader {
		header = renderHeader(ws.header, now)
	}
	fit := fitOptions{width: terminalWidth(), explicit: ws.explicit, noTrunc: ws.noTrunc, sticky: ws.stickyColumns()}

	if ws.late {
		if ws.asOf.IsZero() {
			fmt.Fprintf(&buf, "⚠ daemon not answering, no data yet\n\n")
		} else {
			fmt.Fprintf(&buf, "⚠ daemon not answering, data as of %s\n\n", ws.asOf.Format("15:04:05"))
		}
	}

	if !ws.fetched {
		fmt.Fprintf(&buf, "waiting for the first answer from the daemon\n")
		return buf.String()
	}

	if ws.disconnected {
		fmt.Fprintf(&buf, "⚠ daemon disconnected — waiting for reconnect\n\n")
		buf.WriteString(header)
		if len(ws.lastSessions) > 0 {
			fmt.Fprintf(&buf, "last known state:\n")
			sortSessions(ws.lastSessions, ws)
			buf.WriteString(ws.sessionsViewTotals(ws.lastSessions, "", fit, buf.String(), ws.singleTotals(ws.lastSessions, fit.width, ws.asOf)))
		}
		ws.writeStatus(&buf)
		return buf.String()
	}

	sortSessions(ws.lastSessions, ws)
	var heldAsOf time.Time
	if ws.late {
		heldAsOf = ws.asOf
	}
	buf.WriteString(ws.sessionsViewTotals(ws.lastSessions, header, fit, buf.String(), ws.singleTotals(ws.lastSessions, fit.width, heldAsOf)))
	ws.writeStatus(&buf)
	return buf.String()
}

// stickyColumns is the set of default columns this watch has drawn. A column in it
// is drawn even when every row is blank on a later frame, so the layout does not
// shift between redraws.
func (ws *watchSort) stickyColumns() map[string]bool {
	if ws.shownCols == nil {
		ws.shownCols = map[string]bool{}
	}
	return ws.shownCols
}

// newWatchState is the watch screen's starting state: in the order plain get
// sessions prints (no chosen column, so the full tiebreak alone decides), in
// the selected columns.
func newWatchState(cols []sessionColumn) *watchSort {
	return &watchSort{column: "", desc: false, columns: cols}
}

// newWatchScreen is the watch state for the live screen: the same view plain
// get sessions prints on a terminal, so it carries the daemon header and fits
// the table to the width.
func newWatchScreen(cols []sessionColumn, explicit, noTrunc bool) *watchSort {
	ws := newWatchState(cols)
	ws.explicit, ws.noTrunc, ws.showHeader = explicit, noTrunc, true
	if clusterFlagGiven {
		ws.cluster = clusterName
	}
	return ws
}

// withWatchTerminal runs a watch view on the terminal: raw mode, a goroutine
// that reads keys, and a ticker at the interval. It refuses when stdin is not
// a terminal.
func withWatchTerminal(interval time.Duration, run func(keys <-chan byte, ticks <-chan time.Time, out func(string), hand terminalHandoff)) error {
	fd := int(os.Stdin.Fd())
	if err := requireTerminal(fd); err != nil {
		return err
	}

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("enable raw mode: %w", err)
	}
	defer func() { _ = term.Restore(fd, oldState) }()

	// Keys come from a reader that can be paused and stopped. It hands over
	// one byte at a time on an unbuffered channel, where this used to be a
	// goroutine blocked in Read with a one-slot buffer: the buffer would let a
	// paused reader hold a second keystroke that belongs to a child.
	reader, err := newKeyReader(fd)
	if err != nil {
		return fmt.Errorf("read keys: %w", err)
	}
	defer reader.Close()
	keys := reader.Keys()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	hand := &ttyHandoff{fd: fd, old: oldState, reader: reader}
	run(keys, ticker.C, func(frame string) {
		// Raw mode needs \r\n instead of \n.
		fmt.Print("\033[2J\033[H" + strings.ReplaceAll(frame, "\n", "\r\n"))
	}, hand)
	return nil
}

func watchSessionsLoop(interval time.Duration, cols []sessionColumn, explicit, noTrunc bool) error {
	return withWatchTerminal(interval, func(keys <-chan byte, ticks <-chan time.Time, out func(string), hand terminalHandoff) {
		ws := newWatchScreen(cols, explicit, noTrunc)
		ws.heightFn = terminalHeight
		ws.target = watchTargetFor(ws)
		ws.openInPlace(hand)
		watchLoop(ws, watchLoopConfig{
			interval: interval,
			deadline: watchFetchDeadline,
			fetch:    func() watchData { return fetchWatchData(ws.showHeader, wantsComposer(ws.columns)) },
			now:      time.Now,
			out:      out,
		}, keys, ticks)
	})
}

// --- Table printers (non-watch) ---

func printSessions(data json.RawMessage, host, cluster string, cols []sessionColumn, header string, fit fitOptions) error {
	var sessions []api.Session
	if err := json.Unmarshal(data, &sessions); err != nil {
		return err
	}
	stampRead(sessions, host, cluster)
	// Default sort: workspace, name, then the full tiebreak.
	sort.SliceStable(sessions, func(i, j int) bool {
		return sessionTieLess(sessions[i], sessions[j])
	})
	fmt.Print(renderSessionsOneShot(sessions, cols, header, fit))
	return nil
}

// renderSessionsView is the sessions screen both get sessions and its watch
// mode print: the header, the table fitted to the width, then the warning and
// the hidden-columns note. The note and the warning are TTY chrome on the
// header's stream, stdout; off a terminal nothing is fitted, so neither
// prints into a pipe. When a source mark is on screen, one legend line joins
// the header on a terminal; piped output keeps the mark and drops the legend.
func renderSessionsView(sessions []api.Session, cols []sessionColumn, header string, fit fitOptions) string {
	pre, table, post := renderSessionsParts(sessions, cols, header, fit)
	return pre + table + post
}

// renderSessionsParts is renderSessionsView in three pieces: what comes before
// the table (the header), the table, and what follows it (the warning, the
// hidden-columns note, the composer gaps and the undrawable tally). The watch
// view cuts and marks rows of the table and keeps the rest.
func renderSessionsParts(sessions []api.Session, cols []sessionColumn, header string, fit fitOptions) (pre, table, post string) {
	pre, table, post, _ = renderSessionsPartsShown(sessions, cols, header, fit)
	return pre, table, post
}

// renderSessionsPartsShown is renderSessionsParts that also returns the columns
// the table drew, which the totals line follows.
func renderSessionsPartsShown(sessions []api.Session, cols []sessionColumn, header string, fit fitOptions) (pre, table, post string, shown []sessionColumn) {
	allCols := append(append([]sessionColumn(nil), fit.lead...), cols...)
	fit.lead = drawableColumns(fit.lead)
	res := fitSessionTable(sessions, drawableColumns(cols), fit)
	if fit.width > 0 && header != "" && sourceMarkOnScreen(sessions, res.cols) {
		header = strings.TrimSuffix(header, "\n") + sourceLegend + "\n\n"
	}
	var tally undrawTally
	tally.cells(sessions, shownColumns(allCols, res.cols))
	var b strings.Builder
	if res.warn != "" {
		b.WriteString(res.warn + "\n")
	}
	if res.hidden > 0 {
		fmt.Fprintf(&b, "%d columns hidden at this width\n", res.hidden)
	}
	if wantsComposer(cols) {
		b.WriteString(composerGapLines(sessions, &tally))
	}
	b.WriteString(refusedSeatsLine(sessions))
	b.WriteString(tally.line())
	// The totals follow the columns the fit drew, which on the default view
	// include opt-in columns the operator never listed (design section 2.1).
	return header, res.table, b.String(), res.cols
}

// refusedSeatsLine is the one line the default sessions view prints when any
// running seat is refused for presenting no token: how many, and how many per
// cause. It is empty when none is, so a healthy fleet's view is unchanged.
func refusedSeatsLine(sessions []api.Session) string {
	byCause := map[string]int{}
	n := 0
	for _, s := range sessions {
		if s.State == api.SessionRunning && s.RefusedCause != "" {
			byCause[s.RefusedCause]++
			n++
		}
	}
	if n == 0 {
		return ""
	}
	causes := make([]string, 0, len(byCause))
	for c := range byCause {
		causes = append(causes, c)
	}
	sort.Strings(causes)
	parts := make([]string, len(causes))
	for i, c := range causes {
		parts[i] = fmt.Sprintf("%s %d", c, byCause[c])
	}
	noun := "seats"
	if n == 1 {
		noun = "seat"
	}
	return fmt.Sprintf("REFUSED %d %s: %s\n", n, noun, strings.Join(parts, ", "))
}

// composerGapLines names each seat whose COMPOSER cell is unknown for a reason
// marvel knows, one GAP line each, in the listing's order.
func composerGapLines(sessions []api.Session, tally *undrawTally) string {
	var b strings.Builder
	for _, s := range sessions {
		if s.ComposerGap != "" {
			fmt.Fprintf(&b, "GAP pane %s/%s: %s\n", tally.key(s.Workspace), tally.key(s.Name), tally.draw(s.ComposerGap))
		}
		if s.PaneGap != "" && s.PaneGap != s.ComposerGap {
			fmt.Fprintf(&b, "GAP pane-state %s/%s: %s\n", tally.key(s.Workspace), tally.key(s.Name), tally.draw(s.PaneGap))
		}
	}
	return b.String()
}

func printTeams(data json.RawMessage) error {
	var teams []api.Team
	if err := json.Unmarshal(data, &teams); err != nil {
		return err
	}
	var tally undrawTally
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "WORKSPACE\tTEAM\tROLE\tREPLICAS\tRUNTIME\n")
	for _, t := range teams {
		for _, r := range t.Roles {
			rt := roleRuntime(r)
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", tally.key(t.Workspace), tally.key(t.Name), tally.draw(r.Name), r.Replicas, tally.draw(rt))
		}
	}
	return flushWithNote(w, os.Stdout, &tally)
}

func printWorkspaces(data json.RawMessage) error {
	var workspaces []api.Workspace
	if err := json.Unmarshal(data, &workspaces); err != nil {
		return err
	}
	var tally undrawTally
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "NAME\tAGE\n")
	for _, ws := range workspaces {
		cells := workspaceCells(ws)
		_, _ = fmt.Fprintf(w, "%s\t%s\n", tally.key(ws.Name), cells[1])
	}
	return flushWithNote(w, os.Stdout, &tally)
}

func printEndpoints(data json.RawMessage) error {
	var endpoints []api.Endpoint
	if err := json.Unmarshal(data, &endpoints); err != nil {
		return err
	}
	var tally undrawTally
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "WORKSPACE\tNAME\tTEAM\n")
	for _, e := range endpoints {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", tally.key(e.Workspace), tally.key(e.Name), tally.draw(e.Team))
	}
	return flushWithNote(w, os.Stdout, &tally)
}

func printPolicies(data json.RawMessage) error {
	var policies []api.Policy
	if err := json.Unmarshal(data, &policies); err != nil {
		return err
	}
	var tally undrawTally
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "WORKSPACE\tNAME\tVERSION\tKEYS\n")
	for _, p := range policies {
		version := p.Version
		if version == "" {
			version = "-"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\n", tally.key(p.Workspace), tally.key(p.Name), tally.draw(version), len(p.Settings))
	}
	return flushWithNote(w, os.Stdout, &tally)
}

// printBudgets renders `marvel get budgets`: one row per declared budget
// dimension, with what has been observed against it and that dimension's
// state (ok, at-ceiling, refusing, unmetered). The surface that answers
// "which dimension tripped and by how much" — the event says a refusal
// happened, this says where the team stands. at-ceiling and refusing are
// deliberately separate: a team sized at its ceiling refuses nothing.
// printCredentials renders `marvel get credentials`: one row per credential,
// metadata only. The value is never on the wire (Credential.Value is json:"-")
// and never printed here; revealing it is a separate local-socket path (S3).
func printCredentials(data json.RawMessage) error {
	var creds []api.Credential
	if err := json.Unmarshal(data, &creds); err != nil {
		return err
	}
	var tally undrawTally
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "NAME\tKIND\tAUDIENCE\tISSUED\tISSUED-BY\tBINDING\tBYTES\n")
	for _, c := range creds {
		issued := "-"
		if !c.IssuedAt.IsZero() {
			issued = c.IssuedAt.UTC().Format(time.RFC3339)
		}
		held := "-" // a daemon from before the count sends none
		if c.Bytes > 0 {
			held = strconv.Itoa(c.Bytes)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			tally.draw(c.Name), tally.draw(string(c.Kind)), tally.draw(dashIfEmpty(c.Audience)), issued, tally.draw(dashIfEmpty(c.IssuedBy)), tally.draw(dashIfEmpty(c.Binding)), held)
	}
	if err := flushWithNote(w, os.Stdout, &tally); err != nil {
		return err
	}
	// The note goes to stderr so stdout stays parseable. Transient credentials
	// live only in memory (brief 9 S4): a daemon restart or reexec empties
	// them, and the operator pushes them again.
	fmt.Fprintln(os.Stderr, "note: credentials are transient; a daemon restart or reexec empties them, so push again if the daemon has restarted")
	return nil
}

// dashIfEmpty renders an empty optional field as a dash for table legibility.
func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func printBudgets(data json.RawMessage) error {
	var rows []admission.Row
	if err := json.Unmarshal(data, &rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Println("no teams declare a budget")
		return nil
	}
	fmt.Print(renderBudgetTable(rows))
	return nil
}

// renderBudgetTable is the pure renderer, split out for the same reason
// renderSessionTable is: the table's absence handling is worth asserting
// without a daemon.
func renderBudgetTable(rows []admission.Row) string {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Workspace != rows[j].Workspace {
			return rows[i].Workspace < rows[j].Workspace
		}
		if rows[i].Team != rows[j].Team {
			return rows[i].Team < rows[j].Team
		}
		if rows[i].Dimension != rows[j].Dimension {
			return rows[i].Dimension < rows[j].Dimension
		}
		if rows[i].Account != rows[j].Account {
			return rows[i].Account < rows[j].Account
		}
		return rows[i].AccountWindow < rows[j].AccountWindow
	})
	var tally undrawTally
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "WORKSPACE\tTEAM\tDIMENSION\tLIMIT\tOBSERVED\tHEADROOM\tSTATE\tWINDOW\tAGE\tRESETS\tNOTE\n")
	for _, r := range rows {
		if r.Reading != "" {
			writeAccountRow(w, r, &tally)
			continue
		}
		note := r.Note
		if note == "" {
			note = "-"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%s\t%s\t-\t-\t%s\n",
			tally.key(r.Workspace), tally.key(r.Team), r.Dimension, r.Limit, r.Observed, r.Headroom,
			tally.draw(r.State), formatWindow(r.Window), tally.draw(note))
	}
	_ = w.Flush()
	return buf.String() + tally.line()
}

// writeAccountRow renders an account_window row into the budget table. The
// cells that mean nothing for an account (limit, headroom) are dashes. STATE is
// the daemon's word for the window, near-limit at or over the cluster's warning
// level, and a dash otherwise.
// OBSERVED is the percentage for a fresh reading and the last percentage with
// its age for a stale one ("62% (34m ago)"); a stale reading from a daemon that
// sends no age, and an absent one, read as that word. Never ok.
func writeAccountRow(w io.Writer, r admission.Row, tally *undrawTally) {
	observed := r.Reading
	// One decimal of the raw value when the daemon sends it, so a reading of 79.6
	// is not shown as the 80 that would read as at the level. A daemon that
	// predates the raw value sends only the rounded integer.
	value := fmt.Sprintf("%d%%", r.Observed)
	if r.ObservedPercent != nil {
		value = floorOneDecimal(*r.ObservedPercent) + "%"
	}
	switch {
	case r.Reading == "fresh":
		observed = value
	case r.Reading == "stale" && r.ReadingAgeSeconds > 0:
		observed = fmt.Sprintf("%s (%s ago)", value, formatUntil(time.Duration(r.ReadingAgeSeconds)*time.Second))
	}
	if r.State == "reset-passed" && (r.Reading == "fresh" || r.Reading == "stale") {
		observed = "last " + value
	}
	// RESETS is the time itself in UTC, never a countdown read at view time.
	resets := "-"
	if r.ResetsAt != nil {
		resets = r.ResetsAt.UTC().Format(time.RFC3339)
	}
	age := "-"
	if r.Reading == "fresh" || r.Reading == "stale" {
		age = formatUntil(time.Duration(r.ReadingAgeSeconds) * time.Second)
	}
	state := r.State
	if state == "" {
		state = "-"
	}
	_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t-\t%s\t-\t%s\t-\t%s\t%s\t%s %s; %s\n",
		tally.key(r.Workspace), tally.key(r.Team), r.Dimension, observed, tally.draw(state), age, resets, tally.draw(r.Account), tally.draw(r.AccountWindow), tally.draw(r.Note))
}

// floorOneDecimal prints v with one decimal, dropping the rest instead of
// rounding it, so a reading under the warning level never prints at or above
// it: 79.96 is 79.9, not 80.0. It cuts the shortest decimal form of v, so a
// value such as 62.4 is not read as 62.39999 and cut to 62.3.
func floorOneDecimal(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	whole, frac, _ := strings.Cut(s, ".")
	if frac == "" {
		return whole + ".0"
	}
	return whole + "." + frac[:1]
}

// formatUntil renders a time to go, or a time since for a reading's age, as days
// and hours, hours and minutes, or minutes, whichever is the coarsest that is
// not zero.
func formatUntil(d time.Duration) string {
	if d <= 0 {
		return "now"
	}
	h := int(d.Hours())
	switch {
	case h >= 24:
		return fmt.Sprintf("%dd%dh", h/24, h%24)
	case h >= 1:
		return fmt.Sprintf("%dh%dm", h, int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
}

// formatWindow renders how long a cumulative figure has been accumulating.
// A count-shaped dimension has no window and renders a dash, as does a
// dimension nothing has been measured for yet. The accountant is in-memory,
// so this span restarts with the daemon; showing it is what keeps a reset
// visible instead of silent.
func formatWindow(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return time.Since(t).Round(time.Second).String()
}

// stripComments removes shell-style comments from CLI arguments.
// Everything from a bare "#" argument onward is dropped, so that
// inline notes work: ./marvel shift test/squad  # replace all workers
func stripComments(args []string) []string {
	for i, arg := range args {
		if i == 0 {
			continue // skip the binary name
		}
		if arg == "#" || strings.HasPrefix(arg, "#") {
			return args[:i]
		}
	}
	return args
}

// composerCell is the COMPOSER cell: the daemon's verdict word, or "-" where
// no pane was read.
func composerCell(s api.Session) string {
	if s.Composer == "" {
		return "-"
	}
	return s.Composer
}

// paneCell is the PANE cell: the daemon's pane-state word, or "-" where no
// pane was read.
func paneCell(s api.Session) string {
	if s.Pane == "" {
		return "-"
	}
	return s.Pane
}

// isUnwatched reports whether a harness state is one of the two coverage
// states, in which the watchdog could not examine the seat's pane.
func isUnwatched(state string) bool {
	return state == api.HarnessStateUncovered || state == api.HarnessStateControlFailed
}

// printBusBinary renders the binary rows of bus status (aae-orc-ktts0): the
// path the supervisor execs and how it was chosen, where that path points,
// whether it is still there, and the version the running broker reports. A
// serving version that differs from the file on disk is named, as a
// diagnostic only.
func printBusBinary(w io.Writer, st bus.Status) {
	if st.Binary == "" {
		return
	}
	how := "looked up on PATH"
	if st.BinaryConfigured {
		how = "bus.binary"
	}
	_, _ = fmt.Fprintf(w, "binary:   %s (%s)\n", st.Binary, how)
	if st.BinaryRealpath != "" {
		_, _ = fmt.Fprintf(w, "realpath: %s\n", st.BinaryRealpath)
	}
	exists := "no"
	if st.BinaryExists {
		exists = "yes"
	}
	_, _ = fmt.Fprintf(w, "exists:   %s\n", exists)
	if st.ServingVersion == "" {
		return
	}
	if knownVersion(st.Version) && knownVersion(st.ServingVersion) && versionForm(st.ServingVersion) != versionForm(st.Version) {
		_, _ = fmt.Fprintf(w, "serving:  %s (differs from the binary on disk, %s; diagnostic only)\n", st.ServingVersion, st.Version)
		return
	}
	_, _ = fmt.Fprintf(w, "serving:  %s\n", st.ServingVersion)
}

// knownVersion is true for a version reading that names a version: neither
// empty nor the "unknown" a failed read gives.
func knownVersion(v string) bool { return v != "" && v != "unknown" }

// versionForm puts a version in the "v" form nats-server --version prints, so
// "2.14.6" and "v2.14.6" compare equal.
func versionForm(v string) string { return "v" + strings.TrimPrefix(v, "v") }
