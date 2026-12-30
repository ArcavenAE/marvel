// Package paths centralizes marvel's on-disk layout and permission rules.
//
// Layout (all under ~/.marvel/):
//
//	config.yaml                 client cluster config         0600
//	authorized_keys             daemon: authorized clients    0600
//	ssh_host_ed25519_key        daemon: host private key      0600
//	ssh_host_ed25519_key.pub    daemon: host public key       0644
//	known_hosts                 client: trusted servers       0644
//	keys/                       client: private keys dir      0700
//	keys/<name>                 client: private key           0600
//	keys/<name>.pub             client: public key            0644
//	log/                        daemon: log files dir         0700
//	log/daemon.log              daemon: tee'd stderr log      0600
//	run/                        daemon: runtime state dir     0700
//	run/daemon.pid              daemon: pid file              0644
//	run/marvel.sock             daemon: control socket        dir-scoped
//
// Modes follow OpenSSH conventions. Private material is 0600 or 0700;
// public material is 0644. The root directory is 0700.
//
// One name is derived here without being a file here: TmuxSocketName.
// tmux owns that socket's location; the layout owns the name, because
// the tmux server is an isolation boundary between daemons in the same
// way the control socket is.
//
// The control socket is protected by its directory, not by its own mode.
// Nothing in the tree chmods a socket, and with the common umask of 022
// net.Listen creates it 0755. run/ is 0700 and mode-checked, which is
// the same pattern tmux uses for /tmp/tmux-<uid>.
package paths

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Expected modes for each path kind.
const (
	ModeDir        os.FileMode = 0o700
	ModePrivate    os.FileMode = 0o600
	ModePublic     os.FileMode = 0o644
	ModeConfig     os.FileMode = 0o600
	ModeAuthorized os.FileMode = 0o600
	ModeKnownHosts os.FileMode = 0o644
)

// DefaultClientKeyName is the name used for the default client key.
const DefaultClientKeyName = "client_ed25519"

// Layout is a resolved view of marvel's paths rooted at a given home.
type Layout struct {
	// Home is the ~/.marvel directory.
	Home string
}

// Default returns the layout rooted at $MARVEL_HOME when that is set and not
// empty, and at $HOME/.marvel otherwise. Unset, it is what it always was.
func Default() (Layout, error) {
	if v := os.Getenv(HomeEnv); v != "" {
		return ParseHome(v, HomeEnv)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Layout{}, fmt.Errorf("cannot determine home directory: %w", err)
	}
	return Layout{Home: filepath.Join(home, ".marvel")}, nil
}

// WithHome returns a layout rooted at the given path. Useful in tests.
func WithHome(home string) Layout {
	return Layout{Home: home}
}

// Config returns the path to config.yaml.
func (l Layout) Config() string { return filepath.Join(l.Home, "config.yaml") }

// AuthorizedKeys returns the path to the daemon's authorized_keys file.
func (l Layout) AuthorizedKeys() string { return filepath.Join(l.Home, "authorized_keys") }

// HostKey returns the path to the daemon's SSH host private key.
func (l Layout) HostKey() string { return filepath.Join(l.Home, "ssh_host_ed25519_key") }

// HostKeyPub returns the path to the daemon's SSH host public key.
func (l Layout) HostKeyPub() string { return l.HostKey() + ".pub" }

// KnownHosts returns the path to the client's known_hosts file.
func (l Layout) KnownHosts() string { return filepath.Join(l.Home, "known_hosts") }

// KeysDir returns the client keys directory.
func (l Layout) KeysDir() string { return filepath.Join(l.Home, "keys") }

// ClientKey returns the path to a client private key by name (no extension).
func (l Layout) ClientKey(name string) string { return filepath.Join(l.KeysDir(), name) }

// ClientKeyPub returns the path to the corresponding public key.
func (l Layout) ClientKeyPub(name string) string { return l.ClientKey(name) + ".pub" }

// DefaultClientKey returns the path to the default client private key.
func (l Layout) DefaultClientKey() string { return l.ClientKey(DefaultClientKeyName) }

