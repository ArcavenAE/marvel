// Package session manages session lifecycle — creating and destroying
// sessions by coordinating the API store, tmux driver, and runtime adapters.
package session

import (
	"context"
	"crypto/pbkdf2"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/childproof"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/runtime"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
	"github.com/arcavenae/marvel/internal/seatsecret"
	"github.com/arcavenae/marvel/internal/tmux"
	"github.com/arcavenae/marvel/internal/usage"
	"github.com/arcavenae/marvel/internal/view"
)

// Manager creates and destroys sessions.
type Manager struct {
	// startOf reads a process's start time. Nil reads the kernel.
	startOf func(pid int) (string, error)

	// refusedMu guards refused: the directory a spawn of each team and role was
	// last refused for, so the event is emitted once per change and not once per
	// reconcile tick.
	refusedMu sync.Mutex
	refused   map[string]*refusal
	// failures remembers the last unreadable policy settings file reported per
	// session, so a standing failure is one event and not one per reconcile.
	failures settingsFileFailures
	// Clock is the time source for refusal bookkeeping; nil means time.Now.
	Clock func() time.Time
	// PreflightHook, when set, is told of each ExpirePasses and StopChecks,
	// so the daemon's and the controller's calls can be checked. Create tells it
	// "handover" and "attach".
	PreflightHook func(call string)
	// checkStop ends running pre-flight checks, checksStopped says none may
	// start, and checksRunning counts those not yet reaped. All but the last
	// are under libraryMu.
	checkStop     chan struct{}
	checksStopped bool
	checksRunning sync.WaitGroup
	// BearerReader says whether a bearer variable is set in the tmux
	// environment a session's pane inherits; nil means the driver. A test sets
	// it to make tmux unable to answer.
	BearerReader func(tmuxSession, name string) tmux.BearerPresence
	// HomeReader reads the value of a config home variable in the tmux
	// environment. Nil asks the driver; tests set it.
	HomeReader func(tmuxSession, name string) (string, tmux.BearerPresence)
	// LookPath finds the container runtime CLI; nil means exec.LookPath.
	LookPath func(string) (string, error)
	// GOOS is the host OS a sandbox profile is checked against; empty means the
	// running one. SandboxExec is the sandbox-exec path; empty means
	// /usr/bin/sandbox-exec. SandboxDir holds the per-launch profile copies;
	// empty means a directory under marvel's own run directory. RealHome is the
	// home of the user marvel runs as; empty means read it from the user
	// database. All four are seams for tests.
	GOOS        string
	SandboxExec string
	SandboxDir  string
	RealHome    string
	// TCCDeny turns on the default deny of the macOS privacy folders and network
	// volumes for every seat whose role does not opt out. The daemon sets it; a
	// zero Manager leaves launches as they were. NetMounts lists the network
	// mount points at launch; nil means read the host's mount table. A seam for
	// tests.
	TCCDeny bool
	// SeatSecrets, SeatSecretDir and SeatSecretWait feed wrapSeatSecrets: where a
	// declared need's value comes from, the private directory its FIFO is made in,
	// and how long the pane and the writer wait for each other.
	SeatSecrets    SeatSecretSource
	SeatSecretDir  string
	SeatSecretWait time.Duration
	// revokeRead, when set, runs after a revoke has read its record. Tests use it.
	revokeRead func()

	// removedAtStart is the rows with no pane the last start pass removed.
	removedAtStart []api.Session

	// SpawnGate, when set, is called before a seat's pane is made and returns a
	// note when what it waits for did not finish, which the seat carries as its
	// SecretNote. A nil gate waits for nothing.
	SpawnGate func() string
	NetMounts func() []string
	// standing is why each role's start was last refused by a check, under
	// refusedMu.
	standing map[string]string
	// Libraries is what the library check reads: the roots, this marvel's
	// version and the accepted list. The daemon supplies it.
	Libraries LibraryHost
	// applyMu holds an apply back while a launch is between its last library
	// check and its pane. See WithApplyLock.
	applyMu sync.RWMutex
	// libraryMu guards libraryChecks, one check state per role.
	libraryMu     sync.Mutex
	libraryChecks map[string]*libraryCheck
	// libraryStale counts a role's out-of-date checks that are still running.
	libraryStale map[string]int
	// libraryEpoch counts, per role, the times its check was put out of date.
	libraryEpoch map[string]int
	// holdReported is each held role's last reported refusal, under refusedMu.
	holdReported map[string]string

	// roleReader replaces the store read that answers which role a session is
	// and whether it names a sandbox profile; nil means the store. A seam for
	// tests, so a second read can answer differently from the first.
	roleReader func(*api.Session) (api.Role, bool)

	store      *api.Store
	driver     TmuxDriver
	adapters   *runtime.Registry
	SocketPath string
	// Bus supplies the cluster's bus URL and, for a managed broker, each
	// team's credential for the session environment. Set by daemon.Start
	// from the cluster's bus section; nil when the cluster has none.
	Bus BusEnv
	// SeatCluster is the first segment of the seat URI (aae-orc-2pss4), the
	// daemon's own cluster entry name, set at bus attach. Empty means no URI.
	SeatCluster string
	// Events receives structured state-transition events. Nil is safe
	// (all emission sites use events.Emit which no-ops on nil) so tests
	// and callers that don't care about the event stream don't need to
	// wire a ring.
	Events events.Emitter
	// Views builds each seat's read-only views at spawn and removes them with
	// the session. Nil means no views are built.
	Views *view.Keeper
	// SessionEnded is called with a session's key when its process is gone or
	// being killed: a delete, a reaped pane, a failed kill. The credential
	// broker revokes the seat's tokens here. Nil means nothing is told.
	SessionEnded func(key string)
	// CredentialHelper is the path a seat's environment carries to its
	// credential helper. Empty means the cluster has no credential broker.
	CredentialHelper string
	// StreamDir holds the per-session FIFOs marvel reads agent output
	// from. Defaults to <marvel home>/s.
	// The pipes carry no content at rest, so nothing here needs to survive
	// a restart; NewFIFO replaces a leftover pipe rather than failing on it.
	StreamDir string
	// TokenDir holds the per-session heartbeat token files.
	TokenDir string
	// LegacyTokenDir is where seats launched before the secret files moved
	// under the marvel home hold theirs, so deleting a session also removes
	// the files that seat was started with. Empty skips it.
	LegacyTokenDir string
	// LegacyConfirmWindow is how long a legacy-path seat has, after an in-place
	// password restore, to show an admitted beat. Zero is a minute (secret_legacy.go).
	LegacyConfirmWindow time.Duration
	// sessionLocks holds each session's writer lock, by session key.
	sessionLocks sync.Map
	// sweepMu guards sweepLock, the flock the start-up sweep holds on a lock file
	// in the secrets directory for the manager's life (secret_sweep.go).
	sweepMu   sync.Mutex
	sweepLock *os.File
	// repairMu guards repairTotals, the restores of secret files since this
	// manager started by the cause that needed them, and passHashes, the
	// derived hash of each bus user's password as last seen (secret_repair.go).
	repairMu     sync.Mutex
	repairTotals map[string]int
	passHashes   map[string]passHashEntry
	// onsetOpen holds the file paths whose onset event has been emitted and
	// not yet cleared, so a standing condition on one file never hides the
	// onset of another, and a relaunch's new paths start their own.
	onsetOpen map[string]bool
	// secretHasher derives the hash the pass compares a password file's record
	// with. Nil is hashSecret; a test replaces it to count calls.
	secretHasher func(string) string
	// PreRecordDir is where a record with no recorded path holds its files:
	// the key-derived names #1628 wrote under <home>/t. This is an interim
	// legacy class that S6 (aae-orc-fe6d4) replaces with a marked
	// legacy-path state. Empty means the same directory as TokenDir.
	PreRecordDir string
	// ProjectionDir holds the per-session projected policy settings files
	// (finding-024's contract half). Defaults to <marvel home>/p. A seat
	// launched under an older default keeps the path it was started with,
	// recorded on the session as ProjectionPath, and re-projection writes
	// that path as well as this directory, so an adopted agent that goes on
	// reading the file it was launched with still sees a policy edit.
	ProjectionDir string
	// HarnessHomeDir holds the per-session private harness state homes
	// (aae-orc-ca7y). Defaults to <marvel home>/h (marvel#1142), a durable
	// base that no temp cleanup touches, and to the short per-layout temp
	// directory /tmp/marvel-h-<layout tag> only where that base is unusable
	// (see harnessHomeBase for why short). codex holds its home open for the
	// whole session, so the path must stay stable across a daemon restart or
	// an adopted agent's state would be orphaned.
	//
	// The login lives in the home (linked from the operator's), and a login is
	// not rebuilt without a human, which is why this is not a temp tier.
	HarnessHomeDir string
	// ownerCheck replaces ownedByMe in the home sweeps and the spawn-time base
	// check. It is unexported and unreachable from config, flags or the API;
	// only tests set it.
	ownerCheck func(os.FileInfo) bool
	// tempRoot replaces harnessTempRoot for the sweeps, so a test never reads
	// or removes anything under the real /tmp. Only tests set it.
	tempRoot string
	// Test seams for the codex home a seat gets for its login. nil means the
	// real call: a random name, the store, os.Symlink and os.Remove. homeLinked
	// runs after the link is made and before the launch.
	newHomeName   func() string
	homeRecordPut func(session, login, path string) error
	homeSymlink   func(target, link string) error
	homeRemove    func(path string) error
	homeLinked    func()
	// pendingHomes holds, for a seat and login, a new home that a failed launch
	// step left and that could not be removed.
	homeMu       sync.Mutex
	pendingHomes map[string]string
	// homePrepMu and startingHomes keep the home sweep off the home of a seat
	// that is starting (home_starting.go). homeMu guards startingHomes.
	homePrepMu    sync.Mutex
	startingHomes map[string]string
	removingHomes map[string]bool
	// skipBaseCheck turns the spawn-time check of the base a home goes in
	// (verifiedHomeBase) off. The check is on by default, so a constructor that
	// forgets this field fails safe. It is unexported and unreachable from
	// config, flags or the API; only tests set it, for a Manager literal whose
	// bases are temp directories that are not 0700.
	skipBaseCheck bool
	// baseChecked, when set, runs after a base passes the check and before the
	// home is made in it, so a test can remove the base in that window. Only
	// tests set it.
	baseChecked func(base string)
	// freeMemory replaces the platform reading of the host's free memory in
	// the spawn event, so a test sets a known value or none. Only tests set it.
	freeMemory func() (int, bool)
	// harnessChain is the ordered list of bases the daemon would choose from,
	// as defaultHarnessHomeDir saw it at start: the durable base, the old
	// per-layout temp base, then the per-user temp fallback.
	harnessChain []string
	// socketLimitOverride replaces paths.MaxUnixSocketPath for the check on a
	// recorded home. Zero means the platform's limit; only tests set it, so it
	// is unexported and unreachable from config, flags or the API.
	socketLimitOverride int
	// BackendOverlayDir holds the per-session backend settings overlays
	// (design-backend-swaps.md, Layer A). Defaults to <marvel home>/o,
	// overridable with MARVEL_BACKEND_OVERLAY_DIR so a shakedown
	// or an operator can point it at the design's on-repo location
	// (.session/backend-swaps/overlays). Marvel-owned and ephemeral: the
	// overlay is swept when its session is deleted, and a stale one left by
	// a crash is harmless (the next launch overwrites its own path). The
	// path must stay stable across a restart for the same reason
	// ProjectionDir does: an adopted agent keeps reading the --settings file
	// it was launched with.
	BackendOverlayDir string
	// Usage receives adapter events for token and context accounting.
	// Nil is safe, matching Events.
	Usage UsageObserver

	// instances tracks the live Instance per session key. Sessions
	// adopted from a previous daemon have no entry: their pane predates
	// this process, so marvel supervises them without observing them.
	// drains holds the usage tap for the same keys.
	imu       sync.Mutex
	instances map[string]*runtime.TmuxInstance
	drains    map[string]*usageDrain
	uncarried uncarriedCounts

	// killPane kills a pane that has no instance (an adopted session). It
	// is the driver's KillPane; a field so a test can make the kill fail
	// without wedging a real tmux server.
	killPane func(paneID string) error
	// paneStatus is the driver's PaneStatus, a field for the same reason.
	// Nil when there is no driver; Delete then treats the pane as live.
	paneStatus func(paneID string) (tmux.PaneStatus, error)
}

// byFile reports whether this session gets its heartbeat token by file. Every
// runtime does unless its adapter says no: the environment of a new tmux window
// is carried on the tmux command line, which every account on the host can
// read from the process table (aae-orc-xs6om).
func (m *Manager) byFile(sess *api.Session) bool {
	c, ok := m.adapters.Resolve(sess.Runtime.Name).(runtime.TokenFileCapable)
	return !ok || c.DeliversTokenByFile()
}

// tokenFilePath names the key-derived token file of a record with no recorded
// path, under PreRecordDir (or TokenDir). The name is a digest of the key, so
// two keys cannot collapse to one file and the key's own characters never reach
// the filesystem. A record with a recorded path never uses it.
func (m *Manager) tokenFilePath(key string) string {
	return m.secretFilePath(key, ".token")
}

// passFilePath is tokenFilePath for the bus password file.
func (m *Manager) passFilePath(key string) string {
	return m.secretFilePath(key, ".pass")
}

func (m *Manager) secretFilePath(key, ext string) string {
	dir := m.PreRecordDir
	if dir == "" {
		dir = m.TokenDir
	}
	if dir == "" {
		return ""
	}
	return secretFileIn(dir, key, ext)
}

func secretFileIn(dir, key, ext string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+ext)
}

// hexName is the pattern of a recorded secret file name: 128 random bits as 32
// lowercase hex digits.
var hexName = regexp.MustCompile(`^[0-9a-f]{32}$`)

// launchIDLen is the length of a launch id as newSecretName makes it.
const launchIDLen = 32

// newSecretName returns a random 128-bit name from crypto/rand.
func newSecretName() (string, error) {
	var b [16]byte
	if _, err := crand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// recordSecretPaths picks this launch's token and password file names and puts
// them on the record, so the same write that stores the hash stores where the
// files will be. With no secrets directory there are no paths to record.
func (m *Manager) recordSecretPaths(sess *api.Session) error {
	if m.TokenDir == "" {
		return nil
	}
	tok, err := newSecretName()
	if err != nil {
		return fmt.Errorf("name the token file: %w", err)
	}
	pass, err := newSecretName()
	if err != nil {
		return fmt.Errorf("name the password file: %w", err)
	}
	sess.TokenPath = filepath.Join(m.TokenDir, tok)
	sess.PassPath = filepath.Join(m.TokenDir, pass)
	return nil
}

// tokenPathOf is where the session's token file is: its recorded path, and
// recorded true, or for a record with none the key-derived path of the interim
// legacy class (S6, aae-orc-fe6d4, replaces it).
func (m *Manager) tokenPathOf(sess *api.Session) (path string, recorded bool) {
	if sess.TokenPath != "" {
		return sess.TokenPath, true
	}
	return m.tokenFilePath(sess.Key()), false
}

// passPathOf is tokenPathOf for the bus password file.
func (m *Manager) passPathOf(sess *api.Session) (path string, recorded bool) {
	if sess.PassPath != "" {
		return sess.PassPath, true
	}
	return m.passFilePath(sess.Key()), false
}

// secretsDir is the directory recorded secret files must be in: the configured
// one (MARVEL_TOKEN_DIR, or the layout's), and the layout's own when none is
// configured. Empty when there is no home to resolve.
func (m *Manager) secretsDir() string {
	if m.TokenDir != "" {
		return m.TokenDir
	}
	if l, err := paths.Default(); err == nil {
		return l.SecretsDir()
	}
	return ""
}

// checkSecretPath is the guard for every write and delete of a recorded secret
// file: an absolute, clean path that is a direct child of the secrets
// directory, named by the pattern, with neither the directory nor an existing
// file at the path a link.
func (m *Manager) checkSecretPath(path string) error {
	dir := m.secretsDir()
	switch {
	case dir == "":
		return errors.New("no secrets directory")
	case !filepath.IsAbs(path) || filepath.Clean(path) != path:
		return fmt.Errorf("secret path %q is not an absolute, clean path", path)
	case filepath.Dir(path) != filepath.Clean(dir):
		return fmt.Errorf("secret path %q is outside the secrets directory %s", path, dir)
	case !hexName.MatchString(filepath.Base(path)):
		return fmt.Errorf("secret path %q does not match the name pattern", path)
	}
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("secrets directory %s is a link", dir)
	}
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("secret path %q is not a regular file (a link, for one)", path)
	}
	return nil
}

// writeTokenFile writes the session's token for a by-file launch: the
// directory at mode 0700, the file at 0600, replaced by rename so a reader
// never sees half a token. A session with no token has no file and no error.
// The write, and the hash and fingerprint it leaves on sess (taken by lstat once
// the rename is done), happen under the session's writer lock.
func (m *Manager) writeTokenFile(sess *api.Session) (string, error) {
	path, recorded := m.tokenPathOf(sess)
	var out string
	var err error
	m.withSessionLock(sess.Key(), func() {
		out, err = m.writeSecretFile(path, recorded, sess.HeartbeatToken)
		if err == nil && out != "" {
			sess.TokenFileHash = api.HashHeartbeatToken(sess.HeartbeatToken)
			sess.TokenFileStat = fingerprintOfFile(out)
		}
	})
	return out, err
}

// writePassFile is writeTokenFile for the team's bus password.
func (m *Manager) writePassFile(sess *api.Session, password string) (string, error) {
	path, recorded := m.passPathOf(sess)
	var out string
	var err error
	m.withSessionLock(sess.Key(), func() {
		out, err = m.writeSecretFile(path, recorded, password)
		if err == nil && out != "" {
			sess.PassFileHash = hashSecret(password)
			sess.PassFileStat = fingerprintOfFile(out)
		}
	})
	return out, err
}

// writeSecretFile places value at path, in a private directory. A recorded
// path passes the guard first. An empty value has no file and no error.
func (m *Manager) writeSecretFile(path string, recorded bool, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if path == "" {
		return "", errors.New("no token directory")
	}
	if recorded {
		if err := m.checkSecretPath(path); err != nil {
			return "", err
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create token dir: %w", err)
	}
	// The directory is configurable (MARVEL_TOKEN_DIR), and a shared one such
	// as the temp directory is where another account could have made it first.
	// Unlike a harness home there is no safe fallback location for a secret,
	// so a directory that is a link, or not a private directory of this user,
	// is refused (compare harnessHomeBase).
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("stat token dir: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("secrets directory %s is a link", dir)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 || !ownedByMe(fi) {
		return "", fmt.Errorf("token dir %s is not a private directory of this user (mode %v)", dir, fi.Mode())
	}
	tmp, err := os.CreateTemp(dir, ".secret-*")
	if err != nil {
		return "", fmt.Errorf("create token file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod token file: %w", err)
	}
	if _, err := tmp.WriteString(value); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write token file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close token file: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", fmt.Errorf("place token file: %w", err)
	}
	return path, nil
}

// busPassEnv and busPassFileEnv are the director shim's two ways to be handed
// the team's bus password: the value, or the path of a file holding it.
const (
	busPassEnv     = "DIRECTOR_NATS_PASS"
	busPassFileEnv = "DIRECTOR_NATS_PASS_FILE"
)

// passwordByFile moves the bus password out of a launch environment into a
// private file and leaves only the file's path, so the password is not on the
// tmux command line. When the file cannot be written the launch carries no
// password at all, as for the token: falling back to the value would put the
// secret on the command line the file was meant to keep it off.
func (m *Manager) passwordByFile(sess *api.Session, env map[string]string) {
	pass, ok := env[busPassEnv]
	if !ok {
		return
	}
	delete(env, busPassEnv)
	path, err := m.writePassFile(sess, pass)
	if err != nil {
		log.Printf("session %s: bus password file: %v; launching without a bus password", sess.Key(), err)
		return
	}
	if path != "" {
		env[busPassFileEnv] = path
	}
}