// FailoverDir holds the failover decision and proposal logs, one directory per
// policy (docs/design/account-failover-policy.md section 4.1).
func (l Layout) FailoverDir() string { return filepath.Join(l.Home, "failover") }

// LogDir returns the daemon's log directory.
func (l Layout) LogDir() string { return filepath.Join(l.Home, "log") }

// RunDir returns the daemon's runtime-state directory (pid file, etc.).
func (l Layout) RunDir() string { return filepath.Join(l.Home, "run") }

// StateDir returns the daemon's durable-state directory. Hosts the
// bbolt-backed L2 WAL added in aae-orc-k4e4 (orc finding-050).
func (l Layout) StateDir() string { return filepath.Join(l.Home, "state") }

// ViewsDir is where per-seat read-only views live, one directory per
// session key (docs/design/readonly-view.md section 3).
func (l Layout) ViewsDir() string { return filepath.Join(l.StateDir(), "views") }

// RegisterDir is where the seat register's pull file lives: the one file a
// supervisor with no marvel CLI reads (docs/design/seat-register.md, R15). It
// sits beside ViewsDir under the state directory, and the daemon creates it
// 0700.
func (l Layout) RegisterDir() string { return filepath.Join(l.StateDir(), "register") }

// HarnessHomesDir is the base for the per-session private harness homes. The
// name is "h" on purpose: a harness may open a unix socket under its home
// (codex puts its app-server control socket there), and the whole path has to
// stay under MaxUnixSocketPath, the 104-byte sun_path limit on macOS. A longer
// name spends bytes the marvel home's own length may already need. See
// session.defaultHarnessHomeDir.
func (l Layout) HarnessHomesDir() string { return filepath.Join(l.Home, "h") }

// PoliciesDir is the base for the projected settings files the daemon writes on
// a seat's behalf. It, StreamsDir and OverlaysDir sit under the marvel home,
// which is private to this user, so a launch does not depend on the shared temp
// directory (aae-orc-bc107).
func (l Layout) PoliciesDir() string { return filepath.Join(l.Home, "p") }

// StreamsDir is the base for the stream pipes.
func (l Layout) StreamsDir() string { return filepath.Join(l.Home, "s") }

// OverlaysDir is the base for the backend overlays.
func (l Layout) OverlaysDir() string { return filepath.Join(l.Home, "o") }

// SecretsDir is the base for the per-seat secret files: the heartbeat token and
// the bus password, one random name per launch. It sits under the marvel home,
// which is private to this user and which nothing sweeps, and not under the
// shared temp directory, which macOS purges after three days. Its name differs
// from run/seat-secrets, the FIFO hand-over, which has another lifecycle.
func (l Layout) SecretsDir() string { return filepath.Join(l.RunDir(), "launch-secrets") }

// VersionsDir holds the version store: the prior build the direct install
// channel keeps when it replaces one, and the record naming the active and
// prior builds (docs/design/zero-downtime-upgrade.md section 5).
func (l Layout) VersionsDir() string { return filepath.Join(l.Home, "versions") }

// VersionRecord returns the path to the record naming the active and prior builds.
func (l Layout) VersionRecord() string { return filepath.Join(l.VersionsDir(), "record.json") }

// DaemonBolt returns the canonical path for the daemon's bbolt L2 file.
func (l Layout) DaemonBolt() string { return filepath.Join(l.StateDir(), "marvel.bolt") }

// DaemonLog returns the canonical path for the daemon's stderr-tee log.
func (l Layout) DaemonLog() string { return filepath.Join(l.LogDir(), "daemon.log") }

// DaemonPid returns the canonical path for the daemon's pid file.
func (l Layout) DaemonPid() string { return filepath.Join(l.RunDir(), "daemon.pid") }

// RuntimeSocket returns the daemon's control socket path for this
// layout: ~/.marvel/run/marvel.sock.
//
// It is a Layout method rather than a free function because the socket
// is the isolation unit for concurrent daemons. The previous free
// function resolved to $XDG_RUNTIME_DIR/marvel.sock or /tmp/marvel.sock
// independent of HOME, had no callers outside its own test, and its live
// branch on Darwin was the /tmp one. A machine-global socket is what let
// a second daemon answer for the first, and it is why the pid-file guard
// (which is HOME-scoped, and does run on every normal start) could not
// protect it. See docs/design/daemon-isolation.md and aae-orc-t6da.
func (l Layout) RuntimeSocket() string {
	return filepath.Join(l.RunDir(), "marvel.sock")
}