// removeTokenFile removes the session's token file and its password file. A
// record with recorded paths loses exactly those, each through the guard. A
// record with none is the interim legacy class (S6, aae-orc-fe6d4): its
// key-derived files go, from the directory it was launched with and from the
// older temp-directory one. Best effort: a missing file is not an error.
func (m *Manager) removeTokenFile(sess api.Session) {
	key := sess.Key()
	if sess.TokenPath != "" || sess.PassPath != "" {
		for _, p := range []string{sess.TokenPath, sess.PassPath} {
			if p == "" {
				continue
			}
			if err := m.checkSecretPath(p); err != nil {
				log.Printf("warning: not removing secret file for %s: %v", key, err)
				continue
			}
			m.removeFile(key, p)
		}
		return
	}
	var derived []string
	if p := m.tokenFilePath(key); p != "" {
		derived = append(derived, p, m.passFilePath(key))
	}
	if m.LegacyTokenDir != "" {
		derived = append(derived, secretFileIn(m.LegacyTokenDir, key, ".token"), secretFileIn(m.LegacyTokenDir, key, ".pass"))
	}
	for _, p := range derived {
		m.removeFile(key, p)
	}
}

func (m *Manager) removeFile(key, p string) {
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		log.Printf("warning: remove secret file for %s: %v", key, err)
	}
}

// commitWritten stores the written hash and fingerprint a later write left on a
// copy of the record, so the stored record describes the file now on disk. It
// copies only the pair that was written (token, password, or both), because the
// copy can be stale for the other file, and only when the live record still
// names the same two files: a relaunch under the same key gets new paths, and a
// late restore for the old incarnation must not stamp its hash on the new one.
func (m *Manager) commitWritten(sess *api.Session, token, pass bool) {
	err := m.store.UpdateSession(sess.Key(), func(live *api.Session) error {
		if !samePaths(live, sess) {
			return api.ErrUnchanged
		}
		if token {
			live.TokenFileHash, live.TokenFileStat = sess.TokenFileHash, sess.TokenFileStat
		}
		if pass {
			live.PassFileHash, live.PassFileStat = sess.PassFileHash, sess.PassFileStat
		}
		return nil
	})
	if err != nil {
		log.Printf("session %s: record the written secret file: %v", sess.Key(), err)
	}
}

// samePaths reports whether two copies of a record name the same token and
// password files, which is what makes them the same incarnation of a seat.
func samePaths(a, b *api.Session) bool {
	return a.TokenPath == b.TokenPath && a.PassPath == b.PassPath
}

// resolveExisting resolves symlinks in the longest existing prefix of p and
// appends the rest, so a directory that is not made yet still compares against
// a resolved temp directory (macOS /var is a link to /private/var).
func resolveExisting(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// secretFile names which of a seat's two files is meant.
type secretFile int

const (
	tokenFile secretFile = iota
	passFile
)

// repairCause is why a file needs repair, "" for none.
type repairCause string

const (
	repairMissing     repairCause = "missing"
	repairHashChanged repairCause = "hash-changed"
	repairFingerprint repairCause = "fingerprint-changed"
)

// needsRepair compares a record against the lstat of its file (nil for no
// file) and never opens or hashes the file. For the token the written hash is
// compared with the record's current hash; for the password, with curPassHash,
// the pass's hash of the bus password for the recorded BusUser from memory,
// "" when none could be taken. An empty hash on either side, or a zero
// fingerprint, means nothing to compare.
func needsRepair(rec api.Session, f secretFile, cur *api.FileStat, curPassHash string) repairCause {
	if cur == nil {
		return repairMissing
	}
	var written, current string
	var stat api.FileStat
	switch f {
	case tokenFile:
		written, current, stat = rec.TokenFileHash, rec.HeartbeatTokenHash, rec.TokenFileStat
	case passFile:
		written, current, stat = rec.PassFileHash, curPassHash, rec.PassFileStat
	}
	if written != "" && current != "" && written != current {
		return repairHashChanged
	}
	if !stat.IsZero() && stat != *cur {
		return repairFingerprint
	}
	return ""
}

// sessionLock returns the session's writer lock, made on first use.
func (m *Manager) sessionLock(key string) *sync.Mutex {
	l, _ := m.sessionLocks.LoadOrStore(key, new(sync.Mutex))
	return l.(*sync.Mutex)
}

// withSessionLock runs fn under the session's writer lock, which covers the
// launch writes and every later write of that session's secret files. It is not
// reentrant: fn must not take the lock again.
func (m *Manager) withSessionLock(key string, fn func()) {
	l := m.sessionLock(key)
	l.Lock()
	defer l.Unlock()
	fn()
}

// tryWithSessionLock is withSessionLock for a pass that must not wait: it runs
// fn and reports true, or reports false when the lock is held.
func (m *Manager) tryWithSessionLock(key string, fn func()) bool {
	l := m.sessionLock(key)
	if !l.TryLock() {
		return false
	}
	defer l.Unlock()
	fn()
	return true
}

// Parameters of hashSecret. They are fixed so a value stored by one daemon run
// compares with the value another run computes; changing either one changes
// every stored PassFileHash, so a change is a migration. The salt is at least
// 16 bytes and the key 32, the floor of FIPS 140-3 for crypto/pbkdf2.
const (
	secretHashSalt       = "marvel/session/secret-file-hash/v1"
	secretHashIterations = 100_000
	secretHashKeyLen     = 32
)

// hashSecret is the hex PBKDF2-HMAC-SHA256 of a secret value, with the fixed
// salt and iteration count above. A fixed salt is acceptable here because the
// input is a bus password from bus.NewPassword: 256 bits from crypto/rand
// (internal/bus/render.go:253-259), a machine secret that no one chose, so a
// precomputed table has nothing to cover. The derivation replaces a bare sha256
// that CodeQL alert 38 (go/weak-sensitive-data-hashing) flagged, cleared in code
// by director's order of 2026-11-29.
//
// It never returns "": an empty value reads as "no written hash" and would turn
// the hash-changed check off without a sound. A failure of the derivation is
// a programming error (the constants above are valid), so it panics.
func hashSecret(v string) string {
	key, err := pbkdf2.Key(sha256.New, v, []byte(secretHashSalt), secretHashIterations, secretHashKeyLen)
	if err != nil {
		panic(fmt.Sprintf("session: derive secret hash: %v", err))
	}
	return hex.EncodeToString(key)
}

// fingerprintOfFile is the lstat fingerprint of the file at path, taken after
// it is in place. Zero when it cannot be taken.
func fingerprintOfFile(path string) api.FileStat {
	fi, err := os.Lstat(path)
	if err != nil {
		return api.FileStat{}
	}
	fp, _ := api.FingerprintOf(fi)
	return fp
}

// BackfillSecretFiles is the reconcile pass step for the written hash and
// fingerprint. A running record with recorded paths and no written hash, which an
// S1-only build leaves, is filled from lstat and from the record's own hashes: the
// token's written hash is HeartbeatTokenHash, the password's is the hash of the
// bus password for the recorded BusUser when the bus offers the lookup. It
// skips a launch in flight (state pending, or its session lock held), opens no
// file, restores no file and mints nothing. It returns how many records it filled.
func (m *Manager) BackfillSecretFiles() int {
	n := 0
	for _, sess := range m.store.ListSessions() {
		if !sess.State.CountsAsAlive() || sess.State == api.SessionPending {
			continue
		}
		key := sess.Key()
		m.tryWithSessionLock(key, func() {
			if m.backfillOne(sess) {
				n++
			}
		})
	}
	return n
}

func (m *Manager) backfillOne(sess api.Session) bool {
	var tokenFP, passFP api.FileStat
	var tokenHash, passHash string
	// A revoked seat's file holds the old token, so the current hash is not
	// what was written to it.
	if sess.TokenPath != "" && sess.TokenFileHash == "" && sess.HeartbeatTokenHash != "" && len(sess.HeartbeatRevoked) == 0 {
		if fp := fingerprintOfFile(sess.TokenPath); !fp.IsZero() {
			tokenFP, tokenHash = fp, sess.HeartbeatTokenHash
		}
	}
	if sess.PassPath != "" && sess.PassFileStat.IsZero() {
		if fp := fingerprintOfFile(sess.PassPath); !fp.IsZero() {
			passFP = fp
			if lookup, ok := m.Bus.(BusPasswordLookup); ok && sess.BusUser != "" {
				if pass, found := lookup.PasswordFor(sess.BusUser); found {
					passHash = m.passHashFor(sess.BusUser, pass)
				}
			}
		}
	}
	if tokenFP.IsZero() && passFP.IsZero() {
		return false
	}
	stamped := false
	err := m.store.UpdateSession(sess.Key(), func(live *api.Session) error {
		if !samePaths(live, &sess) {
			return api.ErrUnchanged // the store reads this as no change and returns nil
		}
		stamped = true
		if !tokenFP.IsZero() && live.TokenFileHash == "" {
			live.TokenFileHash, live.TokenFileStat = tokenHash, tokenFP
		}
		if !passFP.IsZero() && live.PassFileStat.IsZero() {
			live.PassFileHash, live.PassFileStat = passHash, passFP
		}
		return nil
	})
	if err != nil {
		log.Printf("session %s: backfill secret file records: %v", sess.Key(), err)
		return false
	}
	return stamped
}

// CheckSecretDirs raises an event at start when the MARVEL_TOKEN_DIR override
// points under the temp directory, which the OS purges.
func (m *Manager) CheckSecretDirs() {
	dir := os.Getenv("MARVEL_TOKEN_DIR")
	if dir == "" {
		return
	}
	tmp := os.TempDir()
	if !within(resolveExisting(dir), resolveExisting(tmp)) {
		return
	}
	log.Printf("secret files: MARVEL_TOKEN_DIR %s is under the temp directory %s, which the system purges", dir, tmp)
	events.Emit(m.Events, events.Event{
		Kind:     events.KindSecretDirInTemp,
		Severity: events.SeverityWarning,
		Actor:    m.actorID(),
		Message:  fmt.Sprintf("MARVEL_TOKEN_DIR %s is under the temp directory %s, which the system purges; seat secret files there can vanish", dir, tmp),
	})
}

func defaultTokenDir() string {
	if dir := os.Getenv("MARVEL_TOKEN_DIR"); dir != "" {
		return dir
	}
	layout, err := paths.Default()
	if err != nil {
		log.Printf("secret files: no marvel home to keep them in: %v", err)
		return ""
	}
	return layout.SecretsDir()
}

// legacyTempTokenDir is the temp-directory token directory seats launched
// before #1628 hold their files in. With no resolvable home there is none:
// secrets get no per-pid directory, which a later daemon could not find.
func legacyTempTokenDir() string {
	layout, err := paths.Default()
	if err != nil {
		return ""
	}
	return filepath.Join(os.TempDir(), "marvel-tokens-"+layout.Tag())
}

// preRecordTokenDir is where #1628 wrote key-derived files for a record with no
// recorded path (the interim legacy class, S6 aae-orc-fe6d4): the
// MARVEL_TOKEN_DIR override when it was set, else <home>/t.
func preRecordTokenDir() string {
	if dir := os.Getenv("MARVEL_TOKEN_DIR"); dir != "" {
		return dir
	}
	layout, err := paths.Default()
	if err != nil {
		return ""
	}
	return filepath.Join(layout.Home, "t")
}

// NewManager creates a session manager with the default runtime adapter registry.
func NewManager(store *api.Store, driver TmuxDriver) *Manager {
	// A nil *tmux.Driver inside the interface is not a nil interface, and the
	// manager reads nil as "no tmux".
	if d, ok := driver.(*tmux.Driver); ok && d == nil {
		driver = nil
	}
	m := &Manager{
		store:             store,
		driver:            driver,
		adapters:          runtime.NewRegistry(),
		StreamDir:         defaultStreamDir(),
		TokenDir:          defaultTokenDir(),
		LegacyTokenDir:    legacyTempTokenDir(),
		PreRecordDir:      preRecordTokenDir(),
		ProjectionDir:     defaultProjectionDir(),
		BackendOverlayDir: defaultBackendOverlayDir(),
		instances:         make(map[string]*runtime.TmuxInstance),
		drains:            make(map[string]*usageDrain),
	}
	m.HarnessHomeDir, m.harnessChain = harnessHomeDirs()
	if driver != nil {
		m.killPane = driver.KillPane
		m.paneStatus = driver.PaneStatus
	}
	return m
}

// defaultStreamDir keeps one daemon's pipes away from another's.
func defaultStreamDir() string {
	return seatDir("marvel-streams", paths.Layout.StreamsDir)
}

// defaultProjectionDir keeps one daemon's projected settings files away
// from another's.
func defaultProjectionDir() string {
	return seatDir("marvel-policies", paths.Layout.PoliciesDir)
}

// defaultHarnessHomeDir keeps one daemon's private harness homes away from
// another's. The home lives under the marvel home (`<home>/h`), which nothing
// sweeps, so a running seat's login does not vanish with a temp cleanup. Only
// when that base is unusable (too long for a harness's unix socket, or not a
// private directory of this user) does it fall back to the short temp base.
func defaultHarnessHomeDir() string {
	dir, _ := harnessHomeDirs()
	return dir
}

// harnessHomeDirs is defaultHarnessHomeDir with the whole chain of bases it
// chose from, in order, so a spawn that finds the chosen base no longer usable
// can fall to the next as the start would have.
func harnessHomeDirs() (dir string, chain []string) {
	fallback := daemonTempDir("marvel-harness-homes")
	layout, err := paths.Default()
	if err != nil {
		return fallback, []string{fallback}
	}
	legacy := legacyHarnessHomeBase(layout.Tag())
	chain = []string{layout.HarnessHomesDir(), legacy, fallback}
	if dir, ok := durableHarnessHomeBase(layout, paths.MaxUnixSocketPath); ok {
		return dir, chain
	}
	return harnessHomeBase(legacy, fallback), chain
}

// harnessTempRoot is where the per-layout temp bases live. It is the literal
// /tmp and not os.TempDir(): TMPDIR is a long per-user path on macOS, and the
// harness socket under a home has to fit the unix socket limit (see
// harnessHomeBase). The spawn path and the sweep both read it from here.
const harnessTempRoot = "/tmp"

// legacyHarnessHomeBase is the short temp base for one layout tag: the old
// default, and the fallback where the durable base is unusable.
func legacyHarnessHomeBase(tag string) string {
	return filepath.Join(harnessTempRoot, "marvel-h-"+tag)
}

// harnessHomeSocketReserve is what a harness may append under a home: the
// 12-hex leaf, then codex's control socket path.
const harnessHomeSocketReserve = len("/") + 12 + len("/app-server-control/app-server-control.sock")

// durableHarnessHomeBase returns the layout's harness-home base when it is
// private to this user and a socket under its homes stays under limit bytes.
// The length is checked on the resolved path, because a harness sees the real
// one, and as handed over, because a symlinked marvel home makes them differ.
// Anything else reports false and the caller uses the temp tier.
func durableHarnessHomeBase(layout paths.Layout, limit int) (string, bool) {
	if err := layout.EnsureHome(); err != nil {
		log.Printf("harness homes: cannot prepare %s, using the temp tier: %v", layout.Home, err)
		return "", false
	}
	dir := harnessHomeBase(layout.HarnessHomesDir(), "")
	if dir == "" {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		log.Printf("harness homes: cannot resolve %s, using the temp tier: %v", dir, err)
		return "", false
	}
	// A harness may use the path as handed to it or canonicalize it, and a
	// symlinked marvel home makes the two differ, so both must fit.
	for _, p := range []string{dir, resolved} {
		if n := len(p) + harnessHomeSocketReserve; n >= limit {
			log.Printf("harness homes: %s leaves %d bytes for a harness socket, limit %d, using the temp tier", p, n, limit)
			return "", false
		}
	}
	return dir, true
}

// harnessHomeBase picks where private harness homes live. The whole path
// has to be short, because a harness may open a unix socket under its home:
// codex 0.157's interactive TUI puts its app-server control socket at
// CODEX_HOME/app-server-control/app-server-control.sock, and under the old
// per-layout TMPDIR home on macOS that path ran 155 to 164 bytes against
// the 104-byte sun_path limit. Codex printed "path must be shorter than
// SUN_LEN" and exited before any hook ran (aae-orc-pt8k). /tmp is short on
// every platform marvel runs on; it is the fallback tier now.
//
// /tmp is shared, so the preferred base is used only if it is, or can be
// made, a private directory owned by this user. One that already exists
// with any other shape (a file, a link, someone else's directory, a mode
// wider than 0700) could be read or planted by another account, so the
// fallback is used instead and the reason is logged.
func harnessHomeBase(preferred, fallback string) string {
	if why, _ := privateDirRefusal(preferred, ownedByMe); why != "" {
		log.Printf("harness homes: %s: %s, using %s", preferred, why, fallback)
		return fallback
	}
	return preferred
}

// privateDirRefusal makes path with os.Mkdir at 0700 when it is absent, never
// MkdirAll, and then requires it to be a plain directory (not a link), mode
// exactly 0700, and owned by this user (mine). It returns why not, and whether
// that is a validation failure (something is there that is not ours) or an
// ordinary error (it could not be made or read).
func privateDirRefusal(path string, mine func(os.FileInfo) bool) (why string, validation bool) {
	if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
		return fmt.Sprintf("cannot create it: %v", err), false
	}
	return checkPrivateDir(path, mine)
}

// checkPrivateDir is the half of privateDirRefusal that reads: path must be a
// plain directory (not a link), mode exactly 0700, owned by this user.
func checkPrivateDir(path string, mine func(os.FileInfo) bool) (why string, validation bool) {
	fi, err := os.Lstat(path)
	switch {
	case err != nil:
		return fmt.Sprintf("cannot stat it: %v", err), false
	case !fi.IsDir():
		return "it is not a plain directory", true
	case fi.Mode().Perm() != 0o700:
		return fmt.Sprintf("its mode is %v, want 0700", fi.Mode().Perm()), true
	case !mine(fi):
		return "it is not owned by this user", true
	}
	return "", false
}

// privateLeafRefusal makes a seat's home directory with one Mkdir at 0700 and
// accepts an existing one, then requires it to pass checkPrivateDir, so a link
// or a directory of another user or mode is never followed or adopted. A base
// that is gone when the leaf is made (ENOENT) means it vanished after it was
// checked, which is the race the spawn-time check closes, so it is a
// validation failure (vanished) and not an ordinary error.
func privateLeafRefusal(path string, mine func(os.FileInfo) bool) (why string, validation, vanished bool) {
	if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
		if errors.Is(err, fs.ErrNotExist) {
			return "its base is gone", true, true
		}
		return fmt.Sprintf("cannot create it: %v", err), false, false
	}
	why, validation = checkPrivateDir(path, mine)
	return why, validation, false
}

// homeUnderVerifiedBase picks the base for this seat's home (verifiedHomeBase,
// from the base the home would be in) and makes the home in it. A home that was
// recorded under a base that failed is not kept: the same leaf is made under
// the base that passed. If the base vanishes between the check and the home,
// the selection runs once more; if it vanishes again the spawn is refused. A
// refusal is returned for every validation failure; ok is false with no refusal
// only for an ordinary error, which the caller also turns into a refusal. A
// home a sweep is removing is refused too, before anything is made at its path.
// The caller holds homePrepMu.
func (m *Manager) homeUnderVerifiedBase(key, dir, leaf string) (home string, ok bool, refusal string) {
	base := filepath.Dir(dir)
	for attempt := 0; attempt < 2; attempt++ {
		use, good, why := m.verifiedHomeBase(key, base)
		if why != "" {
			return "", false, why
		}
		if !good {
			return "", false, ""
		}
		if m.baseChecked != nil {
			m.baseChecked(use)
		}
		home = dir
		if use != base {
			home = filepath.Join(use, leaf)
		}
		if m.beingRemoved(home) {
			return "", false, removalRefusal(home)
		}
		// Before anything is made, so a refused launch leaves nothing, however
		// many names are tried.
		if why := homePathRefusal(use, os.Geteuid()); why != "" {
			return "", false, fmt.Sprintf("harness home base %s is not usable: %s%s", use, why, homePathEnding)
		}
		why, validation, vanished := privateLeafRefusal(home, m.mine)
		switch {
		case why == "":
			return home, true, ""
		case vanished:
			log.Printf("session %s: harness home base %s vanished after it was checked, selecting again", key, use)
		case validation:
			return "", false, fmt.Sprintf("harness home %s is not usable: %s", home, why)
		default:
			log.Printf("session %s: harness home %s: %s", key, home, why)
			return "", false, ""
		}
	}
	return "", false, "harness home base vanished twice after it was checked"
}

// mine reports whether fi belongs to this user, through the test seam.
func (m *Manager) mine(fi os.FileInfo) bool {
	if m.ownerCheck != nil {
		return m.ownerCheck(fi)
	}
	return ownedByMe(fi)
}

// verifiedHomeBase re-checks, at spawn, the base a home is about to be made in.
// The base was checked once at start, but a sweep, a temp cleaner or another
// user can remove it afterwards, and in a sticky /tmp any local user can then
// create a directory at that name. The candidates are the base itself, then the
// later bases of the start-time chain, and the first that passes the private
// directory check is used. If every candidate fails and at least one failed
// validation (something not ours is in the way), the spawn is refused: a seat
// is never given a home in a directory someone else may control, and never
// quietly handed the operator's own home instead. If every candidate only hit
// ordinary errors, ok is false and refusal is empty, and the caller takes the
// existing downgrade.
func (m *Manager) verifiedHomeBase(key, base string) (use string, ok bool, refusal string) {
	candidates := []string{base}
	start := slices.Index(m.harnessChain, m.HarnessHomeDir)
	if start < 0 {
		start = 0
	}
	for _, c := range m.harnessChain[start:] {
		if !slices.Contains(candidates, c) {
			candidates = append(candidates, c)
		}
	}
	var rejected []string
	for _, c := range candidates {
		why, validation := privateDirRefusal(c, m.mine)
		if why == "" {
			return c, true, ""
		}
		log.Printf("session %s: harness home base %s rejected at spawn: %s", key, c, why)
		if validation {
			rejected = append(rejected, fmt.Sprintf("%s (%s)", c, why))
		}
	}
	if len(rejected) > 0 {
		return "", false, "no usable harness home base: " + strings.Join(rejected, "; ")
	}
	return "", false, ""
}

// harnessHomeFor is the private home for one session key: a fixed-length
// name derived from the key, so the path stays short however long the
// workspace, team and role names are, and a restart under the same key
// lands back in the same place. The session record carries the path
// (harness_home), so the name need not be readable.
func (m *Manager) harnessHomeFor(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(m.HarnessHomeDir, hex.EncodeToString(sum[:6]))
}

// unusedHomeName is a random home name that nothing is at, for a home that must
// be new. It is random, not derived from the session key, so two launches under
// one key, as two firings of a scheduled role are, get different homes.
func (m *Manager) unusedHomeName() (string, bool) {
	for range 4 {
		name := m.homeName()
		if _, err := os.Lstat(filepath.Join(m.HarnessHomeDir, name)); errors.Is(err, fs.ErrNotExist) {
			return name, true
		}
	}
	return "", false
}

// defaultBackendOverlayDir keeps one daemon's backend overlays away from
// another's, or honors MARVEL_BACKEND_OVERLAY_DIR so a shakedown can point at
// the design's on-repo location (.session/backend-swaps/overlays).
func defaultBackendOverlayDir() string {
	if dir := os.Getenv("MARVEL_BACKEND_OVERLAY_DIR"); dir != "" {
		return dir
	}
	return seatDir("marvel-backend-overlays", paths.Layout.OverlaysDir)
}

// seatDir is the default for a directory the daemon writes a seat's files into:
// under the marvel home, which is private to this user and which nothing
// sweeps, so a running seat's file does not vanish with a temp cleanup. Where
// the home cannot be resolved it falls back to the per-layout temp directory.
// A seat launched before this default moved keeps the path it was started with,
// recorded on the session, and Reproject still writes it (aae-orc-bc107).
func seatDir(tempPrefix string, under func(paths.Layout) string) string {
	if layout, err := paths.Default(); err == nil {
		return under(layout)
	}
	return daemonTempDir(tempPrefix)
}

// daemonTempDir names a daemon-owned scratch directory that is unique per
// HOME and stable across restarts.
//
// Both properties are load-bearing, and the process id supplied only the
// first. A session outlives the daemon that spawned it: `marvel stop`
// leaves agents running and a restarted daemon adopts them, but an adopted
// agent keeps reading the settings file whose path it was launched with,
// and marvel records that path nowhere. Under a pid-keyed directory the
// new daemon computed a different path, so Reproject rewrote a file no
// agent was reading and a policy edit appeared to apply while changing
// nothing. The same keying orphaned a directory per daemon lifetime with
// nothing to remove them: 15 projection and 17 stream directories had
// accumulated in the development machine's temp directory when this was
// measured.
//
// Layout.Tag preserves the isolation the pid provided, because concurrent
// daemons are separated by HOME here: the control socket and the tmux
// server name already draw the boundary in the same place.
func daemonTempDir(prefix string) string {
	layout, err := paths.Default()
	if err != nil {
		// A per-process directory is worse than a per-layout one, but it
		// is better than refusing to build a manager over an unresolvable
		// home directory.
		return filepath.Join(os.TempDir(), fmt.Sprintf("%s-%d", prefix, os.Getpid()))
	}
	return filepath.Join(os.TempDir(), prefix+"-"+layout.Tag())
}

// marvelSessionPrefix is the tmux session name prefix marvel owns.
// Every tmux session named marvel-* is considered marvel-managed; a
// fresh daemon reclaims the prefix by killing any leftovers on startup.
const marvelSessionPrefix = "marvel-"

// tmuxSessionName returns the tmux session name for a workspace.
func tmuxSessionName(workspace string) string {
	return marvelSessionPrefix + workspace
}

// AdoptOrKill reconciles marvel-* tmux state against the recorded
// intent in the store. It is the attended form, behind `marvel reap
// --confirm`; a daemon start uses AdoptOrReclaim or AdoptOrLeave. For each
// marvel-* tmux session:
//
//   - If the workspace is NOT in the store, the whole tmux session is
//     killed (the pre-L2 clean-slate behavior for unrecorded workspaces).
//   - If the workspace IS in the store, panes are examined individually:
//     panes whose PaneID matches a recorded session are adopted (left
//     alive, no change to the recorded session). Panes that don't match
//     are killed.
//
// When the store has no records (in-memory-only mode, no OpenBolt
// call), no workspaces are recorded, so AdoptOrKill degenerates to
// kill-all — preserving the pre-L2 contract C12 behavior for the
// no-persistence path. This is the safety net: marvel still works
// without bolt, with the same restart semantics it had before
// Session 2 of aae-orc-k4e4 landed.
//
// The architectural pivot from finding-048 lands here: with L2 in
// use, recorded intent survives daemon restart and AdoptOrKill
// reconciles to it instead of destroying it.
//
// Returns counts of adopted and killed entities (sessions or panes)
// for observability. Logs at info on activity, errors per-entity
// without aborting the pass.
//
// See orc finding-050 (this session) and aae-orc-72u (the empirical
// orphan-pane bug that motivated the original kill-all behavior).
func (m *Manager) AdoptOrKill() (adopted, killed int, err error) {
	return m.reconcilePrefix(marvelSessionPrefix, KillUnrecorded)
}

// AdoptOrReclaim is the unattended form of AdoptOrKill, the one
// `marvel daemon --reclaim` runs at start.
// Nobody has seen a list before it runs, so it also leaves every session a
// client is attached to (docs/design/reap-and-finished-seats.md, R3).
func (m *Manager) AdoptOrReclaim() (adopted, killed int, err error) {
	return m.reconcilePrefix(marvelSessionPrefix, KillUnattended)
}

// AdoptOrLeave adopts panes matching recorded intent and LEAVES
// everything else running, reporting it rather than destroying it.
//
// This is the default posture, ratified 2026-08-07: err on silent
// accumulation, not silent destruction. An orphaned pane costs memory
// and clutter and can be reclaimed whenever an operator notices.
// Destroyed work cannot be recovered at all.
//
// The behavior this replaced killed any marvel-* session not in the
// starting daemon's records, which destroyed a second daemon's entire
// running fleet on an ordinary action with no confirmation. Measured
// 2026-08-06, independent of the socket and independent of the starting
// daemon's own state. See aae-orc-kvcs and
// docs/design/daemon-isolation.md decision 5.
//
// Reclaiming is still available, deliberately: `marvel daemon --reclaim`
// and the reaper verb.
func (m *Manager) AdoptOrLeave() (adopted, left int, err error) {
	return m.reconcilePrefix(marvelSessionPrefix, LeaveUnrecorded)
}

// UnrecordedPolicy is what a reconcile pass does with marvel-* tmux
// state that is not in this daemon's records.
type UnrecordedPolicy int

const (
	// LeaveUnrecorded reports unrecorded state and leaves it running.
	// The default.
	LeaveUnrecorded UnrecordedPolicy = iota
	// KillUnrecorded destroys it. Reachable only through an explicit
	// operator act: the reaper.
	KillUnrecorded
	// KillUnattended is KillUnrecorded for a pass nobody is watching,
	// `marvel daemon --reclaim`: a session with a client attached is left.
	KillUnattended
)

// spareReason says why an unattended pass must not destroy anything in the
// session, or "" when it may. Not knowing who is attached is not permission.
func (m *Manager) spareReason(policy UnrecordedPolicy, name string) string {
	if policy != KillUnattended {
		return ""
	}
	attached, err := m.driver.SessionAttached(name)
	switch {
	case err != nil:
		return fmt.Sprintf("could not tell whether a client is attached: %v", err)
	case attached:
		return "a client is attached"
	}
	return ""
}

// reportSpared records state an unattended reclaim left running, and why.
func (m *Manager) reportSpared(verb, actor, workspace, what, why string) {
	log.Printf("%s[%s]: left %s running: %s", verb, actor, what, why)
	events.Emit(m.Events, events.Event{
		Kind:      events.KindReconcileLeft,
		Severity:  events.SeverityWarning,
		Workspace: workspace,
		Actor:     actor,
		Message: fmt.Sprintf(
			"left %s running: %s. Reclaim with `marvel reap` if it is stale", what, why),
	})
}

// adoptOrKillPrefix preserves the kill-policy entry point for tests that
// assert the reclaim behavior against a unique prefix.
func (m *Manager) adoptOrKillPrefix(prefix string) (adopted, killed int, err error) {
	return m.reconcilePrefix(prefix, KillUnrecorded)
}

// reconcilePrefix is the prefix-parameterized core. Tests use a unique
// prefix so they don't collide with other tmux-using tests running in
// parallel packages.
func (m *Manager) reconcilePrefix(prefix string, policy UnrecordedPolicy) (adopted, acted int, err error) {
	names, err := m.driver.ListSessions()
	if err != nil {
		return 0, 0, fmt.Errorf("list tmux sessions: %w", err)
	}

	// Index recorded sessions by PaneID for O(1) lookup. Sessions whose
	// PaneID is empty (Pending, Crashed, or Failed) cannot be adopted
	// — there's nothing to match against — so they're skipped here.
	recordedByPane := make(map[string]string)
	for _, sess := range m.store.ListSessions() {
		if sess.PaneID != "" {
			recordedByPane[sess.PaneID] = sess.Key()
		}
	}

	actor := m.actorID()

	// The log lines name the policy, because the two passes differ only
	// in what they do to state they do not recognise, and a reader
	// diagnosing a missing fleet needs to know which one ran.
	verb, pastTense := "AdoptOrLeave", "left running"
	switch policy {
	case KillUnrecorded:
		verb, pastTense = "AdoptOrKill", "killed"
	case KillUnattended:
		verb, pastTense = "AdoptOrReclaim", "killed"
	}

	// A daemon start settles the rows a stopped launch left with no pane. It
	// runs first: a pane it takes over is adopted below, and a pane it holds
	// is left, under either start policy. `marvel reap` runs beside launches
	// in flight, so it settles nothing.
	var held map[string]bool
	if policy != KillUnrecorded {
		m.removedAtStart = nil
		held = m.settleRowsWithoutPane(names, prefix, actor, recordedByPane)
	}

	for _, name := range names {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		workspace := strings.TrimPrefix(name, prefix)

		// Workspace not recorded. Under the default policy this is
		// somebody else's, or our own leftovers, and either way it keeps
		// running and gets reported.
		if _, gerr := m.store.GetWorkspace(workspace); gerr != nil {
			if policy == LeaveUnrecorded {
				acted++
				log.Printf("%s[%s]: left tmux session %s running: workspace not in this daemon's records",
					verb, actor, name)
				events.Emit(m.Events, events.Event{
					Kind:      events.KindReconcileLeft,
					Severity:  events.SeverityWarning,
					Workspace: workspace,
					Actor:     actor,
					Message: fmt.Sprintf(
						"left tmux session %s running: workspace not in this daemon's records. "+
							"Reclaim with `marvel reap` if it is stale", name),
				})
				continue
			}
			if why := m.spareReason(policy, name); why != "" {
				m.reportSpared(verb, actor, workspace, "tmux session "+name, why)
				continue
			}
			if kerr := m.driver.KillSession(name); kerr != nil {
				log.Printf("%s[%s]: kill unrecorded session %s: %v", verb, actor, name, kerr)
				continue
			}
			acted++
			log.Printf("%s[%s]: killed unrecorded workspace tmux session %s", verb, actor, name)
			events.Emit(m.Events, events.Event{
				Kind:      events.KindReconcileKilled,
				Severity:  events.SeverityWarning,
				Workspace: workspace,
				Actor:     actor,
				Message: fmt.Sprintf(
					"killed tmux session %s: workspace not in this daemon's records", name),
			})
			continue
		}

		// Workspace recorded → check each pane against recorded intent.
		panes, lerr := m.driver.ListPanes(name)
		if lerr != nil {
			log.Printf("AdoptOrKill: list panes %s: %v", name, lerr)
			continue
		}
		for _, p := range panes {
			// The store is checked FIRST and without reference to the
			// Created marker. A recorded pane is ours by record, and
			// panes made by builds before the marker existed carry none:
			// fencing adoption on it would make the first restart after
			// an upgrade fail to adopt its own agents, which is the one
			// property this whole path exists to preserve.
			if sessKey, ok := recordedByPane[p.ID]; ok {
				adopted++
				m.recordPanePID(sessKey, p.ID, p.PID)
				m.noteAdoptedBootstrap(sessKey)
				if rec, gerr := m.store.GetSession(sessKey); gerr == nil {
					m.restoreSecretFilesFor(rec)
				}
				log.Printf("%s[%s]: adopted pane %s (session %s)", verb, actor, p.ID, sessKey)
				events.Emit(m.Events, events.Event{
					Kind:      events.KindReconcileAdopted,
					Workspace: workspace,
					Session:   sessKey,
					Actor:     actor,
					Message:   fmt.Sprintf("adopted pane %s", p.ID),
				})
				continue
			}

			// Unrecorded. Only panes marvel created are candidates for
			// anything past this point. tmux makes one base shell pane
			// per session and an operator can open more by hand; neither
			// is in the store, so before this fence both were reported
			// here and destroyed by the kill policy (#129). Skipped
			// silently rather than reported: a healthy fleet's own base
			// pane is not news, and reporting it is what left reap
			// unable to ever say clean.
			if !p.Created || held[p.ID] || held[name] {
				continue
			}

			if policy == LeaveUnrecorded {
				acted++
				log.Printf("%s[%s]: left pane %s running in workspace %s: not in this daemon's records",
					verb, actor, p.ID, workspace)
				events.Emit(m.Events, events.Event{
					Kind:      events.KindReconcileLeft,
					Severity:  events.SeverityWarning,
					Workspace: workspace,
					Actor:     actor,
					Message: fmt.Sprintf(
						"left pane %s running: not in this daemon's records. "+
							"Reclaim with `marvel reap` if it is stale", p.ID),
				})
				continue
			}
			if why := m.spareReason(policy, name); why != "" {
				m.reportSpared(verb, actor, workspace, "pane "+p.ID, why)
				continue
			}
			if kerr := m.driver.KillPane(p.ID); kerr != nil {
				log.Printf("%s[%s]: kill unrecorded pane %s: %v", verb, actor, p.ID, kerr)
				continue
			}
			acted++
			log.Printf("%s[%s]: killed unrecorded pane %s in workspace %s", verb, actor, p.ID, workspace)
			events.Emit(m.Events, events.Event{
				Kind:      events.KindReconcileKilled,
				Severity:  events.SeverityWarning,
				Workspace: workspace,
				Actor:     actor,
				Message: fmt.Sprintf(
					"killed pane %s: not in this daemon's records", p.ID),
			})
		}
	}

	if adopted > 0 || acted > 0 {
		log.Printf("%s[%s]: %d adopted, %d %s", verb, actor, adopted, acted, pastTense)
	}
	return adopted, acted, nil
}

// UnrecordedTmuxState returns the marvel-* tmux entities this daemon
// does not have records for: the ones AdoptOrLeave leaves running and
// AdoptOrKill would destroy.
//
// It exists so `marvel reap` can show an operator what they are about to
// lose before they lose it. Read-only, and deliberately computed the
// same way the reconcile pass computes it, so the preview and the action
// cannot disagree.
func (m *Manager) UnrecordedTmuxState() ([]string, error) {
	names, err := m.driver.ListSessions()
	if err != nil {
		return nil, fmt.Errorf("list tmux sessions: %w", err)
	}

	recordedByPane := make(map[string]string)
	for _, sess := range m.store.ListSessions() {
		if sess.PaneID != "" {
			recordedByPane[sess.PaneID] = sess.Key()
		}
	}

	var found []string
	for _, name := range names {
		if !strings.HasPrefix(name, marvelSessionPrefix) {
			continue
		}
		workspace := strings.TrimPrefix(name, marvelSessionPrefix)
		if _, gerr := m.store.GetWorkspace(workspace); gerr != nil {
			found = append(found, fmt.Sprintf("tmux session %s (whole workspace)", name))
			continue
		}
		panes, lerr := m.driver.ListPanes(name)
		if errors.Is(lerr, tmux.ErrTmuxTimeout) {
			// Leaving the session out would read as a session with nothing to
			// lose; the preview is incomplete and says so.
			return nil, fmt.Errorf("list panes %s: %w", name, lerr)
		}
		if lerr != nil {
			continue
		}
		for _, p := range panes {
			// Same fence as reconcilePrefix: only panes marvel created
			// can be candidates. This preview must agree with the action
			// exactly, or `marvel reap` lists something `reap --confirm`
			// will not destroy, or worse the reverse.
			if !p.Created {
				continue
			}
			if _, ok := recordedByPane[p.ID]; !ok {
				found = append(found, fmt.Sprintf("pane %s in workspace %s", p.ID, workspace))
			}
		}
	}
	return found, nil
}

// actorID identifies this daemon process in the log lines and events
// AdoptOrKill produces. Two daemons on one host append to the same
// ~/.marvel/log/daemon.log by default, so an unattributed line cannot be
// traced to the process that wrote it, and the daemon whose panes are
// killed records nothing itself. pid distinguishes processes; the socket
// path distinguishes the instances an operator addresses.
//
// SocketPath is set by daemon.Start before AdoptOrKill runs. It is empty
// in tests that drive the Manager directly, which is why the socket half
// is omitted rather than rendered blank.
func (m *Manager) actorID() string {
	if m.SocketPath == "" {
		return fmt.Sprintf("pid=%d", os.Getpid())
	}
	return fmt.Sprintf("pid=%d socket=%s", os.Getpid(), m.SocketPath)
}

// recordPanePID commits an adopted pane's pid to the recorded session.
// ListPanes already carries it; before this it was parsed and dropped,
// which left Session.PID zero for every session marvel adopted across a
// daemon restart and the process sampler with nothing to walk.
func (m *Manager) recordPanePID(sessKey, paneID, panePID string) {
	pid, err := strconv.Atoi(strings.TrimSpace(panePID))
	read := err == nil && pid > 0
	start := ""
	if read {
		start = m.adoptedStart(sessKey, paneID, pid)
	}
	if err := m.store.UpdateSession(sessKey, func(live *api.Session) error {
		if read {
			live.PID = pid
		}
		live.PanePIDStart = start
		return nil
	}); err != nil {
		log.Printf("AdoptOrKill: record pid %d for %s: %v", pid, sessKey, err)
	}
}