// TmuxSocketName returns the tmux server socket NAME for this layout,
// consumed as `tmux -L <name>`. It is a name, not a path: tmux places
// the socket file itself, under its own per-uid directory.
//
// It lives here, beside RuntimeSocket, because the tmux session prefix
// is the second machine-global namespace that escaped the HOME-rooted
// layout, and it is the destructive one: a second daemon reached the
// first daemon's entire running fleet through the shared default tmux
// server. Deriving the name from Layout.Home gives each HOME its own
// tmux server, so two daemons no longer see each other's sessions at
// all. See docs/design/daemon-isolation.md decision 4 and aae-orc-by6j.
//
// Three constraints the derivation has to respect, all measured:
//
//   - It must be short. A 109-byte name was refused by tmux with "File
//     name too long", and marvel emitted nothing at all: sessions simply
//     stayed pending. This one is 15 bytes regardless of how deep Home is.
//   - It must be stable across daemon restarts under the same HOME, or
//     adopt-on-restart breaks and every restart orphans its own fleet.
//     sha256 of Home is a pure function of the layout.
//   - It must differ between HOMEs, which is the whole point.
//
// The scheme (marvel- plus the first 8 hex of sha256(Home)) is an
// implementation choice; the constraints are not. Four bytes of hash is
// not a collision guarantee, and it does not have to be: a collision
// would put two HOMEs on one tmux server, which is exactly today's
// behavior for every HOME.
func (l Layout) TmuxSocketName() string {
	return "marvel-" + l.Tag()
}

// Tag is a short identifier for this layout: the first 8 hex digits of
// sha256(Home). It carries the three constraints documented on
// TmuxSocketName (short, stable across restarts under one HOME, distinct
// between HOMEs) without the tmux-specific prefix.
//
// It is exported because those constraints are not tmux's alone. Any
// daemon-owned name outside the ~/.marvel tree faces them: it has to
// separate concurrent daemons, and it has to survive a restart, because
// the agents a daemon leaves running keep using the names the previous
// process handed them. The process id satisfies the first and fails the
// second, so a name keyed on it silently changes identity at every start.
func (l Layout) Tag() string {
	sum := sha256.Sum256([]byte(l.Home))
	return hex.EncodeToString(sum[:4])
}

// MaxUnixSocketPath is the ceiling on a Unix-domain socket path,
// sun_path in sockaddr_un: 104 bytes on Darwin, 108 on Linux. We assert
// against the smaller of the two everywhere so a path that works on a
// developer's Mac cannot be one that only works there.
//
// The home-derived path measures 48 bytes, so this is a guardrail
// against deep automounts and long CI checkouts rather than a current
// problem. It is not theoretical: a 136-byte path under a session
// scratchpad and a 109-byte tmux socket name were both hit by accident
// while probing this, and the tmux one failed silently.
const MaxUnixSocketPath = 104

// IsTCPAddr reports whether an address is host:port rather than a Unix
// socket path. A colon is the whole rule.
//
// This is the single definition of that rule, and it lives here because
// paths owns the socket and because both internal/config and
// internal/daemon already import this package, so sharing it adds no
// dependency edge. It was three inline copies before: the daemon's
// listen and dial routing, this package's length check, and the client's
// self-report comparison. Marvel #122 exists partly to delete a socket
// default that survived a fix because it was declared twice, so a rule
// with three encodings is the same defect one layer up.
//
// A Unix socket path containing a colon would be misread as TCP. That is
// the behavior every copy already had, and keeping it in one place is
// what makes it changeable.
func IsTCPAddr(addr string) bool {
	return strings.Contains(addr, ":")
}

// CheckSocketPath rejects a Unix socket path the kernel would truncate.
// TCP addresses are not checked.
func CheckSocketPath(path string) error {
	if IsTCPAddr(path) {
		return nil
	}
	if len(path) > MaxUnixSocketPath {
		return fmt.Errorf(
			"socket path is %d bytes, over the %d-byte limit for a unix socket: %s",
			len(path), MaxUnixSocketPath, path)
	}
	return nil
}