// PrepareViews starts building the views a role declares for a seat that is
// about to be created and reports whether the spawn may go ahead. The build runs
// in the background, off every lock; the call itself is quick and is made under
// the controller's. It is true when the views are built or have failed, or the
// spawn bound has run out. The controller defers the spawn to a later tick while
// it is false, so a slow remote never holds the controller's lock. A role with no
// views, or a manager with no keeper, is always ready.
func (m *Manager) PrepareViews(sess *api.Session, role *api.Role) bool {
	if m.Views == nil || role == nil || len(role.Views) == 0 {
		return true
	}
	return m.Views.Prepare(*sess, role.Views)
}

// Create creates a new session: registers it in the store, ensures the tmux
// session exists, and spawns a pane running the runtime command.
func (m *Manager) Create(sess *api.Session) (err error) {
	if err := m.checkExposure(sess); err != nil {
		return err
	}
	if err := m.checkSettingsFile(sess); err != nil {
		return err
	}
	if err := m.checkWorkDir(sess); err != nil {
		return err
	}
	if err := m.checkEnvPlaceholder(sess); err != nil {
		return err
	}
	if err := m.checkSecretArgs(sess); err != nil {
		return err
	}
	pass, err := m.checkLibraries(sess)
	if err != nil {
		return err
	}
	if pass != nil {
		// Whatever fails from here on stands for a while, so a start that
		// cannot work is not checked and tried again on every pass.
		pass.otherRuntime = !ownRuntime(sess.Runtime, pass.role.Runtime)
		defer func() {
			switch {
			case err != nil:
				m.holdVerdict(sess, pass, err)
			case !pass.otherRuntime:
				m.launchedFromPass(sess, pass)
			}
		}()
		if sess.Runtime.Command == "" {
			sess.Runtime.Command = "claude"
		}
		if sess.Runtime.Name == "" {
			sess.Runtime.Name = "claude"
		}
	}
	// The password file written for the check is this launch's from here: used
	// by the seat, or removed with the start that did not happen. A stop waits
	// until one or the other.
	var checkFile string
	// seatUp is set once the pane is there. Its files are then the seat's,
	// whatever fails afterwards.
	var seatUp bool
	settle := func() {}
	if pass != nil && pass.passFile != "" {
		// libraryPass counted this launch for StopChecks; settle ends it.
		settle = sync.OnceFunc(m.checksRunning.Done)
		checkFile, pass.passFile = pass.passFile, ""
		defer func() {
			if !seatUp {
				m.removeFile(sess.Key(), checkFile)
			}
			settle()
		}()
		m.preflightCalled("handover")
	}
	image, inContainer, err := m.containerPlacement(sess)
	if err != nil {
		return err
	}
	// Decided once, here: a seat that names a profile now is never started
	// from a plan that carries no sandbox (see unwrappedProfiledLaunch).
	profiled := m.roleNamesSandbox(sess)
	if err := m.checkSandbox(sess); err != nil {
		return err
	}
	if err := dropBearerEnv(sess); err != nil {
		return err
	}
	var definition *definitionPlan
	if pass != nil {
		if definition, err = m.planDefinition(sess, pass, inContainer); err != nil {
			return m.refusePass(sess, pass, err.Error(), localFault(err))
		}
	}
	sess.State = api.SessionPending
	sess.CreatedAt = m.now()

	// Mint the heartbeat token before the record exists, so no session is
	// ever in the store without one. The plaintext rides the caller's
	// pointer into planLaunch, where the adapter puts it in the pane's
	// environment; only the digest is stored.
	token, hash, terr := api.NewHeartbeatToken()
	if terr != nil {
		return fmt.Errorf("create session %s: %w", sess.Key(), terr)
	}
	sess.HeartbeatToken = token
	sess.HeartbeatTokenHash = hash
	sess.HeartbeatIssuedAt, sess.HeartbeatGeneration = m.now().UTC(), sess.Generation
	launch, lerr := newSecretName()
	if lerr != nil {
		return fmt.Errorf("create session %s: %w", sess.Key(), lerr)
	}
	sess.LaunchID = launch
	if err := m.recordSecretPaths(sess); err != nil {
		return fmt.Errorf("create session %s: %w", sess.Key(), err)
	}
	if checkFile != "" {
		sess.PassPath = checkFile
	}

	if err := m.store.CreateSession(sess); err != nil {
		return fmt.Errorf("create session %s: %w", sess.Key(), err)
	}

	tmuxSess := tmuxSessionName(sess.Workspace)
	if err := m.driver.NewSession(tmuxSess); err != nil {
		// No pane can follow, so a kept row would count as a seat.
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		return fmt.Errorf("ensure tmux session %s: %w", tmuxSess, err)
	}

	// The home the launch is given is kept from the sweep until this returns,
	// by which time the session record names it.
	defer m.doneStarting(sess.Key())
	if definition != nil {
		// Whatever refuses below, no file of a launch that did not happen stays.
		defer func() {
			if !seatUp {
				m.sweepLaunchFiles(sess.Key())
			}
		}()
		if err := m.writeLaunchFiles(sess, definition); err != nil {
			_ = m.store.DeleteSession(sess.Key())
			m.teardownViews(sess.Key())
			return m.refusePass(sess, pass, err.Error(), true)
		}
	}
	plan := m.planLaunch(sess, definition.launch())
	if plan.sandboxFail != nil {
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		return m.refuseSandbox(sess, plan.sandboxFail)
	}
	if plan.hold != nil {
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		return m.holdSpawn(sess, plan.hold)
	}
	if plan.homeRefusal != "" {
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		return m.refuseHome(sess, plan.homeRefusal, plan.homeRefusalKind)
	}
	m.clearHarnessHomeRefusal(sess)
	if plan.dirRefusal != "" {
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		return m.refuseSeatDir(sess, plan.dirRefusal)
	}
	m.clearSeatDirRefusal(sess)
	if plan.bootstrapRefusal != nil {
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		return m.refuseBootstrap(sess, plan.bootstrapRefusal)
	}
	m.clearBootstrapRefusal(sess)

	if definition != nil && !plan.definitionApplied {
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		why := plan.definitionFail
		if why == "" {
			why = "the launch could not be prepared from the definition"
		}
		return m.refusePass(sess, pass, why, plan.definitionMend)
	}

	// Layer A: write the per-session backend overlay for a role that declared a
	// non-default backend, and stamp its path so cast-launch.sh passes it as
	// claude --settings (design BT3). A build or write failure fails the launch
	// loudly rather than running on the wrong backend (finding-166 shape).
	overlayEnv, err := m.applyBackendOverlay(sess, &plan)
	if err != nil {
		_ = m.store.DeleteSession(sess.Key())
		m.teardownViews(sess.Key())
		// An overlay directory that is not private is a standing refusal like
		// the projection and stream ones, so describe lists it and the
		// controller does not log a plain error on every pass.
		var pde *privateDirError
		if errors.As(err, &pde) {
			return m.refuseSeatDir(sess, pde.Error())
		}
		return fmt.Errorf("create session %s: %w", sess.Key(), err)
	}
	// Classify the backend-selecting environment this session is launched into
	// (finding-031 / aae-orc-b2d0p; design R4). The pane inherits marvel's
	// process environment and layers the per-pane env map over it, and the
	// --settings overlay layers over both, so the effective value of a backend
	// switch is the overlay when present, then the constructed override, then
	// os.Getenv. backendClassifyLookup walks them in that order. Recorded on
	// the session so the window resolver can tell a direct-API window from a
	// redirected one.
	//
	// That the overlay outranks the pane env is measurement M2, to be verified
	// in the shakedown rather than assumed.
	lookup := backendClassifyLookup(overlayEnv, plan.env)
	sess.BackendRedirection = api.ClassifyBackendRedirection(lookup)
	// The named intent/actual pair for the backend-override loud-failure gate:
	// the operator's declared backend for this role, and the backend the
	// effective environment actually selects. The verification command reads
	// them back today; the spawn-time gate that will compare them and fail the
	// launch is BT5 (aae-orc-29f04) and is not in this branch. Recorded here so all three stay
	// consistent over the same environment.
	sess.BackendIntended = api.Backend(sess.Runtime.Backend)
	sess.BackendResolved = api.ResolveBackend(lookup)
	// How this session authenticates, which neither field above can show: the
	// IAM twins and their static counterparts set the same selector, and only
	// one of the two expires mid-shift (BT8). Read from what the role DECLARED
	// rather than from the environment, because a helper pointer and a profile
	// name are configuration while the credential itself is never marvel's to
	// see. Recorded for every session, overlay or not, so a default-mode
	// session reads as ambient rather than as unclassified.
	sess.BackendCredentialSource = api.ResolveBackendCredentialSource(backendOverlayFor(sess))
	m.recordAmbientBearer(sess, tmuxSess)

	// A seat that was profiled when it was checked, and whose plan carries
	// neither a staged sandbox nor a failure, is the bare command from one of
	// planLaunch's lookup fallbacks. It is refused, never started.
	if fail := m.unwrappedProfiledLaunch(sess, profiled, plan); fail != nil {
		_ = m.store.DeleteSession(sess.Key())
		m.sweepBackendOverlay(*sess)
		m.teardownViews(sess.Key())
		return m.refuseSandbox(sess, fail)
	}

	// A seat whose role names a sandbox-exec profile runs its prepared command
	// under it. This wraps whatever planLaunch built, the direct fallbacks
	// included, so no branch of it can start a profiled seat unsandboxed. A
	// profile and a container placement are refused together before this point.
	if plan.sandbox != nil {
		if fail := m.wrapInSandbox(sess, &plan); fail != nil {
			_ = m.store.DeleteSession(sess.Key())
			m.sweepBackendOverlay(*sess)
			m.teardownViews(sess.Key())
			_ = os.Remove(plan.sandbox.copyPath)
			return m.refuseSandbox(sess, fail)
		}
	}

	// A seat placed in a container runs its prepared command under the runtime.
	// This wraps whatever planLaunch built, the direct fallbacks included, so no
	// branch of it can start the seat on the host.
	if inContainer {
		if err := m.wrapInContainer(sess, &plan, image); err != nil {
			_ = m.store.DeleteSession(sess.Key())
			m.teardownViews(sess.Key())
			return fmt.Errorf("create session %s: %w", sess.Key(), err)
		}
	}

	// A role that declares a secret reads it from a private FIFO in its pane.
	// The pane is made only after the gate answers; a gate that gave up leaves its
	// note on the seat.
	gateNote := ""
	if m.SpawnGate != nil {
		gateNote = m.SpawnGate()
	}
	if role, ok := m.roleOf(sess); ok {
		m.wrapSeatSecrets(sess, role, &plan)
	}
	if gateNote != "" {
		if sess.SecretNote != "" {
			sess.SecretNote += "; "
		}
		sess.SecretNote += gateNote
	}

	// Log the exact command line we're about to exec so post-hoc
	// debugging has the argv — operators otherwise had to guess what
	// tmux new-window was actually running when a pane died quickly.
	// See ArcavenAE/marvel#9.
	// A definition launch carries recipe and parameter values, which are never
	// logged.
	if definition == nil {
		log.Printf("session %s exec: %s", sess.Key(), plan.command)
	} else {
		log.Printf("session %s exec: claude, from its definition", sess.Key())
	}

	// An apply can change the role between the first check and here, so it
	// is made again, and a refusal is undone as a failed spawn is. No apply
	// lands from here until the pane exists.
	m.applyMu.RLock()
	applyAllowed := sync.OnceFunc(m.applyMu.RUnlock)
	defer applyAllowed()
	lastErr := m.confirmLibraries(sess, pass)
	if lastErr == nil && definition != nil {
		if serr := m.recordLaunch(sess, pass, definition); serr != nil {
			lastErr = m.refusePass(sess, pass, serr.Error(), true)
		}
	}
	// Looked at last, after the gate, the lock and the spawn log: the age
	// counts from the end of the check.
	if lastErr == nil && pass != nil && m.now().Sub(pass.at) >= libraryPassFresh {
		lastErr = m.refuseLibrary(sess, "the library check was too old to start from by the time the pane was asked for")
	}
	if err := lastErr; err != nil {
		// No pane follows, so an apply need not wait for the clean-up.
		applyAllowed()
		if plan.stream != nil {
			discardSink(plan.stream.FIFO)
		}
		_ = m.store.DeleteSession(sess.Key())
		m.sweepBackendOverlay(*sess)
		m.teardownViews(sess.Key())
		return err
	}

	inst := runtime.NewTmuxInstance(runtime.TmuxConfig{
		Panes:       m.driver,
		TmuxSession: tmuxSess,
		Title:       sess.Name,
		SessionKey:  sess.Key(),
		LaunchID:    sess.LaunchID,
		HarnessHome: sess.HarnessHome,
		Dir:         sess.WorkDir,
		Command:     plan.command,
		Env:         plan.env,
		Stream:      plan.stream,
		// A headless run's terminal state is its exit code (ADR-010), and
		// tmux only carries that for a window it keeps. Interactive
		// windows keep closing on exit, as before.
		KeepOnExit: sess.Runtime.Mode == api.RuntimeModeHeadless,
	})
	// What the launch settled is stored before the pane exists, so a pane a
	// restart takes over has its harness home and session id on its row, and
	// a home sweep does not read a running seat's home as unused.
	if err := m.store.UpdateSession(sess.Key(), func(live *api.Session) error {
		commitLaunchRecord(live, sess, "", 0)
		live.State = api.SessionPending
		return nil
	}); err != nil {
		// No pane: one made now could run with no home on its row.
		applyAllowed()
		if plan.stream != nil {
			discardSink(plan.stream.FIFO)
		}
		_ = m.store.DeleteSession(sess.Key())
		m.sweepBackendOverlay(*sess)
		m.teardownViews(sess.Key())
		return fmt.Errorf("create session %s: store the launch record: %w", sess.Key(), err)
	}
	err = inst.Spawn(context.Background())
	applyAllowed()
	if err != nil {
		// Clean up store on failure. The overlay goes with it: this path never
		// reaches Delete, so without this the file outlives the failed spawn at
		// the same per-key path, and a later session with that key but a
		// different declared backend reads an overlay a crash left behind.
		_ = m.store.DeleteSession(sess.Key())
		m.sweepBackendOverlay(*sess)
		m.teardownViews(sess.Key())
		return fmt.Errorf("create pane for %s: %w", sess.Key(), err)
	}
	seatUp = true
	m.preflightCalled("attach")
	paneID := inst.PaneID()
	m.attachInstance(sess, inst)

	// A missing pid costs resource metrics for this session, nothing
	// else, so it is logged and not treated as a failed spawn.
	pid, perr := m.driver.PanePID(paneID)
	if perr != nil {
		log.Printf("session %s: pane pid unavailable: %v", sess.Key(), perr)
	}
	sess.PanePIDStart = ""
	if perr == nil {
		sess.PanePIDStart, _, _ = m.startBeside(paneID, pid)
		if sess.PanePIDStart == "" {
			log.Printf("session %s: pane start not saved, so a caller record will not name this seat", sess.Key())
		}
	}

	// Commit PaneID + PID + State=Running to the live session under the
	// store lock. Also update the caller's *api.Session so returning
	// pointers stay consistent for any downstream emission/logging that
	// references fields on sess. Per orc finding-032, the Store is the
	// sync boundary.
	if err := m.store.UpdateSession(sess.Key(), func(live *api.Session) error {
		commitLaunchRecord(live, sess, paneID, pid)
		return nil
	}); err != nil {
		return fmt.Errorf("update session %s post-create: %w", sess.Key(), err)
	}
	// A teardown can find the pane now, so a stop need not wait longer. The
	// failing returns above settle in the defer.
	settle()
	sess.PaneID = paneID
	sess.PID = pid
	sess.State = api.SessionRunning
	log.Printf("session %s running in pane %s", sess.Key(), paneID)
	m.recordResume(sess)
	if definition != nil {
		m.clearLibraryRefusal(sess.Workspace + "/" + sess.Team + "/" + sess.Role)
	}
	m.announceSpawn(sess, paneID, plan.firstPrompt, plan.sandbox)
	return nil
}

// paneStart is when the pane process at pid started.
func (m *Manager) paneStart(pid int) (string, error) {
	if m.startOf != nil {
		return m.startOf(pid)
	}
	// Identify reports the start even where it cannot read the rest.
	id, err := childproof.New().Identify(pid)
	if id.Start != "" {
		return id.Start, nil
	}
	return "", err
}

// startBeside reads the start to save with a pane's pid. stable is false where
// the pane's pid could not be read again or had changed, and then there is no
// start; moved says it was read and differs. start is also empty where it could
// not be read.
func (m *Manager) startBeside(paneID string, pid int) (start string, stable, moved bool) {
	start, err := m.paneStart(pid)
	again, againErr := m.driver.PanePID(paneID)
	if againErr != nil {
		return "", false, false
	}
	if again != pid {
		return "", false, true
	}
	if err != nil {
		return "", true, false
	}
	return start, true, false
}

// adoptedStart is the start an adoption saves. One already saved for the same
// pid stands, also when the pane's pid cannot be read again; it is dropped when
// the pid read back differs. Otherwise it is read, and only for a pane seen
// alive after the read: a dead pane's pid can belong to another process by now.
func (m *Manager) adoptedStart(sessKey, paneID string, pid int) string {
	saved := ""
	if was, err := m.store.GetSession(sessKey); err == nil && was.PID == pid {
		saved = was.PanePIDStart
	}
	start, stable, moved := m.startBeside(paneID, pid)
	switch {
	case saved != "" && moved:
		log.Printf("session %s: saved pane start dropped: the pane has another pid", sessKey)
		return ""
	case saved != "" && !stable:
		log.Printf("session %s: saved pane start kept: the pane's pid could not be read again", sessKey)
		return saved
	case !stable:
		return ""
	case saved != "":
		return saved
	}
	if st, err := m.driver.PaneStatus(paneID); err != nil || !st.Exists || st.Dead {
		return ""
	}
	return start
}

// commitLaunchRecord copies what a launch settled onto the stored session.
// It runs under the store lock, so every field the launch sets and a reader
// needs after the launch is copied here and nowhere else.
func commitLaunchRecord(live, sess *api.Session, paneID string, pid int) {
	live.PaneID = paneID
	live.Library = sess.Library
	live.PID = pid
	live.PanePIDStart = sess.PanePIDStart
	live.State = api.SessionRunning
	live.BackendRedirection = sess.BackendRedirection
	live.BackendIntended = sess.BackendIntended
	live.BackendResolved = sess.BackendResolved
	live.BackendCredentialSource = sess.BackendCredentialSource
	live.AmbientBearer = sess.AmbientBearer
	live.HomeSource, live.HomePath = sess.HomeSource, sess.HomePath
	live.BackendOverlayPath = sess.BackendOverlayPath
	// The projected file this launch was started with, kept so a policy
	// edit still reaches it after the projection directory moves.
	live.ProjectionPath = sess.ProjectionPath
	// What marvel named this launch, kept so the binding survives a
	// daemon restart. Empty when the runtime has no id pin.
	live.HarnessSessionID = sess.HarnessSessionID
	// The broker user the launch logged in as, so a missing password file is
	// restored for that user and not for the one Credential names later.
	live.BusUser = sess.BusUser
	// What the launch wrote and how the files looked afterwards, so a later
	// pass compares records and never opens a file.
	live.TokenFileHash, live.TokenFileStat = sess.TokenFileHash, sess.TokenFileStat
	live.PassFileHash, live.PassFileStat = sess.PassFileHash, sess.PassFileStat
	// Where this session's harness state lives, kept so the binding
	// survives a daemon restart. Empty when the runtime shares the
	// operator's own home.
	live.HarnessHome = sess.HarnessHome
	live.AccountHome = sess.AccountHome
	// What the harness was told to load, and how it was passed, kept for describe.
	live.SettingSources = sess.SettingSources
	live.SettingSourcesDelivery = sess.SettingSourcesDelivery
	// The hashes of the prompts this launch passed, kept for get session.
	live.FirstPromptSha256 = sess.FirstPromptSha256
	live.SystemPromptSha256 = sess.SystemPromptSha256
	// Why this launch started without the privacy-folder deny, kept for doctor.
	live.TCCDenyNote = sess.TCCDenyNote
	// Why this launch started without a secret its role declares, for doctor.
	live.SecretNote = sess.SecretNote
	live.Bootstrap = sess.Bootstrap
}

// recordResume writes sess's entry in the resume journal
// (docs/design/fleet-hibernate.md section 5). It runs on every launch, and each
// launch of a Claude Code seat re-mints the resume id, so a launch is also the
// moment an id changes. A journal write that fails is logged and never fails the
// launch: the seat is already running, and refusing it would leave a live
// process marvel does not track.
func (m *Manager) recordResume(sess *api.Session) {
	handoff := ""
	if team, err := m.store.GetTeam(sess.Workspace + "/" + sess.Team); err == nil {
		for i := range team.Roles {
			r := &team.Roles[i]
			if r.Name != sess.Role || r.Shift == nil || r.Shift.Handoff == "" {
				continue
			}
			if p, perr := api.ExpandHandoffPath(r.Shift.Handoff, sess.Name); perr == nil {
				handoff = p
			}
			break
		}
	}
	if err := m.store.RecordResume(api.ResumeEntryOf(sess, handoff, m.now())); err != nil {
		log.Printf("session %s: resume journal not written: %v", sess.Key(), err)
	}
}

// announceSpawn emits the events that say a spawn happened: session.created,
// then the session.first-prompt that describes it.
func (m *Manager) announceSpawn(sess *api.Session, paneID string, fp runtime.FirstPrompt, sb *sandboxPlan) {
	msg := fmt.Sprintf("pane %s", paneID) + m.hostMemoryNote()
	if sb != nil {
		// What was in force for this launch: marvel's own per-launch copy of the
		// profile and its hash, so a reader can tell which bytes sandbox-exec read.
		msg += sandboxEventSuffix(sb.copyPath, sb.sha)
	}
	events.Emit(m.Events, events.Event{
		Kind:      events.KindSessionCreated,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   sess.Key(),
		Message:   msg,
	})
	m.emitFirstPrompt(sess, fp)
}

// checkWorkDir refuses a spawn whose resolved directory is missing or is not a
// directory, before any record or pane exists. tmux does not: new-window -c on a
// missing directory exits 0 and starts the pane in $HOME, so a seat pinned to a
// removed directory would silently run somewhere else, under a different trust
// decision. A session with no directory is placed nowhere, as always.
func (m *Manager) checkWorkDir(sess *api.Session) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	if sess.WorkDir == "" {
		delete(m.refused, key)
		return nil
	}
	info, err := os.Stat(sess.WorkDir)
	if err == nil && info.IsDir() {
		delete(m.refused, key)
		return nil
	}
	why := "is not a directory"
	if err != nil {
		why = "cannot be read: " + err.Error()
		if errors.Is(err, os.ErrNotExist) {
			why = "does not exist"
		}
	}
	msg := fmt.Sprintf("not started: the directory %s for %s/%s %s; tmux would start it in $HOME", sess.WorkDir, sess.Team, sess.Role, why)
	m.noteRefusal(sess, key, RefusalDirectory, events.KindSessionPlacementRefused, sess.WorkDir, msg)
	return fmt.Errorf("refuse to start session %s: directory %s %s: %w", sess.Key(), sess.WorkDir, why, ErrPlacementRefused)
}

// envPlaceholderRefusalSuffix keys the placeholder refusal apart from the
// directory one, so each clears on its own.
const envPlaceholderRefusalSuffix = "#env-placeholder"

// checkEnvPlaceholder refuses a spawn whose role env holds the literal
// redaction marker a tracked copy of a manifest carries in place of a secret.
// The apply guard refuses it at apply time; this covers a spec stored before
// the guard, a schedule that kept it, and every path that spawns from a stored
// spec (scale, converge, shift, a scheduled firing). The message names each
// key and the literal, never another value. No row exists yet, so none is left.
func (m *Manager) checkEnvPlaceholder(sess *api.Session) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + envPlaceholderRefusalSuffix
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	keys := api.EnvPlaceholderKeys(sess.Runtime.Env)
	if len(keys) == 0 {
		delete(m.refused, key)
		return nil
	}
	why := fmt.Sprintf("env %s holds the literal %s, a redaction marker from a tracked copy of a manifest", strings.Join(keys, ", "), api.EnvPlaceholder)
	msg := fmt.Sprintf("not started: %s/%s: %s; apply the manifest that holds the real values", sess.Team, sess.Role, why)
	m.noteRefusal(sess, key, RefusalEnvPlaceholder, events.KindSessionPlacementRefused, "", msg)
	return fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), why, ErrEnvPlaceholderRefused)
}

// dropBearerEnv leaves literal credentials out of the session's env before the
// record is stored. Apply and run refuse them first; this covers a team record
// stored before that check. Launch already leaves them out of the pane, so the
// seat runs as it did. A role with a backend overlay is refused instead, as the
// overlay builder refuses it, so that dropping the key cannot start it. The
// session gets its own copy: the map is shared with the role. Only key names
// are logged.
func dropBearerEnv(sess *api.Session) error {
	keys := api.BearerEnvKeys(sess.Runtime.Env)
	if len(keys) == 0 {
		return nil
	}
	if backendOverlayEnabled(sess.Runtime.Backend) {
		return fmt.Errorf("create session %s: build backend overlay: %s carries a literal credential; declare a helper pointer (awsCredentialExport or apiKeyHelper) instead", sess.Key(), keys[0])
	}
	env := maps.Clone(sess.Runtime.Env)
	for _, k := range keys {
		delete(env, k)
		log.Printf("warning: session %s: env %q left out of the session record, it carries a literal credential; remove it from the role and apply again (ADR-009)", sess.Key(), k)
	}
	sess.Runtime.Env = env
	return nil
}

// secretArgRefusalSuffix keys the secret-argument refusal apart from the others.
const secretArgRefusalSuffix = "#secret-arg"

// checkSecretArgs refuses a spawn whose codex args would carry a literal secret.
// Apply and run refuse them first; this covers a team record stored before that
// check and every path that spawns from a stored spec. It runs before the row
// is stored and before the launch command is logged. It is here and not in the
// codex adapter because a failed Prepare falls back to a direct launch of the
// same args.
func (m *Manager) checkSecretArgs(sess *api.Session) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + secretArgRefusalSuffix
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	err := api.CodexSecretArgRefusal(sess.Runtime)
	if err == nil {
		delete(m.refused, key)
		return nil
	}
	msg := fmt.Sprintf("not started: %s/%s: %v; change the role's args and apply again", sess.Team, sess.Role, err)
	m.noteRefusal(sess, key, RefusalSecretArg, events.KindSessionPlacementRefused, "", msg)
	return fmt.Errorf("refuse to start session %s: %w: %w", sess.Key(), err, ErrPlacementRefused)
}

// harnessHomeRefusalSuffix keys the harness home refusal apart from the
// directory and container ones, so each clears on its own.
const harnessHomeRefusalSuffix = "#harness-home"

// refuseHarnessHome records and returns the refusal of a spawn whose harness
// home has no usable base: something that is not this user's private directory
// sits where a base should be. The seat is not started, and not started in the
// operator's own home either. The reconcile loop retries every tick, so the
// refusal stands, is logged every refusalLogEvery and is listed by describe,
// until the directory is cleaned up.
func (m *Manager) refuseHarnessHome(sess *api.Session, why string) error {
	return m.refuseHome(sess, why, events.KindSessionPlacementRefused)
}

// homePathEnding ends a hold made by homePathRefusal. refuseHome reads it.
const homePathEnding = "; another account could change where it leads"

// refuseHome is refuseHarnessHome reported under the event kind of the step
// that failed.
func (m *Manager) refuseHome(sess *api.Session, why string, kind events.Kind) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + harnessHomeRefusalSuffix
	next := "remove or fix the directory, then it starts on the next pass"
	switch {
	case strings.HasSuffix(why, beingRemovedEnding):
		next = "it starts on a later pass"
	case strings.HasSuffix(why, homePathEnding):
		// The directory named may be a parent, which is not to be removed.
		next = "correct its owner or mode, then it starts on a later pass"
	}
	msg := fmt.Sprintf("not started: %s/%s has no usable harness home: %s; the seat is not started and does not share the operator's home (%s)", sess.Team, sess.Role, why, next)
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	m.noteRefusal(sess, key, RefusalHarnessHome, kind, "", msg)
	return fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), why, ErrPlacementRefused)
}

// clearHarnessHomeRefusal drops the standing harness home refusal once a spawn
// gets past the check.
func (m *Manager) clearHarnessHomeRefusal(sess *api.Session) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	delete(m.refused, sess.Workspace+"/"+sess.Team+"/"+sess.Role+harnessHomeRefusalSuffix)
}

// privateDirRefusalSuffix keys the refusal for a directory the seat's files are
// written into apart from the others, so each clears on its own.
const privateDirRefusalSuffix = "#private-dir"

// privateDirError reports that a directory marvel is about to write a seat's
// files into is not a plain 0700 directory of this user. The launch is refused
// and nothing is written (aae-orc-bc107).
type privateDirError struct{ dir, why string }

func (e *privateDirError) Error() string {
	return fmt.Sprintf("%s is not a private directory of this user: %s", e.dir, e.why)
}

// requirePrivateDir makes dir with one Mkdir at 0700 when it is absent (its
// parent with MkdirAll, as the writers did before), then requires it to be a
// plain directory, mode exactly 0700, owned by this user. It returns why not,
// or "" when it is fit to write in.
func (m *Manager) requirePrivateDir(dir string) string {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Sprintf("cannot create its parent: %v", err)
	}
	why, _ := privateDirRefusal(dir, m.mine)
	return why
}

// refuseSeatDir records and returns the refusal of a spawn whose projection,
// overlay or stream directory is not private to this user. The seat is not
// started, and is not started with the file left out. The reconcile loop retries
// every tick, so the refusal stands until the directory is fixed.
func (m *Manager) refuseSeatDir(sess *api.Session, why string) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + privateDirRefusalSuffix
	msg := fmt.Sprintf("not started: %s/%s: %s; the seat is not started and nothing is written there (remove or fix the directory, then it starts on the next pass)", sess.Team, sess.Role, why)
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	m.noteRefusal(sess, key, RefusalPrivateDir, events.KindSessionPlacementRefused, "", msg)
	return fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), why, ErrPlacementRefused)
}

// clearSeatDirRefusal drops the standing refusal once a spawn gets past the check.
func (m *Manager) clearSeatDirRefusal(sess *api.Session) {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	delete(m.refused, sess.Workspace+"/"+sess.Team+"/"+sess.Role+privateDirRefusalSuffix)
}

// noteRefusal keeps the standing record of a refused role and reports it. The
// reconcile loop retries every tick, so the refusal is reported when it starts
// and then at a low cadence for as long as it lasts: the log at most every
// refusalLogEvery, the event every refusalEmitEvery (so it cannot roll off the
// ring unseen). describe reads the standing record. The caller holds refusedMu.
// A change of reason or directory starts a new record.
func (m *Manager) noteRefusal(sess *api.Session, key, reason string, kind events.Kind, workDir, msg string) {
	now := m.now()
	r := m.refused[key]
	if r == nil || r.Reason != reason || r.WorkDir != workDir {
		if m.refused == nil {
			m.refused = map[string]*refusal{}
		}
		r = &refusal{PlacementRefusal: PlacementRefusal{
			Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role,
			Reason: reason, WorkDir: workDir, Since: now,
		}}
		m.refused[key] = r
	}
	r.Message = msg
	if r.lastLog.IsZero() || now.Sub(r.lastLog) >= refusalLogEvery {
		r.lastLog = now
		log.Printf("session %s: %s", sess.Key(), msg)
	}
	if r.lastEmit.IsZero() || now.Sub(r.lastEmit) >= refusalEmitEvery {
		r.lastEmit = now
		events.Emit(m.Events, events.Event{
			Kind:      kind,
			Severity:  events.SeverityWarning,
			Workspace: sess.Workspace,
			Team:      sess.Team,
			Role:      sess.Role,
			Session:   sess.Name,
			// The spawn path has already deleted the row, so the ring's
			// lookup finds nothing; the event names its own task.
			Task:    sess.Task,
			Message: msg,
		})
	}
}

// launchPlan is what one session needs to come up: the shell command,
// its environment, and (when the adapter wired one) the stream marvel
// reads its output from.
type launchPlan struct {
	// definitionApplied is true only when an adapter prepared the launch with
	// the role's definition; definitionFail says why one did not.
	definitionApplied bool
	definitionFail    string
	definitionMend    bool
	command           string
	env               map[string]string
	stream            *runtime.StreamSource
	// accountName and account are the failover account this launch was planned
	// under. The settings file and its log line read these, not the store, so an
	// override put, changed or cleared meanwhile does not split them from env.
	accountName string
	account     map[string]string
	// sandbox is the staged profile of a role that names one; wrapInSandbox puts
	// it in front of the command. sandboxFail is set when it could not be staged
	// or the adapter failed to prepare a profiled launch; the spawn is not made.
	sandbox     *sandboxPlan
	sandboxFail *sandboxFailure
	// hold is set when the role's settings file could not be read at launch; the
	// spawn is not made.
	hold *settingsFileError
	// homeRefusal is set when no harness home base passed the spawn-time check
	// and at least one failed validation; the spawn is not made.
	homeRefusal string
	// homeRefusalKind is the event that reports homeRefusal.
	homeRefusalKind events.Kind
	// dirRefusal is set when a directory the launch writes into (the projection,
	// backend overlay or stream directory) is not a private directory of this
	// user; the spawn is not made and nothing is written in it.
	dirRefusal string
	// bootstrapRefusal is set when the adapter's bootstrap refused; the spawn is
	// not made.
	bootstrapRefusal *runtime.BootstrapRefusal
	// firstPrompt is which first message the launch carried, for the
	// session.first-prompt event.
	firstPrompt runtime.FirstPrompt
}

// prepareSessionHome gives this launch a private harness state home, for an
// adapter whose harness keeps all of its state under one relocatable
// directory.
//
// The directory is per session KEY unless the adapter asks for a new home at
// each launch (spec.Fresh, freehand), so a restart otherwise lands back in the
// same place: the point is to separate this agent's state from every
// other agent's, not to discard it between respawns. A session whose record
// already names a home that is still a private directory of this user keeps
// it, so moving the default base never moves a seat that is already running
// (marvel#1142); only a session with no usable recorded home gets the
// current base.
//
// A codex home is kept to its login instead (loginHome, codex_home_login.go).
//
// A home that cannot be prepared holds the spawn, with the reason, and the
// reconciler tries again; the seat is never started in the shared home.
func (m *Manager) prepareSessionHome(lctx *runtime.LaunchContext, adapter runtime.Adapter) (hold *homeHold) {
	assigner, ok := adapter.(runtime.SessionHomeAssigner)
	if !ok || m.HarnessHomeDir == "" {
		return nil
	}
	spec, want := assigner.SessionHome(lctx)
	if !want || spec.EnvVar == "" {
		return nil
	}
	m.homePrepMu.Lock()
	defer m.homePrepMu.Unlock()
	var dir string
	if spec.PerLogin {
		home, why := m.loginHome(lctx.Session.Key(), spec)
		if why != nil {
			return why
		}
		dir = home
	} else {
		dir = m.harnessHomeFor(lctx.Session.Key())
		leaf := filepath.Base(dir)
		rec := lctx.Session.HarnessHome
		if spec.Fresh {
			name, ok := m.unusedHomeName()
			if !ok {
				return held("no unused name for a new %s", spec.EnvVar)
			}
			leaf, rec = name, ""
			dir = filepath.Join(m.HarnessHomeDir, leaf)
		}
		if rec != "" {
			if why := recordedHomeRefusal(rec, spec.Socket, m.socketLimit()); why == "" {
				dir = rec
			} else {
				log.Printf("session %s: recorded harness home %s is not kept (%s), using %s",
					lctx.Session.Key(), rec, why, dir)
			}
		}
		if !m.skipBaseCheck {
			home, ok, why := m.homeUnderVerifiedBase(lctx.Session.Key(), dir, leaf)
			if why != "" {
				return held("%s", why)
			}
			if !ok {
				return held("private %s is unavailable and the seat would share the operator's home", spec.EnvVar)
			}
			dir = home
		} else if m.beingRemoved(dir) {
			return held("%s", removalRefusal(dir))
		} else if err := os.MkdirAll(dir, 0o700); err != nil {
			return held("private %s is unavailable and the seat would share the operator's home: %v", spec.EnvVar, err)
		}
	}
	// Whichever branch chose the directory, the seat is launched by its path,
	// so no other account may be able to change where that path leads.
	if why := homePathRefusal(dir, os.Geteuid()); why != "" {
		return held("the private %s at %s is not usable: %s%s", spec.EnvVar, dir, why, homePathEnding)
	}
	if spec.Seed != nil {
		// Seeded files are marvel's own, rewritten at every launch. Where
		// they carry the seat's rules (SeedRequired) a failed seed holds the
		// spawn; elsewhere it costs what the file would have given and not
		// the session.
		if err := spec.Seed(dir); err != nil {
			if spec.SeedRequired {
				return held("seeding the private %s failed: %v", spec.EnvVar, err)
			}
			log.Printf("session %s: seeding the private %s: %v",
				lctx.Session.Key(), spec.EnvVar, err)
		}
	}
	if spec.Socket != "" {
		checkHomeSocket(lctx.Session.Key(), dir, spec.Socket)
	}
	m.markStarting(lctx.Session.Key(), dir) // Create drops the mark when it returns
	lctx.HarnessHomePath = dir
	lctx.Session.HarnessHome = dir
	// The login the private home links from, for the account key. The private
	// home itself differs for every session and would give each its own key.
	lctx.Session.AccountHome = spec.Source
	return nil
}

// socketLimit is the unix socket path ceiling a recorded home is held to. It is
// the platform's, unless a test sets socketLimitOverride to exercise the other
// rules under a temp directory that is itself long.
func (m *Manager) socketLimit() int {
	if m.socketLimitOverride > 0 {
		return m.socketLimitOverride
	}
	return paths.MaxUnixSocketPath
}

// recordedHomeRefusal says why a harness home a session record names is not
// kept on relaunch, or "" when it is. It must still be a directory private to
// this user (a real directory, not a link, mode 0700, owned by the caller), the
// same shape harnessHomeBase demands of a base, so a record cannot point a
// launch at a directory another account made. And the harness's socket under
// it, as handed and resolved, must fit a unix socket path: the base check
// covers new homes, and this covers one a record carries in from before it.
func recordedHomeRefusal(dir, socket string, limit int) string {
	fi, err := os.Lstat(dir)
	if err != nil {
		return "cannot be read"
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 || !ownedByMe(fi) {
		return "not a private directory of this user"
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "cannot be resolved"
	}
	for _, p := range []string{dir, resolved} {
		if n := len(filepath.Join(p, socket)); socket != "" && n >= limit {
			return fmt.Sprintf("the harness socket under it would be %d bytes, over the %d-byte unix socket limit", n, limit)
		}
	}
	return ""
}

// checkHomeSocket logs when the socket a harness opens under its home would
// not fit a unix socket path. The home is resolved first because a harness
// sees the real path (/tmp is /private/tmp on macOS). It only reports: the
// session still launches, and an interactive codex can be told --no-daemon.
func checkHomeSocket(key, dir, socket string) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		resolved = dir
	}
	sock := filepath.Join(resolved, socket)
	if len(sock) >= paths.MaxUnixSocketPath {
		log.Printf("session %s: the harness socket under its private home is %d bytes, over the %d-byte unix socket limit; it may fail to start (set HarnessHomeDir shorter, or pass codex --no-daemon): %s",
			key, len(sock), paths.MaxUnixSocketPath, sock)
	}
}