// EnsureHome creates ~/.marvel/ if it does not exist, with mode 0700.
// If it exists, verifies (but does not repair) its mode.
func (l Layout) EnsureHome() error {
	return ensurePrivateDir(l.Home)
}

// EnsureKeysDir creates ~/.marvel/keys/ if it does not exist, with mode 0700.
func (l Layout) EnsureKeysDir() error {
	if err := l.EnsureHome(); err != nil {
		return err
	}
	return ensurePrivateDir(l.KeysDir())
}

// EnsureLogDir creates ~/.marvel/log/ if it does not exist, with mode 0700.
func (l Layout) EnsureLogDir() error {
	if err := l.EnsureHome(); err != nil {
		return err
	}
	return ensurePrivateDir(l.LogDir())
}

// EnsureRunDir creates ~/.marvel/run/ if it does not exist, with mode 0700.
func (l Layout) EnsureRunDir() error {
	if err := l.EnsureHome(); err != nil {
		return err
	}
	return ensurePrivateDir(l.RunDir())
}

// EnsureStateDir creates ~/.marvel/state/ if it does not exist, with mode 0700.
func (l Layout) EnsureStateDir() error {
	if err := l.EnsureHome(); err != nil {
		return err
	}
	return ensurePrivateDir(l.StateDir())
}

// EnsureVersionsDir creates the version store directory at 0700 if missing.
func (l Layout) EnsureVersionsDir() error {
	if err := l.EnsureHome(); err != nil {
		return err
	}
	return ensurePrivateDir(l.VersionsDir())
}

// ensurePrivateDir creates dir at ModeDir (0700) if missing. If it
// exists, returns nil without repairing — callers use Audit/Repair for
// that. Does not alter existing-directory permissions.
func ensurePrivateDir(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s exists but is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, ModeDir); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	// MkdirAll honours umask; force the mode we want.
	if err := os.Chmod(dir, ModeDir); err != nil {
		return fmt.Errorf("chmod %s: %w", dir, err)
	}
	return nil
}

// Kind labels the role of a path for permission auditing.
type Kind int

const (
	KindDir Kind = iota
	KindPrivate
	KindPublic
	KindAuthorized
	KindKnownHosts
	KindConfig
	KindLog // same mode policy as KindAuthorized (0600)
	KindPid // same mode policy as KindKnownHosts (0644)
)

// ExpectedMode returns the canonical mode for a path kind.
func ExpectedMode(k Kind) os.FileMode {
	switch k {
	case KindDir:
		return ModeDir
	case KindPrivate:
		return ModePrivate
	case KindPublic:
		return ModePublic
	case KindAuthorized, KindLog:
		return ModeAuthorized
	case KindKnownHosts, KindPid:
		return ModeKnownHosts
	case KindConfig:
		return ModeConfig
	}
	return 0
}

// Issue describes a single permission or ownership problem.
type Issue struct {
	Path    string
	Kind    Kind
	Want    os.FileMode
	Got     os.FileMode
	Missing bool
	Reason  string
}

func (i Issue) Error() string {
	if i.Missing {
		return fmt.Sprintf("%s: missing", i.Path)
	}
	return fmt.Sprintf("%s: mode %o, want %o (%s)", i.Path, i.Got, i.Want, i.Reason)
}

// CheckMode checks whether path has acceptable mode for its kind.
// For private material (0600/0700), any group or other bits are an error.
// For public material (0644), group/other read is allowed.
func CheckMode(path string, kind Kind) (*Issue, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Issue{Path: path, Kind: kind, Want: ExpectedMode(kind), Missing: true, Reason: "missing"}, nil
		}
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}

	got := info.Mode().Perm()
	want := ExpectedMode(kind)

	// Strictness: for private kinds, reject any bits outside 0700 for dirs
	// or 0600 for files. For public kinds, require exactly 0644.
	switch kind {
	case KindDir:
		if got&0o077 != 0 {
			return &Issue{Path: path, Kind: kind, Want: want, Got: got, Reason: "group/other access on private directory"}, nil
		}
	case KindPrivate, KindConfig, KindAuthorized, KindLog:
		if got&0o077 != 0 {
			return &Issue{Path: path, Kind: kind, Want: want, Got: got, Reason: "group/other access on private file"}, nil
		}
	case KindPublic, KindKnownHosts, KindPid:
		// Allow 0644; warn only if writable by group/other.
		if got&0o022 != 0 {
			return &Issue{Path: path, Kind: kind, Want: want, Got: got, Reason: "group/other writable"}, nil
		}
	}
	return nil, nil
}