// assignSessionID mints this launch's harness session id and records it on
// the session, for an adapter whose harness accepts one.
//
// A mint failure is logged and not fatal. The session still runs; it costs
// only the binding, which is where every session is today, and refusing to
// spawn an agent because a UUID could not be generated would trade a
// missing convenience for an outage.
func (m *Manager) assignSessionID(lctx *runtime.LaunchContext, adapter runtime.Adapter) {
	assigner, ok := adapter.(runtime.SessionIDAssigner)
	if !ok || !assigner.AssignsSessionID(lctx) {
		return
	}
	id, err := api.NewHarnessSessionID()
	if err != nil {
		log.Printf("session %s: harness session id unavailable, launching unnamed: %v",
			lctx.Session.Key(), err)
		return
	}
	lctx.HarnessSessionID = id
	lctx.Session.HarnessSessionID = id
}

// SeatSecretSource says what a seat that declares a need receives: the
// environment variable that carries it and the value, held in memory by the
// daemon. ok is false when the cluster maps no such need or holds no value.
type SeatSecretSource interface {
	SeatSecret(need string) (name string, value []byte, ok bool)
	// SeatSecretName says which variable a need is delivered as, without
	// reading the value.
	SeatSecretName(need string) (name string, ok bool)
}

// wrapSeatSecrets wraps the launch command so the pane reads each secret its
// role declares from a private FIFO, and starts the writers.
func (m *Manager) wrapSeatSecrets(sess *api.Session, role api.Role, plan *launchPlan) {
	sess.SecretNote = ""
	if len(role.SeatSecrets) == 0 {
		return
	}
	fail := func(need, name, why string) {
		note := secretNote(need, name, why)
		sess.SecretNote = joinSecretNotes(sess.SecretNote, note)
		log.Printf("session %s: %s", sess.Key(), note)
	}
	if m.SeatSecrets == nil {
		fail(role.SeatSecrets[0], "", "this daemon holds no seat secrets")
		return
	}
	// A role names one source for the key, not two. Refused before any value
	// is read.
	if stub := runtime.FreehandKeySourceRefusal(sess.Runtime, role.SeatSecrets, m.SeatSecrets.SeatSecretName); stub != "" {
		plan.command = stub
		sess.SecretNote = "freehand launch refused: key-source (key_source is \"command\" and seat_secrets maps the same key)"
		log.Printf("session %s: %s", sess.Key(), sess.SecretNote)
		return
	}
	wait := m.SeatSecretWait
	if wait <= 0 {
		wait = 10 * time.Second
	}
	for _, need := range role.SeatSecrets {
		name, value, ok := m.SeatSecrets.SeatSecret(need)
		if !ok || name == "" || len(value) == 0 {
			fail(need, name, "the cluster maps no value for it (seat_env.secrets) or the daemon holds none")
			continue
		}
		h, err := seatsecret.Prepare(m.SeatSecretDir)
		if err != nil {
			fail(need, name, "no private directory for the hand-over")
			clear(value)
			continue
		}
		plan.command = h.Wrap(name, plan.command, wait)
		key := sess.Key()
		go func() {
			defer clear(value)
			if err := h.Deliver(value, wait+time.Second); err != nil {
				// Deliver's error names its cause and never holds the value.
				note := secretNote(need, name, err.Error())
				log.Printf("session %s: %s", key, note)
				_ = m.store.UpdateSession(key, func(live *api.Session) error {
					live.SecretNote = joinSecretNotes(live.SecretNote, note)
					return nil
				})
			}
		}()
	}
}

// secretNote is one line about a seat secret that did not arrive: the need, the
// variable it fills when the cluster maps one, and the cause. Never the value.
func secretNote(need, name, why string) string {
	if name != "" {
		return fmt.Sprintf("the seat starts without the secret %q (%s): %s", need, name, why)
	}
	return fmt.Sprintf("the seat starts without the secret %q: %s", need, why)
}

// joinSecretNotes keeps every failure of a launch, not only the last.
func joinSecretNotes(old, add string) string {
	if old == "" {
		return add
	}
	return old + "; " + add
}

// planLaunch uses the adapter registry when team/role context is
// available, falling back to direct command construction for ad-hoc
// sessions. When the resolved adapter declares it can redirect its
// harness's structured output, planLaunch creates the sink first and
// hands the path down; the adapter reports back whether it used it.
func (m *Manager) planLaunch(sess *api.Session, from ...*runtime.DefinitionLaunch) launchPlan {
	// At most one: the launch of a definition role.
	var definition *runtime.DefinitionLaunch
	if len(from) > 0 {
		definition = from[0]
	}
	accountName, account := m.store.AccountForSeat(sess.Workspace, sess.Team, sess.Role)
	plan := m.planLaunchBase(sess, underAccount(definition, sess.Name, account))
	accountHome, fromAccount := m.applyAccountOverride(sess, &plan, account)
	m.recordHomeSource(sess, tmuxSessionName(sess.Workspace), accountHome, fromAccount)
	plan.accountName, plan.account = accountName, account
	return plan
}

// applyAccountOverride lays the env of the account a failover override puts the
// seat's role on over the plan's env (I-1104 FO5, design sections 2 and 5.1). It
// runs once, at the spawn the plan is for, and so reaches no seat that is already
// running. An override that covers no role of the seat, or whose account declares
// no env, changes nothing. The account env is operator-declared like a role's, so
// it goes through runtime.MergeDeclaredEnv and is refused the same keys: the
// identity credentials, a literal bearer, and where the seat reaches marvel.
// It returns the config home the account env set, so the record of the launch
// is taken from the same read as the launch.
func (m *Manager) applyAccountOverride(sess *api.Session, plan *launchPlan, env map[string]string) (configHome string, set bool) {
	if len(env) == 0 {
		return "", false
	}
	if plan.env == nil {
		plan.env = make(map[string]string, len(env))
	}
	// Checked before the merge: an account may not move a freehand seat's home.
	if stub := runtime.FreehandAccountEnvRefusal(sess.Runtime, env); stub != "" {
		plan.command = stub
		return "", false
	}
	runtime.MergeDeclaredEnv(plan.env, sess.Name, "account env", env)
	configHome, set = env[claudeConfigDirName]
	return configHome, set
}

func (m *Manager) planLaunchBase(sess *api.Session, definition *runtime.DefinitionLaunch) launchPlan {
	// What this launch passes the harness as --setting-sources is recorded
	// below. A fallback to the direct command passes none, and a re-plan must
	// not carry the previous launch's value forward.
	sess.SettingSources = ""
	sess.SettingSourcesDelivery = ""
	// The prompt hashes are the launch's too, so a re-plan or a fallback that
	// passes no prompt does not carry the previous launch's forward.
	sess.FirstPromptSha256 = ""
	sess.SystemPromptSha256 = ""
	// Likewise the login this launch's private home links from: only a launch
	// that gets a private home names one, so a re-plan that does not must not
	// carry the previous launch's value forward.
	sess.AccountHome = ""
	// The projected file this launch passes the harness is recorded below, and a
	// launch that projects none must not carry the previous launch's path.
	sess.ProjectionPath = ""
	// The reason a launch started without the privacy-folder deny is the launch's
	// too, set where the deny is dropped and read by marvel doctor.
	sess.TCCDenyNote = ""
	sess.Bootstrap = nil
	// Look up team and role for full adapter context. Store returns
	// snapshots — taking addresses of these locals is safe because the
	// adapter is read-only and the LaunchContext doesn't outlive this
	// function.
	team, teamErr := m.store.GetTeam(fmt.Sprintf("%s/%s", sess.Workspace, sess.Team))
	if teamErr != nil {
		// Ad-hoc session or team not found — use direct command.
		return m.directPlan(sess)
	}

	var role *api.Role
	for i := range team.Roles {
		if team.Roles[i].Name == sess.Role {
			role = &team.Roles[i]
			break
		}
	}
	if role == nil {
		return m.directPlan(sess)
	}

	ws, wsErr := m.store.GetWorkspace(sess.Workspace)
	if wsErr != nil {
		return m.directPlan(sess)
	}

	// Build the seat's views before the command line is made, so
	// MARVEL_VIEW_<NAME> names a path that already holds its tree. A view that
	// cannot be built is an event, never a failed launch.
	if m.Views != nil && len(role.Views) > 0 {
		m.Views.Build(*sess, role.Views)
	}

	adapter := m.adapters.Resolve(sess.Runtime.Name)
	// freehand by name under another adapter would run with none of its checks.
	if stub := runtime.FreehandNamedElsewhere(sess.Runtime, adapter.Name()); stub != "" {
		refused := m.directPlan(sess)
		refused.command = stub
		return refused
	}
	// A harness that may publish its environment gets the token by file.
	// When the file cannot be written the launch carries no token at all:
	// falling back to the environment would hand the secret to the very
	// harness the file was meant to keep it from.
	byFile := m.byFile(sess)
	var tokenFile string
	if byFile {
		var terr error
		if tokenFile, terr = m.writeTokenFile(sess); terr != nil {
			log.Printf("session %s: token file: %v; launching without a heartbeat token", sess.Key(), terr)
		}
	}
	lctx := &runtime.LaunchContext{
		Session:    sess,
		Role:       role,
		Team:       &team,
		Workspace:  &ws,
		SocketPath: m.SocketPath,
		Cluster:    m.SeatCluster,
		TokenFile:  tokenFile,
		Events:     m.Events,
		Definition: definition,
	}
	if m.Views != nil {
		lctx.ViewsDir = m.Views.ViewsDir
	} else if layout, err := paths.Default(); err == nil {
		lctx.ViewsDir = layout.ViewsDir()
	}
	// The resolved placement, for an adapter whose rules depend on containment.
	// A resolution error leaves it empty, which such an adapter reads as
	// unsandboxed.
	if placement, perr := api.ResolvePlacement(ws.Placement, m.adapters.RecommendedPlacement(sess.Runtime.Name)); perr == nil {
		lctx.Placement = placement
	}
	// A role that names a sandbox-exec profile has it staged here, before the
	// adapter prepares the launch, because its posture rule reads what is in
	// force. SandboxProfile is the staged copy sandbox-exec will read. The checks
	// ran at site 1 already; a failure now (the file changed or vanished since)
	// holds the launch rather than starting it unsandboxed.
	var sbPlan *sandboxPlan
	if role.SandboxProfile != "" {
		launch, fail := m.resolveSandbox(sess)
		if fail == nil && launch != nil {
			sbPlan, fail = m.stageSandboxProfile(sess, launch)
		}
		if fail != nil {
			return launchPlan{sandboxFail: fail}
		}
		if sbPlan != nil {
			lctx.SandboxProfile = sbPlan.copyPath
		}
	} else if lctx.Placement != api.PlacementContainer && m.tccApplies(*role) {
		// No profile of its own: the default deny of the privacy folders, staged
		// alone. It is not handed to the adapter as a profile in force, since it
		// is not containment.
		sbPlan = m.stageTCCOnly(sess)
	} else if lctx.Placement != api.PlacementContainer && m.tccWanted(*role) {
		// The deny is wanted and sandbox-exec is not there, so the seat starts
		// without it and says so, the same as a staging failure.
		sess.TCCDenyNote = "sandbox-exec is not at " + m.sandboxExecPath()
		log.Printf("session %s: privacy-folder deny not applied: %s", sess.Key(), sess.TCCDenyNote)
	}
	lctx.CredentialHelper = m.CredentialHelper
	if m.Bus != nil {
		lctx.BusURL = m.Bus.URL()
		lctx.GlobalRole = m.Bus.GlobalRole(*role)
		if user, pass, ok := m.Bus.Credential(team.Name, sess.Role); ok {
			lctx.BusUser, lctx.BusPassword = user, pass
			// File the password before the launch is built, as the token is,
			// so the environment adapters name (codex's env_vars) already
			// carries the file variable. A password that cannot be filed is
			// dropped: the launch carries none, as passwordByFile does.
			if path, perr := m.writePassFile(sess, pass); perr != nil {
				log.Printf("session %s: bus password file: %v; launching without a bus password", sess.Key(), perr)
				lctx.BusPassword = ""
			} else {
				lctx.BusPasswordFile = path
				// Recorded only once the file exists, so a password that was
				// not filed at launch is not written later for no reader.
				if path != "" {
					sess.BusUser = user
				}
			}
		}
	}

	// Project the role's policy (finding-024 contract half) before Prepare
	// so the adapter can point the harness at the settings file. Sets
	// lctx.PolicyProjectionPath when the adapter supports projection and a
	// policy resolves; a no-op otherwise.
	if err := m.projectForLaunch(lctx, adapter); err != nil {
		var pde *privateDirError
		if errors.As(err, &pde) {
			return launchPlan{dirRefusal: pde.Error()}
		}
		var sfe *settingsFileError
		errors.As(err, &sfe)
		return launchPlan{hold: sfe}
	}

	// Name the session before Prepare builds the command line, so the id
	// the harness is told is the id marvel recorded (aae-orc-ca7y). Minted
	// here rather than at session creation because this runs on every
	// launch: a restart or a shift must carry a fresh value, since the
	// harness refuses a reused one.
	m.assignSessionID(lctx, adapter)

	// The container half, for a harness that offers no id pin: give the
	// session a private state home so its own artifacts are the only ones
	// in it (aae-orc-ca7y).
	if hold := m.prepareSessionHome(lctx, adapter); hold != nil {
		return launchPlan{homeRefusal: hold.why, homeRefusalKind: hold.kind}
	}
	boot, refused := runtime.Bootstrap(adapter, lctx, sess.WorkDir)
	if refused != nil {
		return launchPlan{bootstrapRefusal: refused}
	}
	sess.Bootstrap = m.bootstrapRecord(boot)

	// Ask before building: an adapter that never streams (or one asked
	// for an interactive launch) should cost no filesystem work.
	if m.streams(adapter, lctx) {
		if why := m.requirePrivateDir(m.StreamDir); why != "" {
			return launchPlan{dirRefusal: (&privateDirError{dir: m.StreamDir, why: why}).Error()}
		}
	}
	fifo := m.openSink(sess, adapter, lctx)
	if fifo != nil {
		lctx.StreamPath = fifo.Path()
	}

	result, err := adapter.Prepare(lctx)
	if err != nil {
		if definition != nil {
			// The direct command would start the seat without its text.
			discardSink(fifo)
			return launchPlan{definitionFail: err.Error(), definitionMend: localFault(err)}
		}
		log.Printf("adapter %s prepare failed for %s, falling back: %v", adapter.Name(), sess.Key(), err)
		discardSink(fifo)
		if sbPlan != nil && sbPlan.tccOnly {
			// The deny is a guard, not the role's profile: the fallback keeps it.
			p := m.directPlan(sess)
			p.sandbox = sbPlan
			return p
		}
		if sbPlan != nil {
			// The raw command drops every rule the adapter would apply (for goose,
			// the watchdog and the posture refusal), and the profile alone does not
			// replace them: a profiled role is refused, never given the fallback.
			_ = os.Remove(sbPlan.copyPath)
			return launchPlan{sandboxFail: &sandboxFailure{reason: RefusalSandboxPrepare, msg: fmt.Sprintf("not started: %s/%s names a sandbox profile and the %s adapter failed to prepare the launch: %v; the raw command is not used for a profiled role", sess.Team, sess.Role, adapter.Name(), err)}}
		}
		return m.directPlan(sess)
	}

	plan := launchPlan{command: result.Command, env: result.Env, firstPrompt: result.FirstPrompt, sandbox: sbPlan, definitionApplied: definition != nil}
	if byFile && tokenFile == "" {
		delete(plan.env, api.HeartbeatTokenEnv)
	}
	m.passwordByFile(sess, plan.env)
	sess.SettingSources = result.SettingSources
	sess.SettingSourcesDelivery = result.SettingSourcesDelivery
	sess.FirstPromptSha256 = result.FirstPrompt.Sha256
	sess.SystemPromptSha256 = result.SystemPromptSha256
	switch {
	case result.Stream != nil && fifo != nil:
		parser, perr := runtime.NewStreamParser(result.Stream.Format, runtime.StreamParserConfig{
			AgentID:   sess.Key(),
			Workspace: sess.Workspace,
			Home:      sess.HarnessHome,
		})
		if perr != nil {
			// The adapter named a format marvel cannot read. The session
			// still runs; it just runs unobserved, which is better than
			// refusing to launch over a telemetry gap.
			log.Printf("session %s: %v — launching without stream", sess.Key(), perr)
			discardSink(fifo)
			break
		}
		plan.stream = &runtime.StreamSource{FIFO: fifo, Parser: parser}
		log.Printf("session %s streaming %s via %s", sess.Key(), result.Stream.Format, result.Stream.Path)
	case fifo != nil:
		// Sink offered, adapter declined it.
		discardSink(fifo)
	}

	log.Printf("session %s using %s adapter", sess.Key(), adapter.Name())
	return plan
}

// CanStreamRole reports whether a manifest role would launch a session
// marvel can read a usage stream from. It asks the same registry, and the
// same adapter question, that openSink asks at spawn, so the apply-time
// answer cannot drift from the spawn-time one.
//
// The pre-flight caller (a token budget with no role that could report
// against it) has no session yet, so the LaunchContext carries only the
// resolved runtime. SupportsStream is documented to depend on the runtime
// and the role rather than on the sink, which is what makes that legal.
func (m *Manager) CanStreamRole(r api.ManifestRole) bool {
	rt := api.Runtime{
		Name:    r.Runtime.Image,
		Command: r.Runtime.Command,
		Args:    r.Runtime.Args,
		Script:  r.Runtime.Script,
		Mode:    r.Runtime.Mode,
		Prompt:  r.Runtime.Prompt,
	}
	if rt.Name == "" {
		rt.Name = rt.Command
	}
	streamer, ok := m.adapters.Resolve(rt.Name).(runtime.StreamCapable)
	if !ok {
		return false
	}
	return streamer.SupportsStream(&runtime.LaunchContext{
		Session: &api.Session{Runtime: rt},
		Role:    &api.Role{Name: r.Name, Replicas: r.Replicas, Runtime: rt},
	})
}

// CanMeterRole reports whether a manifest role would launch a session whose
// tokens marvel counts: its harness streams and usage has a profile for it.
func (m *Manager) CanMeterRole(r api.ManifestRole) bool {
	name := r.Runtime.Image
	if name == "" {
		name = r.Runtime.Command
	}
	return m.CanStreamRole(r) && usage.Metered(m.adapters.Resolve(name).Name())
}

// CanFeedContextRole reports whether a role's harness can honour
// runtime.context_feed: its adapter renders the feed and reads a projected
// settings file. It is the manifest-side capability the apply advisory asks
// for, with the same runtime resolution CanStreamRole uses.
func (m *Manager) CanFeedContextRole(r api.ManifestRole) bool {
	name := r.Runtime.Image
	if name == "" {
		name = r.Runtime.Command
	}
	adapter := m.adapters.Resolve(name)
	if _, ok := adapter.(runtime.StatuslineFeeder); !ok {
		return false
	}
	rt := api.Runtime{Name: name, Command: r.Runtime.Command, Mode: r.Runtime.Mode}
	return adapter.ProjectionFor(&runtime.LaunchContext{
		Session: &api.Session{Runtime: rt},
		Role:    &api.Role{Name: r.Name, Runtime: rt},
	}, os.TempDir()).Supported
}

// CanOfferHandoffToolRole reports whether a role's harness can be given the
// submit_handoff tool: its adapter has a seeder that renders the marvel-handoff
// entry, or takes it from the role's environment. It is the manifest-side
// capability apply asks for before it accepts handoff_via = "tool".
func (m *Manager) CanOfferHandoffToolRole(r api.ManifestRole) bool {
	name := r.Runtime.Image
	if name == "" {
		name = r.Runtime.Command
	}
	o, ok := m.adapters.Resolve(name).(runtime.HandoffToolOfferer)
	return ok && o.OffersHandoffTool()
}

// RolePermissionRefusal reports why a role's permissions cannot be mapped to
// its harness's flags, or "" when they can, or when the harness maps none and
// leaves permissions to the role's own command. It is the manifest-side
// answer apply asks for before it accepts a role.
func (m *Manager) RolePermissionRefusal(r api.ManifestRole) string {
	name := r.Runtime.Image
	if name == "" {
		name = r.Runtime.Command
	}
	pm, ok := m.adapters.Resolve(name).(runtime.PermissionMapper)
	if !ok {
		// A mode only codex maps would otherwise reach this harness as an
		// unknown --permission-mode, or be ignored.
		if r.Permissions == runtime.PermissionWorkspaceNetwork {
			return fmt.Sprintf("permissions %q is mapped by the codex adapter only; runtime %q has no mapping for it", r.Permissions, name)
		}
		return ""
	}
	if _, refusal := pm.MapPermissions(r.Permissions, r.DangerousPermissions, r.Runtime.Mode == api.RuntimeModeHeadless); refusal != "" {
		return refusal
	}
	// With permissions unset the role's args stay open. With a mode set, a
	// runtime.args flag that moves the sandbox or approval posture would win
	// over the mapped flags, so the role would run wider than it reads.
	if r.Permissions != "" {
		if flag := pm.OverridingArg(r.Runtime.Args); flag != "" {
			return fmt.Sprintf("permissions %q cannot be combined with the runtime.args flag %q, which would override the sandbox or approval posture the mode maps to; drop one of them", r.Permissions, flag)
		}
	}
	return ""
}

// streams reports whether the launch wants a stream pipe: the adapter can
// stream, the launch is of a streaming shape, and a stream directory is set.
func (m *Manager) streams(adapter runtime.Adapter, lctx *runtime.LaunchContext) bool {
	streamer, ok := adapter.(runtime.StreamCapable)
	return ok && m.StreamDir != "" && streamer.SupportsStream(lctx)
}

// openSink creates the FIFO for a stream-capable adapter, or returns nil.
// A sink that cannot be created is logged and skipped: an unobservable
// session is still a working session.
func (m *Manager) openSink(sess *api.Session, adapter runtime.Adapter, lctx *runtime.LaunchContext) *runtime.FIFO {
	if !m.streams(adapter, lctx) {
		return nil
	}
	// planLaunch refuses the launch when the directory is not private; this
	// keeps a direct caller from making a pipe in one.
	if why := m.requirePrivateDir(m.StreamDir); why != "" {
		log.Printf("session %s: no stream sink: %s", sess.Key(), (&privateDirError{dir: m.StreamDir, why: why}).Error())
		return nil
	}
	fifo, err := runtime.NewFIFO(m.StreamDir, sess.Key())
	if err != nil {
		log.Printf("session %s: no stream sink: %v", sess.Key(), err)
		return nil
	}
	return fifo
}

func discardSink(fifo *runtime.FIFO) {
	if fifo == nil {
		return
	}
	if err := fifo.Remove(); err != nil {
		log.Printf("warning: %v", err)
	}
}

// UsageObserver receives adapter events for token and context
// accounting. Declared here beside its consumer so package session keeps
// no hard dependency on a concrete accountant, and so tests can drive the
// tap with a recorder. Nil is safe, matching Events.
//
// The event ring cannot serve this purpose: bridgeEvent flattens the
// typed payload into a one-line string clipped at 160 bytes, so token
// counts survive only as prose.
type UsageObserver interface {
	Bind(c usage.Coords, b usage.Bind)
	Observe(c usage.Coords, ev rtevents.Event)
	Forget(agentID string)
}

// usageDrain is the tap one session's drain goroutine folds through.
//
// It exists to order Forget AFTER the last fold. The events channel is
// buffered 256 deep on purpose, and stream teardown joins the parser
// goroutine only, so a session deleted mid-stream leaves a tail the drain
// is still consuming. A Forget issued beside the delete would be followed
// by folds that recreate the session's state from nothing: the team's
// retired totals would count it twice, its Partial flag would latch on the
// requestless replacement, and a live CTX% cell could be re-blanked by a
// windowless reading.
type usageDrain struct {
	done chan struct{}

	// mu serializes a fold against the retiring Forget, so the bounded
	// wait can time out on a wedged drain without reopening that window.
	// Held across one Observe only, which its contract bounds to
	// arithmetic plus one non-persisting store write.
	mu      sync.Mutex
	retired bool
	// tail is what a scheduled role's run record needs from the stream,
	// noted as events pass. Guarded by mu.
	tail runTail
}

func (d *usageDrain) observe(u UsageObserver, c usage.Coords, ev rtevents.Event) {
	if u == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.retired {
		return
	}
	u.Observe(c, ev)
}

// retire forgets the session's accounting and returns the run's tail,
// with the spend read in the same critical section so no fold lands
// between the read and the Forget.
func (d *usageDrain) retire(u UsageObserver, key string) runTail {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.retired = true
	tail := d.tail
	if u == nil {
		return tail
	}
	if r, ok := u.(spendReader); ok {
		spend, seen := r.SessionSpend(key)
		tail.spend, tail.metered = spend, seen && spend.Requests > 0
	}
	u.Forget(key)
	return tail
}

// attachInstance records the instance and drains its event stream into
// the ring. The goroutine ends when the harness's output ends, so its
// lifetime is the session's.
//
// The accountant is called inline rather than through a tee:
// TmuxInstance.Events() is a single-sender/single-receiver channel whose
// reader owns and closes it, and fanning it out would add a second
// back-pressure path against a chain that back-pressures the harness on
// purpose. The cost is that Observe sits in that path, which is why its
// contract bounds it to arithmetic plus one non-persisting store write.
func (m *Manager) attachInstance(sess *api.Session, inst *runtime.TmuxInstance) {
	drain := &usageDrain{done: make(chan struct{})}

	m.imu.Lock()
	m.instances[sess.Key()] = inst
	m.drains[sess.Key()] = drain
	m.imu.Unlock()

	c := coords{
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   sess.Key(),
		Born:      sess.CreatedAt,
	}
	uc := usage.Coords{
		AgentID:   sess.Key(),
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
	}
	// Bind before the drain starts so the denominator is resolved from
	// launch args on the first fold, not after a round trip.
	if m.Usage != nil {
		m.Usage.Bind(uc, usage.Bind{
			Harness:     sess.Runtime.Name,
			CacheHome:   seatCacheHome(sess),
			Args:        sess.Runtime.Args,
			Window:      sess.Runtime.ContextWindow,
			Redirection: sess.BackendRedirection,
		})
	}
	go func() {
		defer close(drain.done)
		for ev := range inst.Events() {
			drain.note(ev)
			drain.observe(m.Usage, uc, ev)
			m.forwardStreamEvent(c, ev)
		}
	}()
}

// seatCacheHome is the cache home of a seat that has a private home, which is
// where its opencode model catalog is. Empty for a seat that shares the
// daemon's home, and for any harness other than opencode.
func seatCacheHome(sess *api.Session) string {
	if sess.HarnessHome == "" || sess.Runtime.Name != "opencode" {
		return ""
	}
	return runtime.OpenCodeCacheHome(sess.HarnessHome)
}

// takeInstance removes and returns the instance for a session key, with
// the usage tap the caller must retire once the stream is down.
func (m *Manager) takeInstance(key string) (*runtime.TmuxInstance, *usageDrain) {
	m.imu.Lock()
	defer m.imu.Unlock()
	inst := m.instances[key]
	drain := m.drains[key]
	delete(m.instances, key)
	delete(m.drains, key)
	return inst, drain
}

// usageDrainGrace bounds the wait for a drain goroutine to finish the
// buffered tail of a stream. The tail is arithmetic over at most one
// channel buffer, and the reconciler is the caller, so this is a wedge
// bound rather than a working budget.
const usageDrainGrace = 2 * time.Second

// forgetUsage retires a session's accounting after its drain goroutine
// has folded the last buffered event, and returns the run's tail. See
// usageDrain for why the order matters. A nil drain is an adopted pane,
// which never had one and has no tail.
func (m *Manager) forgetUsage(key string, drain *usageDrain) runTail {
	if drain == nil {
		if m.Usage != nil {
			m.Usage.Forget(key)
		}
		return runTail{}
	}
	select {
	case <-drain.done:
	case <-time.After(usageDrainGrace):
		log.Printf("warning: session %s: usage drain still running after %v, retiring its accounting anyway", key, usageDrainGrace)
	}
	var wedged bool
	select {
	case <-drain.done:
	default:
		wedged = true
	}
	tail := drain.retire(m.Usage, key)
	if wedged {
		// The stream was not folded to its end, so nothing says how it ended.
		tail.ended = false
	}
	return tail
}

// Instance returns the live instance for a session key, or nil when
// marvel has none (an adopted pane, or a session created before this
// daemon started).
func (m *Manager) Instance(key string) runtime.Instance {
	m.imu.Lock()
	defer m.imu.Unlock()
	inst, ok := m.instances[key]
	if !ok {
		return nil
	}
	return inst
}

// instanceTeardownGrace bounds how long session teardown waits on a
// harness stream that has not noticed it is finished.
const instanceTeardownGrace = 3 * time.Second

// retireInstance kills the instance for a key if marvel holds one. It
// reports two separate facts: whether there was an instance, and the kill
// error if the pane may still be there. A pane that is already gone is not
// a failure of the retirement (tmux.ErrPaneGone is swallowed), but any
// other kill error is returned so Delete can keep the row (marvel#364).
// The instance is released either way; a retry goes through the driver.
// It also returns the run's tail, for a cancelled run's record.
func (m *Manager) retireInstance(key string) (bool, runTail, error) {
	m.sessionEnded(key)
	inst, drain := m.takeInstance(key)
	if inst == nil {
		return false, m.forgetUsage(key, drain), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), instanceTeardownGrace)
	defer cancel()
	err := inst.Kill(ctx)
	tail := m.forgetUsage(key, drain)
	if err != nil && !errors.Is(err, tmux.ErrPaneGone) {
		return true, tail, err
	}
	return true, tail, nil
}

// sessionEnded tells SessionEnded, when set, that a session's process is gone
// or being killed. It runs before the kill so a refused kill still revokes.
//
// The row stays Running until the kill settles, so it is marked Ending first:
// a seat that asks for a credential in that window is refused, instead of
// being issued one after its tokens were revoked.
func (m *Manager) sessionEnded(key string) {
	if m.SessionEnded == nil {
		return
	}
	err := m.store.UpdateSession(key, func(live *api.Session) error {
		live.Ending = true
		return nil
	})
	if err != nil && !errors.Is(err, api.ErrNotFound) {
		log.Printf("warning: session %s: mark ending: %v", key, err)
	}
	m.SessionEnded(key)
}

// detachInstance retires the stream of a session whose pane already
// vanished. Distinct from retireInstance so the reap path does not log a
// kill-pane failure for a pane it knows is gone. It returns the run's
// tail for the reap path's run record.
func (m *Manager) detachInstance(key string) runTail {
	m.sessionEnded(key)
	inst, drain := m.takeInstance(key)
	if inst == nil {
		return m.forgetUsage(key, drain)
	}
	ctx, cancel := context.WithTimeout(context.Background(), instanceTeardownGrace)
	defer cancel()
	inst.Detach(ctx)
	return m.forgetUsage(key, drain)
}

// backendEnvLookup resolves an environment variable name against the
// constructed spawn environment: a key the adapter placed in the pane's env
// map wins, and everything else falls back to marvel's own process
// environment, which the tmux pane inherits. That union is the environment
// the harness actually launches into, so it is what the backend classifier
// must read.
func backendEnvLookup(env map[string]string) func(string) string {
	return func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return os.Getenv(k)
	}
}

// directPlan builds the command string directly — the pre-adapter path
// used for ad-hoc sessions or when the adapter can't resolve.
func (m *Manager) directPlan(sess *api.Session) launchPlan {
	cmd, env := m.directCommand(sess)
	// freehand is started only for a role marvel can check it against.
	if stub := runtime.FreehandWithoutRole(sess.Runtime); stub != "" {
		cmd = stub
	}
	return launchPlan{command: cmd, env: env}
}

func (m *Manager) directCommand(sess *api.Session) (string, map[string]string) {
	cmd := sess.Runtime.Command
	for _, arg := range sess.Runtime.Args {
		cmd += " " + shellQuote(arg)
	}
	envs := map[string]string{
		"MARVEL_SESSION": sess.Name,
		"MARVEL_ROLE":    sess.Role,
	}
	// The same lineage the adapter path stamps (runtime.constructedEnv).
	if sess.Predecessor != "" {
		envs[api.PredecessorEnv] = sess.Predecessor
	}
	if sess.DirectorStart != "" {
		envs[api.DirectorStartEnv] = sess.DirectorStart
	}
	if !sess.HandoffRequestedAt.IsZero() {
		envs[api.HandoffRequestedAtEnv] = sess.HandoffRequestedAt.UTC().Format(time.RFC3339)
	}
	if m.SocketPath != "" {
		envs["MARVEL_SOCKET"] = m.SocketPath
		// Same rule as the adapter path: the layout root, when it is not the
		// default, rides beside the socket.
		if h := paths.NonDefaultHome(); h != "" {
			envs[paths.HomeEnv] = h
		}
		switch {
		case m.byFile(sess):
			// Same rule as the adapter path: a file, or no token.
			if path, err := m.writeTokenFile(sess); err != nil {
				log.Printf("session %s: token file: %v; launching without a heartbeat token", sess.Key(), err)
			} else if path != "" {
				envs[api.HeartbeatTokenFileEnv] = path
			}
		case sess.HeartbeatToken != "":
			envs[api.HeartbeatTokenEnv] = sess.HeartbeatToken
		}
	}
	// What marvel run --env recorded on the session, through the refusals the
	// role env gets (marvel#1450).
	runtime.MergeDeclaredEnv(envs, sess.Name, "run env", sess.Runtime.Env)
	return cmd, envs
}

// Delete destroys a session: kills the tmux pane and removes from the store.
func (m *Manager) Delete(key string) error {
	return m.deleteSession(key, false)
}

// KillPastDeadline deletes a live run of a scheduled role that passed its
// schedule's active_deadline. It is Delete with one difference: the run is
// recorded failed, with run.deadline, instead of cancelled. A deadline kill
// is a failed run, so it spends an attempt and follows retries and
// on_failure; a cancelled record settles the firing with none of that
// (scheduled-runs section 2). A run that had already ended is classified
// as Delete classifies it.
func (m *Manager) KillPastDeadline(key string) error {
	return m.deleteSession(key, true)
}

func (m *Manager) deleteSession(key string, pastDeadline bool) error {
	sess, err := m.store.GetSession(key)
	if err != nil {
		return err
	}

	// Prefer the instance: it kills the pane and retires the stream in
	// one step. Sessions with no instance (adopted panes, or a row kept by
	// an earlier failed kill) fall back to the driver.
	// Read the pane before the kill: a headless run that already ended
	// keeps its PaneID until the next reap, and its outcome is the exit
	// status, not a cancellation. A status that cannot be read counts as
	// live, which is the conservative record (cancelled, no exit status).
	ended, endedSt := false, tmux.PaneStatus{}
	if sess.PaneID != "" && m.paneStatus != nil {
		if st, serr := m.paneStatus(sess.PaneID); serr == nil && (!st.Exists || st.Dead) {
			ended, endedSt = true, st
		}
	}
	had, tail, kerr := m.retireInstance(key)
	if !had && sess.PaneID != "" {
		if err := m.killPane(sess.PaneID); err != nil && !errors.Is(err, tmux.ErrPaneGone) {
			kerr = err
		}
	}
	if kerr != nil {
		return m.keepAfterFailedKill(sess, kerr)
	}

	// A live run this delete ended is a cancelled run. A row whose pane
	// was already gone was recorded when it was reaped. A pane that had
	// already ended but was not yet reaped is classified as reap would:
	// exit 0 on a headless run succeeded, anything else failed.
	switch {
	case sess.PaneID == "":
	case ended && headlessCompleted(sess, endedSt):
		m.recordScheduledRun(sess, api.RunSucceeded, endedSt.ExitStatus, tail)
	case ended:
		m.recordScheduledRun(sess, api.RunFailed, endedSt.ExitStatus, tail)
	case pastDeadline:
		m.recordRun(sess, api.RunFailed, "", tail, events.KindRunDeadline)
	default:
		m.recordScheduledRun(sess, api.RunCancelled, "", tail)
	}
	return m.dropSession(sess, "session deleted")
}

// keepAfterFailedKill is Delete's answer to a kill that did not take. The
// process may still be running, so the row stays: marked failed with the
// kill error and its PaneID, it holds its index, and nextIndex cannot give
// the same name, home and checkout to a replacement. It is not alive, so it
// holds no replica slot, and the health loop (Running rows only) never
// charges it again. ReapDead finishes the delete once the pane is gone; a
// repeated Delete retries the kill through the driver. marvel#364.
func (m *Manager) keepAfterFailedKill(sess api.Session, kerr error) error {
	key := sess.Key()
	if err := m.store.UpdateSession(key, func(live *api.Session) error {
		live.State = api.SessionFailed
		live.KillError = kerr.Error()
		return nil
	}); err != nil {
		log.Printf("warning: session %s: mark kill-failed: %v", key, err)
	}
	log.Printf("warning: session %s: kill pane %s failed, row kept: %v", key, sess.PaneID, kerr)
	events.Emit(m.Events, events.Event{
		Kind:      events.KindSessionKillFailed,
		Severity:  events.SeverityWarning,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   key,
		Message:   fmt.Sprintf("kill pane %s failed, row kept so its name is not reused: %v", sess.PaneID, kerr),
	})
	return fmt.Errorf("delete session %s: kill pane %s failed, row kept: %w", key, sess.PaneID, kerr)
}

// teardownViews removes a session's read-only views. A failure is logged: the
// session's removal never waits on it.
func (m *Manager) teardownViews(key string) {
	if m.Views == nil {
		return
	}
	if err := m.Views.Teardown(key); err != nil {
		log.Printf("warning: session %s: remove views: %v", key, err)
	}
}

// dropSession removes a session's row once its pane is known to be gone,
// sweeps its overlay, and emits session.deleted.
func (m *Manager) dropSession(sess api.Session, message string) error {
	key := sess.Key()
	if err := m.store.DeleteSession(key); err != nil {
		return fmt.Errorf("delete session %s from store: %w", key, err)
	}

	// Sweep the per-session backend overlay (design: ephemeral, swept with the
	// session). Best-effort; a missing file is not an error.
	m.sweepBackendOverlay(sess)
	m.teardownViews(key)
	m.removeTokenFile(sess)
	m.sessionLocks.Delete(key)

	log.Printf("session %s deleted", key)
	events.Emit(m.Events, events.Event{
		Kind:      events.KindSessionDeleted,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   key,
		Task:      sess.Task,
		Message:   message,
	})
	return nil
}

// ReapedSession captures the identity of a session whose pane vanished
// and that ReapDead removed from the store. Carries the role coordinates
// so the team controller can attribute the crash to the right role for
// restart bookkeeping — the reap path is one of two converging points
// into the crash-loop backoff logic (the other is the health path). See
// ArcavenAE/marvel#11.
type ReapedSession struct {
	Key       string
	Workspace string
	Team      string
	Role      string
}

// paneListing answers PaneStatus for one ReapDead pass from a single
// list-panes of the whole server, read on the first question.
//
// A pane the listing does not hold is not taken as gone: it is confirmed with
// the one-pane read before ReapDead acts on it, so a pane created after the
// listing, or one named in a form the listing does not use, is never reaped on
// an absence the single read would not report. Only a pane that really is gone
// costs the second tmux client, and a healthy pass makes none. A listing error
// is every question's error, as the one-pane read's was.
type paneListing struct {
	m     *Manager
	read  bool
	panes map[string]tmux.PaneStatus
	err   error
}

func (l *paneListing) status(paneID string) (tmux.PaneStatus, error) {
	if !l.read {
		l.read = true
		l.panes, l.err = l.m.driver.PaneStatuses()
	}
	if l.err != nil {
		return tmux.PaneStatus{}, l.err
	}
	if st, ok := l.panes[paneID]; ok {
		return st, nil
	}
	return l.m.driver.PaneStatus(paneID)
}