// Audit returns a list of permission issues across marvel's on-disk state.
// Paths that do not exist yet are not reported as missing (that is the
// caller's concern) — only paths that exist but have wrong modes.
func (l Layout) Audit() ([]Issue, error) {
	checks := []struct {
		path string
		kind Kind
	}{
		{l.Home, KindDir},
		{l.KeysDir(), KindDir},
		{l.LogDir(), KindDir},
		{l.RunDir(), KindDir},
		{l.Config(), KindConfig},
		{l.AuthorizedKeys(), KindAuthorized},
		{l.HostKey(), KindPrivate},
		{l.HostKeyPub(), KindPublic},
		{l.KnownHosts(), KindKnownHosts},
		{l.DaemonLog(), KindLog},
		{l.DaemonPid(), KindPid},
	}

	var issues []Issue
	for _, c := range checks {
		issue, err := CheckMode(c.path, c.kind)
		if err != nil {
			return nil, err
		}
		if issue != nil && !issue.Missing {
			issues = append(issues, *issue)
		}
	}

	// Walk keys/ to include any additional client key files.
	keysDir := l.KeysDir()
	if info, err := os.Stat(keysDir); err == nil && info.IsDir() {
		entries, err := os.ReadDir(keysDir)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", keysDir, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			p := filepath.Join(keysDir, e.Name())
			var kind Kind
			if filepath.Ext(e.Name()) == ".pub" {
				kind = KindPublic
			} else {
				kind = KindPrivate
			}
			issue, err := CheckMode(p, kind)
			if err != nil {
				return nil, err
			}
			if issue != nil && !issue.Missing {
				issues = append(issues, *issue)
			}
		}
	}
	return issues, nil
}

// Repair attempts to chmod each reported issue back to its expected mode.
// Returns any issues that could not be repaired.
func (l Layout) Repair(issues []Issue) []Issue {
	var remaining []Issue
	for _, i := range issues {
		if i.Missing {
			remaining = append(remaining, i)
			continue
		}
		if err := os.Chmod(i.Path, i.Want); err != nil {
			i.Reason = fmt.Sprintf("chmod failed: %v", err)
			remaining = append(remaining, i)
		}
	}
	return remaining
}

// VerifyPrivateKeyMode refuses to use a private key whose mode is too open.
// OpenSSH behavior: bail out if the key is group- or world-accessible.
func VerifyPrivateKeyMode(path string) error {
	issue, err := CheckMode(path, KindPrivate)
	if err != nil {
		return err
	}
	if issue == nil {
		return nil
	}
	if issue.Missing {
		return fmt.Errorf("%s: no such file", path)
	}
	return fmt.Errorf(
		"permissions %o for %q are too open; run: chmod 600 %s",
		issue.Got, path, path,
	)
}

// RefuseTCPListen rejects a TCP listen address. The daemon serves every
// connection on its listener as the local admin, so a network listener would
// put credential reveal, token minting, run and re-exec in reach of the
// network with no authentication. The authenticated remote route is the
// mrvl:// listener (marvel daemon --mrvl) or an ssh:// tunnel to the unix
// socket.
func RefuseTCPListen(addr string) error {
	if !IsTCPAddr(addr) {
		return nil
	}
	return fmt.Errorf(
		"refusing to listen on %q: the daemon serves every connection on its listener as the local admin, "+
			"so a TCP listener would expose it to the network; give a unix socket path, "+
			"and reach a remote daemon with --mrvl (mrvl://host) or an ssh:// tunnel", addr)
}