// SurvivingPanes reports, by session key, which sessions hold a pane that still
// exists and is not dead. It reads only: it reaps, kills and writes nothing, so
// the daemon can ask it before the boot reap (docs/design/resume-on-boot.md
// section 2.2). A tmux outage is an error and an empty answer, never a fleet of
// vanished panes.
func (m *Manager) SurvivingPanes() (map[string]bool, error) {
	out := make(map[string]bool)
	panes := &paneListing{m: m}
	for _, sess := range m.store.ListSessions() {
		if sess.PaneID == "" {
			continue
		}
		st, err := panes.status(sess.PaneID)
		if err != nil {
			return nil, fmt.Errorf("pane status for %s: %w", sess.Key(), err)
		}
		if st.Exists && !st.Dead {
			out[sess.Key()] = true
		}
	}
	return out, nil
}

// ReapDead marks sessions whose tmux pane no longer exists as Crashed
// (keeping them in the store with PaneID cleared so operators see the
// transient via `marvel get sessions`) and returns enough identity
// information for the caller to do per-role bookkeeping.
//
// Previously this method deleted reaped sessions immediately. The
// resulting window — session gone from store, replacement not yet
// spawned because of backoff — left operators with no visible signal
// that a crash had occurred. See ArcavenAE/marvel#10, aae-orc-8ci.
//
// To keep the store bounded, each call first clears any existing
// Crashed sessions for a role before marking the newly-reaped session
// Crashed — so at most one Crashed marker exists per role at a time.
// The team controller's reconcileRole additionally clears Crashed
// markers for a role at the moment it spawns a replacement.
func (m *Manager) ReapDead() []ReapedSession {
	var reaped []ReapedSession
	sessions := m.store.ListSessions()
	// Keys this pass has already marked Crashed. The snapshot above still
	// shows them in their pre-reap state, so clearStaleCrashed cannot see
	// them by state alone; carrying them forward is what keeps the
	// one-marker-per-role cap honest across a pass that reaps several
	// replicas of the same role. See aae-orc-8vlz.
	marked := make(map[string]bool)
	// One list-panes answers the whole pass (marvel#1214: it was one tmux
	// client per paned session per pass), read after the snapshot above so any
	// pane a snapshotted session holds is in it unless it has died.
	panes := &paneListing{m: m}
	for _, sess := range sessions {
		if sess.PaneID == "" {
			// Already reaped (Crashed or Succeeded) or never had a pane. Skip.
			continue
		}
		st, err := panes.status(sess.PaneID)
		if err != nil {
			// A tmux outage is not a fleet of vanished panes. Leave the
			// session as it stands and let the next pass read it again.
			log.Printf("warning: session %s: pane status: %v", sess.Key(), err)
			continue
		}
		if st.Exists && !st.Dead {
			continue
		}
		lostPane := sess.PaneID
		// The harness is gone; its stream has nothing left to say.
		// Detaching here keeps a finished session from leaving a pipe
		// and a parked reader behind.
		tail := m.detachInstance(sess.Key())
		// Before the session is marked, so that no reader sees a finished run
		// without its block.
		m.applyStream(sess, tail)
		// A dead pane kept by remain-on-exit has given up its status;
		// reclaim the window so the store, not tmux, carries the marker.
		// Only for panes marvel made: the fence from finding-014 holds on
		// this path too, and a foreign dead pane is left for its owner.
		//
		// An interactive pane that died inside the early-exit window is read
		// first: its last output goes on the crash record with its exit
		// status (aae-orc-2t0sg), because nothing else keeps it.
		earlyTail := ""
		if st.Exists && st.Dead && st.Created && sess.Runtime.Mode != api.RuntimeModeHeadless {
			if out, cerr := capturePaneTail(m.driver, lostPane); cerr == nil {
				earlyTail = exitTail(out)
			}
		}
		if st.Exists && st.Dead && st.Created {
			if kerr := m.driver.KillPane(lostPane); kerr != nil {
				log.Printf("warning: session %s: reclaim dead pane %s: %v", sess.Key(), lostPane, kerr)
			}
		}

		if sess.KillError != "" {
			// An operator or the reconciler already asked for this row to go
			// and the kill did not take. The pane is gone now, so finish the
			// delete; it is not a crash and charges no backoff (marvel#364).
			// The kill was asked for, so the run was cancelled, not ended.
			m.recordScheduledRun(sess, api.RunCancelled, st.ExitStatus, tail)
			if err := m.dropSession(sess, fmt.Sprintf("pane %s gone after an earlier failed kill; delete completed", lostPane)); err != nil {
				log.Printf("warning: session %s: complete delete: %v", sess.Key(), err)
			}
			continue
		}

		if headlessCompleted(sess, st) {
			log.Printf("session %s: pane %s exited 0, marking succeeded", sess.Key(), lostPane)
			if err := m.store.UpdateSession(sess.Key(), func(live *api.Session) error {
				live.State = api.SessionSucceeded
				live.PaneID = ""
				live.PanePIDStart = ""
				live.ExitStatus = st.ExitStatus
				// No process, no liveness verdict: a finished job is
				// neither healthy nor unhealthy, and the restart path keys
				// on HealthUnhealthy, so this must not read as one.
				live.HealthState = api.HealthUnknown
				return nil
			}); err != nil {
				log.Printf("warning: mark succeeded %s: %v", sess.Key(), err)
				continue
			}
			events.Emit(m.Events, events.Event{
				Kind:      events.KindSessionSucceeded,
				Severity:  events.SeverityInfo,
				Workspace: sess.Workspace,
				Team:      sess.Team,
				Role:      sess.Role,
				Session:   sess.Key(),
				Message:   fmt.Sprintf("pane %s exited 0; replica satisfied", lostPane),
			})
			m.recordScheduledRun(sess, api.RunSucceeded, st.ExitStatus, tail)
			// Not appended to reaped: completion is not a crash and charges
			// no backoff. The session stays in the store holding its slot.
			continue
		}

		if headlessConfigError(sess, st) {
			log.Printf("session %s: pane %s exited %s, a configuration error; marking failed, not relaunching", sess.Key(), lostPane, api.ExitConfig)
			if err := m.store.UpdateSession(sess.Key(), func(live *api.Session) error {
				live.State = api.SessionFailed
				live.PaneID = ""
				live.PanePIDStart = ""
				live.ExitStatus = st.ExitStatus
				// Not unhealthy: the restart path keys on HealthUnhealthy, and
				// a relaunch only repeats the refusal (ADR-010 Amendment 2).
				live.HealthState = api.HealthUnknown
				return nil
			}); err != nil {
				log.Printf("warning: mark config error %s: %v", sess.Key(), err)
				continue
			}
			events.Emit(m.Events, events.Event{
				Kind:      events.KindSessionFailed,
				Severity:  events.SeverityWarning,
				Workspace: sess.Workspace,
				Team:      sess.Team,
				Role:      sess.Role,
				Session:   sess.Key(),
				Message:   fmt.Sprintf("pane %s exited %s: configuration error, not relaunched", lostPane, api.ExitConfig),
			})
			m.recordScheduledRun(sess, api.RunFailed, st.ExitStatus, tail)
			continue
		}

		gone := fmt.Sprintf("pane %s gone (%s)", lostPane, describeExit(st))
		if earlyTail != "" {
			gone += ": last output: " + earlyTail
		}
		log.Printf("session %s: %s, marking crashed", sess.Key(), gone)
		m.clearStaleCrashed(sessions, marked, sess.Workspace, sess.Team, sess.Role, sess.Key())
		if err := m.store.UpdateSession(sess.Key(), func(live *api.Session) error {
			live.State = api.SessionCrashed
			live.PaneID = ""
			live.PanePIDStart = ""
			live.ExitStatus = st.ExitStatus
			// The absence of the pane IS the process-alive verdict
			// (the health path defers to this one for that check), so
			// the last reading taken while the pane was alive must
			// not survive the transition. Without this a session
			// killed out of band reported state=crashed alongside
			// health=healthy. See aae-orc-4bz2.
			live.HealthState = api.HealthUnhealthy
			return nil
		}); err != nil {
			log.Printf("warning: mark crashed %s: %v", sess.Key(), err)
			continue
		}
		marked[sess.Key()] = true
		reaped = append(reaped, ReapedSession{
			Key:       sess.Key(),
			Workspace: sess.Workspace,
			Team:      sess.Team,
			Role:      sess.Role,
		})
		events.Emit(m.Events, events.Event{
			Kind:      events.KindSessionCrashed,
			Severity:  events.SeverityWarning,
			Workspace: sess.Workspace,
			Team:      sess.Team,
			Role:      sess.Role,
			Session:   sess.Key(),
			Message:   gone,
		})
		m.recordScheduledRun(sess, api.RunFailed, st.ExitStatus, tail)
	}
	return reaped
}

// headlessCompleted is the one mapping from a dead pane to Succeeded, and
// it is deliberately narrow: a HEADLESS role whose pane is still listed,
// dead, with a literal exit status of "0".
//
// Everything else stays a crash, which is today's behaviour:
//
//   - An interactive role's pane vanishing means what it always meant.
//     The window closes on exit, tmux keeps nothing, and a service-shaped
//     role wants a process there.
//   - A non-zero status is a failed run. It is reported as crashed rather
//     than as a distinct Failed verdict because retry-on-failure for
//     headless work is a policy question ADR-010 left open (on-failure is
//     not wired on the reap path), so the restart path's existing
//     behaviour is kept and the code is carried on ExitStatus.
//   - An EMPTY status is UNKNOWN, not success: it is how tmux reports
//     death by signal, and below tmux 3.5 it is also how a lost status
//     reads (measured 2026-09-12, aae-orc-bxeh). Treating it as
//     completion would let a killed job hold a replica slot forever, and
//     the cost of the other error is one extra run under backoff.
//   - A pane that is gone entirely (Exists false) has no status to read.
//     On a tmux server started by an older build the global default may
//     not yet be on; the run is re-charged as before and nothing is lost
//     except the shortcut.
func headlessCompleted(sess api.Session, st tmux.PaneStatus) bool {
	return sess.Runtime.Mode == api.RuntimeModeHeadless &&
		st.Exists && st.Dead && st.ExitStatus == "0"
}

// headlessConfigError is the one mapping from a dead pane to a configuration
// error: a headless role whose pane is still listed, dead, with a literal exit
// status of "78" (ADR-010 Amendment 2). No other nonzero status is affected.
func headlessConfigError(sess api.Session, st tmux.PaneStatus) bool {
	return sess.Runtime.Mode == api.RuntimeModeHeadless &&
		st.Exists && st.Dead && st.ExitStatus == api.ExitConfig
}

// describeExit renders a dead pane's status for logs and events.
func describeExit(st tmux.PaneStatus) string {
	switch {
	case !st.Exists:
		return "window closed"
	case st.ExitStatus != "":
		return "exited " + st.ExitStatus
	case st.Signal != "":
		return "signal " + st.Signal
	default:
		return "exit status unknown"
	}
}

// clearStaleCrashed removes any Crashed session for the given role,
// excluding the session about to be marked Crashed. Caps the store at
// one Crashed marker per role so the reap path can't accumulate ghosts
// across a saturated role's many crashes.
//
// snapshot is ReapDead's pre-pass view, and it is deliberately a snapshot:
// the caller iterates it while this function deletes from the live store,
// which is the aliasing a snapshot exists to avoid. But it is stale in two
// directions, and each needs its own handling:
//
//   - Deletions this pass already made still appear in it, so a role reaped
//     twice in one pass re-attempts a delete that has already happened. That
//     returns ErrNotFound, which describes the design rather than a problem,
//     so it is not logged; every other error still is.
//   - Rows this pass already MARKED Crashed still appear with their old
//     state, so a state check alone cannot see them. marked carries those
//     keys forward. Without it, two replicas of one role reaped in the same
//     pass both end Crashed and the cap is breached — and it does not heal:
//     the next pass skips both (PaneID == "") and never calls this again, so
//     the duplicates persist until an unrelated event clears them
//     (ClearCrashedForRole on respawn, or a fresh crash for the role).
//     See aae-orc-8vlz.
func (m *Manager) clearStaleCrashed(snapshot []api.Session, marked map[string]bool, workspace, team, role, exceptKey string) {
	for _, other := range snapshot {
		if other.State != api.SessionCrashed && !marked[other.Key()] {
			continue
		}
		if other.Workspace != workspace || other.Team != team || other.Role != role {
			continue
		}
		if other.Key() == exceptKey {
			continue
		}
		if err := m.store.DeleteSession(other.Key()); err != nil && !errors.Is(err, api.ErrNotFound) {
			log.Printf("warning: delete stale crashed %s: %v", other.Key(), err)
		}
		m.teardownViews(other.Key())
	}
}

// ClearCrashedForRole deletes all Crashed marker sessions for a
// (workspace, team, role). Called by the team controller the moment it
// spawns a replacement — the crash marker has served its observability
// purpose and the fresh session is the new truth.
func (m *Manager) ClearCrashedForRole(workspace, team, role string) {
	for _, sess := range m.store.ListSessions() {
		if sess.State != api.SessionCrashed {
			continue
		}
		if sess.Workspace != workspace || sess.Team != team || sess.Role != role {
			continue
		}
		if err := m.store.DeleteSession(sess.Key()); err != nil {
			log.Printf("warning: clear crashed %s: %v", sess.Key(), err)
		}
		m.teardownViews(sess.Key())
	}
}

// DeleteAllInWorkspace destroys all sessions in a workspace.
func (m *Manager) DeleteAllInWorkspace(workspace string) {
	sessions := m.store.ListSessions()
	for _, s := range sessions {
		if s.Workspace == workspace {
			if err := m.Delete(s.Key()); err != nil {
				log.Printf("warning: delete session %s: %v", s.Key(), err)
			}
		}
	}
}

// CleanupWorkspace tears down the tmux session for a workspace.
func (m *Manager) CleanupWorkspace(workspace string) error {
	m.DeleteAllInWorkspace(workspace)
	return m.driver.KillSession(tmuxSessionName(workspace))
}

// BusEnv is what the session environment needs from a cluster's bus: the
// URL sessions connect to, and the credential for a seat's team and role when the broker carries
// authorization. An adopted anonymous broker returns ok=false for every
// team and sessions connect as they do today (brief 10 section 4).
type BusEnv interface {
	URL() string
	Credential(team, role string) (user, password string, ok bool)
	// GlobalRole is the global role the stored role holds on this cluster,
	// "" for none: config.ResolvedGlobalRole with the cluster's admitted set.
	GlobalRole(role api.Role) string
}

// BusPasswordLookup is what a bus offers to restore a seat's password file: the
// password of a named broker user, which is the user the seat launched as.
type BusPasswordLookup interface {
	PasswordFor(user string) (string, bool)
}

// ErrPlacementRefused is wrapped by the error a refused spawn returns, so a
// caller can tell a placement refusal, which the manager already reports, from
// any other spawn failure.
var ErrPlacementRefused = errors.New("placement refused")

// ErrEnvPlaceholderRefused is the placement refusal for a role env that holds
// the redaction marker. It wraps ErrPlacementRefused, so every caller that
// treats a refusal as a placement refusal still does, and a caller that must
// tell it apart (it never clears by itself, unlike a missing directory) asks
// errors.Is for this one.
var ErrEnvPlaceholderRefused = fmt.Errorf("env placeholder: %w", ErrPlacementRefused)

// checkExposure refuses a session for a role that writes a function its slot has
// read. Every spawn path ends in Create, so this is the one place the ad-hoc run,
// a shift successor and a reconcile spawn all pass; the planner and the shift
// check earlier only to hold quietly (marvel#945). A session with no team record
// or no role of that name declares no writes and is admitted.
func (m *Manager) checkExposure(sess *api.Session) error {
	t, err := m.store.GetTeam(sess.Workspace + "/" + sess.Team)
	if err != nil {
		if errors.Is(err, api.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("refuse to start session %s: team record unreadable: %v: %w", sess.Key(), err, ErrExposureRefused)
	}
	for i := range t.Roles {
		if t.Roles[i].Name != sess.Role {
			continue
		}
		if held, reason := api.ExposureVerdict(m.store, sess.Workspace, sess.Team, &t.Roles[i]); held {
			return fmt.Errorf("refuse to start session %s: %s: %w", sess.Key(), reason, ErrExposureRefused)
		}
		return nil
	}
	return nil
}

// ErrExposureRefused is wrapped by the error Create returns when the role the
// session is for writes a function its slot has read (marvel#945).
var ErrExposureRefused = errors.New("exposure refused")

// ErrSettingsFileRefused is wrapped by the error Create returns when the role's
// policy reads a settings file that cannot be read. The spawn is held, never
// launched without the permission set the file carries.
var ErrSettingsFileRefused = errors.New("settings file refused")

// PlacementRefusal is one role whose spawn is currently refused for its
// directory.
type PlacementRefusal struct {
	Workspace, Team, Role string
	// Reason is what the spawn is refused for: RefusalDirectory,
	// RefusalContainerImage, RefusalContainerRuntime or RefusalHarnessHome.
	Reason  string
	WorkDir string
	Message string
	Since   time.Time
}

// The reasons a spawn is refused for its placement.
const (
	RefusalDirectory        = "directory"
	RefusalContainerImage   = "container image"
	RefusalContainerRuntime = "container runtime"
	RefusalHarnessHome      = "harness home"
	RefusalPrivateDir       = "private directory"
	RefusalEnvPlaceholder   = "env placeholder"
	RefusalSecretArg        = "secret arg"
	// The reasons a profiled spawn is refused; all key under #sandbox.
	RefusalSandboxHost      = "sandbox host"
	RefusalSandboxProfile   = "sandbox profile"
	RefusalSandboxContainer = "sandbox with container"
	RefusalSandboxHarness   = "sandbox harness"
	RefusalSandboxShape     = "sandbox shape"
	RefusalSandboxPrepare   = "sandbox prepare"
	RefusalSandboxChanged   = "sandbox changed"
)

// refusal is the standing record of one refused role, with when it was last
// logged and emitted.
type refusal struct {
	PlacementRefusal
	lastLog, lastEmit time.Time
}

const (
	refusalLogEvery  = 5 * time.Minute
	refusalEmitEvery = 15 * time.Minute
)

// PlacementRefusals lists the roles whose last spawn was refused for a missing
// directory, ordered by team and role. An entry goes when the directory is back.
func (m *Manager) PlacementRefusals() []PlacementRefusal {
	m.refusedMu.Lock()
	defer m.refusedMu.Unlock()
	out := make([]PlacementRefusal, 0, len(m.refused))
	for _, r := range m.refused {
		out = append(out, r.PlacementRefusal)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Team != out[j].Team {
			return out[i].Team < out[j].Team
		}
		return out[i].Role < out[j].Role
	})
	return out
}

// ClearPlacementRefusal drops a role's standing refusal. The controller calls it
// when the role no longer wants a spawn (scaled to zero, or enough replicas
// running) and when the role or its team is gone, so the condition does not
// outlive the want behind it.
func (m *Manager) ClearPlacementRefusal(workspace, team, role string) {
	key := workspace + "/" + team + "/" + role
	// Lock order: libraryMu before refusedMu, as checkLibraries takes them, so
	// this releases refusedMu before it takes libraryMu.
	m.refusedMu.Lock()
	delete(m.refused, key)
	delete(m.refused, key+containerRefusalSuffix)
	delete(m.refused, key+sandboxRefusalSuffix)
	delete(m.refused, key+harnessHomeRefusalSuffix)
	delete(m.refused, key+privateDirRefusalSuffix)
	delete(m.refused, key+bootstrapRefusalSuffix)
	delete(m.refused, key+libraryRefusalSuffix)
	m.refusedMu.Unlock()
	// A hold is not a refusal of this tick: ReleaseLibraryHold drops it. A check
	// still running keeps its entry, so a role has one check at a time however
	// often its refusals are cleared, and so does a run of timeouts.
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	if c := m.libraryChecks[key]; c != nil && !c.running && c.firstFail.IsZero() {
		m.dropPass(c.passed)
		delete(m.libraryChecks, key)
	}
}

func (m *Manager) now() time.Time {
	if m.Clock != nil {
		return m.Clock().UTC()
	}
	return time.Now().UTC()
}

// ComposerContract returns what is known about driving a runtime's composer.
func (m *Manager) ComposerContract(runtimeName string) runtime.ComposerContract {
	return m.adapters.ComposerFor(runtimeName)
}
