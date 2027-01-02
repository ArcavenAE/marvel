// Package config manages marvel's client configuration, modeled after
// kubeconfig. Stores cluster connection details in ~/.marvel/config.yaml.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/service"
)

const (
	// DefaultMRVLPort is the default port for the mrvl:// protocol.
	// Mnemonic: MRVL on phone keypad (M=6, R=7, V=8, L=5).
	DefaultMRVLPort = "6785"

	// SocketEnv overrides the default socket path for both the daemon
	// and the client.
	//
	// The name is not new. Marvel already injects MARVEL_SOCKET into the
	// environment of every agent it spawns (runtime/adapter.go,
	// session/manager.go) and reads it in `marvel ctx-forward`. Until
	// this seam was finished, marvel told every agent where the socket
	// was and then ignored the answer in its own CLI.
	//
	// It exists for the cases the layout cannot serve: an NFS home, where
	// Unix sockets do not work at all, and socket activation, which wants
	// /run. See docs/design/daemon-isolation.md decision 3.
	SocketEnv = "MARVEL_SOCKET"

	// LegacySocket is the machine-global path marvel defaulted to before
	// the socket moved into the layout. Retained only so a config.yaml
	// still pinning it can be recognised and warned about; nothing
	// resolves to it. See aae-orc-t6da.
	LegacySocket = "/tmp/marvel.sock"
)

// DefaultSocket returns the default control socket path,
// ~/.marvel/run/marvel.sock, resolved through the paths layout.
//
// It is a function rather than a constant because the layout is rooted
// at the user's home directory. Two daemons under different homes get
// different sockets, which is the property the previous hardcoded
// constant destroyed: it bypassed a layout that every other runtime
// artifact honors, so daemons isolated by HOME collided anyway.
//
// Falls back to the legacy path only when the home directory cannot be
// determined at all, which is the same condition under which nothing
// else in the layout would work either.
func DefaultSocket() string {
	layout, err := paths.Default()
	if err != nil {
		return LegacySocket
	}
	return layout.RuntimeSocket()
}

// ResolveSocket returns the socket address to use when no --socket flag
// and no cluster entry apply: the MARVEL_SOCKET environment override if
// set, otherwise the layout default.
func ResolveSocket() string {
	if s := os.Getenv(SocketEnv); s != "" {
		return s
	}
	return DefaultSocket()
}

// LegacySocketWarning returns a warning to show the operator when the
// address they are about to use is the old machine-global default,
// or the empty string when there is nothing to warn about.
//
// A stale config that quietly keeps the old behavior reproduces the bug
// the move closes, and the dangerous branch is not the obvious one.
// Measured 2026-08-06: a stale path with nothing listening already fails
// loudly with a connect error and exit 1, but a stale path with ANOTHER
// daemon on it returns a well-formed, successful, empty result with exit
// code 0, and a mutating call reports success against the wrong daemon.
// The path alone cannot distinguish those, so the operator gets told
// rather than guessing.
//
// This warns. It does not rewrite the operator's config.
func LegacySocketWarning(addr string) string {
	if addr != LegacySocket {
		return ""
	}
	return fmt.Sprintf(
		"warning: using the legacy machine-global socket %s; "+
			"the default is now %s. Two daemons can share the legacy path, "+
			"and a client that reaches the wrong one gets an empty answer with "+
			"exit code 0. Update config.yaml, or set %s to silence this.",
		LegacySocket, DefaultSocket(), SocketEnv)
}

// ClientHome returns the layout home this client resolves against,
// ~/.marvel, or the empty string when the home directory cannot be
// determined. It is the expectation a daemon's self-reported home is
// compared with.
func ClientHome() string {
	layout, err := paths.Default()
	if err != nil {
		return ""
	}
	return layout.Home
}

// DaemonHomeWarning returns a warning to show the operator when the
// daemon that answered is rooted at a different layout home than the
// client resolved against, or the empty string when there is nothing to
// warn about.
//
// This is what makes a wrong-daemon hit visible at all. Measured
// 2026-08-06: a client that reaches the wrong daemon gets a well-formed,
// successful, EMPTY answer with exit code 0, and a mutating call reports
// success against the wrong daemon. Neither the path nor the exit code
// distinguishes that from a correct call, so the daemon says which
// layout it is rooted at and the client checks.
//
// It warns. It does not fail the command, and it cannot prevent
// anything: the field arrives on the response, so a mutating call has
// already been carried out by the time this runs. See
// docs/design/daemon-isolation.md decision 8 and aae-orc-sqh0.
//
// Silent by design in three cases:
//
//   - Remote addresses (mrvl://, ssh://, tcp://, host:port). A remote
//     daemon runs under its own home and is EXPECTED to differ; warning
//     there would be noise on every single remote call.
//   - An empty reported home, which is a daemon predating this field.
//   - An empty client home, which leaves nothing to compare against.
func DaemonHomeWarning(addr, daemonHome, clientHome string) string {
	if daemonHome == "" || clientHome == "" {
		return ""
	}
	if !isLocalSocket(addr) {
		return ""
	}
	if daemonHome == clientHome {
		return ""
	}
	return fmt.Sprintf(
		"warning: the daemon at %s is rooted at %s, but this client resolved against %s. "+
			"The answer above came from a different marvel. "+
			"Pass --socket, or set %s, to reach the one you meant.",
		addr, daemonHome, clientHome, SocketEnv)
}

// DialLiteralWarning returns a warning to show the operator when addr
// dials another host by an IPv4 literal, or the empty string when there
// is nothing to warn about.
//
// A name lets a dial site end its own outage when the host moves: the
// resolver hands back the new address. A literal keeps dialing the old one
// and fails until a person edits the config (the network-move
// recovery design). So the docs say to use a name, and this says so at the
// moment a literal is written.
//
// This warns. It does not refuse and it does not rewrite the address.
//
// Silent for a name, a Unix socket, loopback and the unspecified address
// (neither is cross-host), and an IPv6 literal (out of scope here). It is
// never applied to an address marvel recorded itself, only to one an
// operator typed or a config holds.
func DialLiteralWarning(addr string) string {
	host := dialHost(addr)
	if host == "" || strings.Contains(host, ":") {
		return ""
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() {
		return ""
	}
	return fmt.Sprintf(
		"warning: %s dials the IPv4 literal %s. A literal keeps dialing the old "+
			"address after the host moves, and the failure waits for a person; a "+
			"name lets the dial recover on its own. Use a DNS name instead.",
		addr, host)
}

// DialLiteralWarnings returns DialLiteralWarning for every cluster in the
// config, each naming its cluster. It is the validator's form of the same
// check, so add-cluster and a config review cannot disagree.
func (c *Config) DialLiteralWarnings() []string {
	var out []string
	for _, cl := range c.Clusters {
		for _, addr := range []string{cl.Server, cl.Socket} {
			if w := DialLiteralWarning(addr); w != "" {
				out = append(out, fmt.Sprintf("cluster %q: %s", cl.Name, w))
			}
		}
	}
	return out
}

// dialHost returns the host part of a remote address (mrvl://, ssh://,
// tcp:// or host:port), or the empty string for a Unix socket path.
func dialHost(addr string) string {
	rest := addr
	switch {
	case isMRVL(addr), isSSH(addr), strings.HasPrefix(addr, "tcp://"):
		rest = addr[strings.Index(addr, "://")+3:]
	case !paths.IsTCPAddr(addr):
		return ""
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	if h, _, err := net.SplitHostPort(rest); err == nil {
		return h
	}
	return rest
}

// isLocalSocket reports whether addr names a Unix socket on this
// machine. A scheme means remote; otherwise the host:port rule decides,
// and that rule is paths.IsTCPAddr so the client cannot drift from what
// the daemon and the dialer do.
//
// The scheme tests are kept explicit rather than left to the colon in
// "://", so that adding a fourth scheme is a change here and not a
// coincidence of punctuation.
func isLocalSocket(addr string) bool {
	if isMRVL(addr) || isSSH(addr) || strings.HasPrefix(addr, "tcp://") {
		return false
	}
	return !paths.IsTCPAddr(addr)
}

// Config is the top-level marvel client configuration.
type Config struct {
	// Companies holds the library roots and the accepted list
	// (docs/design/companies.md).
	Companies      Companies `yaml:"companies,omitempty"`
	Clusters       []Cluster `yaml:"clusters"`
	CurrentCluster string    `yaml:"current_cluster"`
	// Watchdog tunes the harness-state watchdog
	// (docs/design/harness-state-watchdog-p1.md section 3).
	Watchdog Watchdog `yaml:"watchdog,omitempty"`
	// Watcher tunes the daemon's watcher (docs/design/
	// watcher-mail-age-first-slice.md, 2.3).
	Watcher Watcher `yaml:"watcher,omitempty"`
	// Display holds client display preferences. Nothing here changes what
	// a daemon does.
	Display Display `yaml:"display,omitempty"`
	// AccountNamesRefused is why Load dropped the display.account_names map, or nil.
	// It is not part of the file; a display mistake never reaches the caller as a
	// load error, so no caller can mistake it for an unreadable config.
	AccountNamesRefused error `yaml:"-"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// Display is the client's display preferences.
type Display struct {
	// SessionColumns names the `marvel get sessions` columns, in order.
	// The --columns flag overrides it; empty means the default columns.
	// The name `rest` stands for every column not named elsewhere in the
	// list, and `wide` for the wide set.
	SessionColumns []string `yaml:"session_columns,omitempty"`
	// AccountNames gives the ACCOUNT column display names. A key is the
	// cluster-free account id a plain read prints, optionally qualified as
	// "cluster/id" to name the account on one cluster; a value is the text to
	// show. Display text only: loading refuses a value shaped like a credential.
	AccountNames map[string]string `yaml:"account_names,omitempty"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// Watchdog is the harness-state watchdog's own settings.
type Watchdog struct {
	// Window is how long a session must be quiet before it is a candidate, as
	// a Go duration ("10m"). Empty means the default of ten minutes.
	Window string `yaml:"window,omitempty"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// WatchdogWindow parses Watchdog.Window. Zero with a nil error means the
// default; a value that is not a positive duration is an error.
func (c *Config) WatchdogWindow() (time.Duration, error) {
	if c == nil || c.Watchdog.Window == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(c.Watchdog.Window)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("watchdog.window %q is not a positive duration", c.Watchdog.Window)
	}
	return d, nil
}

// The watcher's modes. The default is report.
const (
	WatcherModeOff    = "off"
	WatcherModeReport = "report"
)

// Watcher is the daemon watcher's own settings.
type Watcher struct {
	// Mode is off or report. Empty means report, which makes one bounded
	// local mail read per interactive seat every 60 seconds on a daemon with a
	// managed bus.
	Mode string `yaml:"mode,omitempty"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// WatcherMode returns the configured mode: report when unset, and an error for
// a word that is neither off nor report.
func (c *Config) WatcherMode() (string, error) {
	if c == nil || c.Watcher.Mode == "" {
		return WatcherModeReport, nil
	}
	switch c.Watcher.Mode {
	case WatcherModeOff, WatcherModeReport:
		return c.Watcher.Mode, nil
	}
	return WatcherModeReport, fmt.Errorf("watcher.mode %q is not off or report", c.Watcher.Mode)
}

// Cluster defines how to connect to a marvel daemon.
type Cluster struct {
	Name     string `yaml:"name"`
	Socket   string `yaml:"socket,omitempty"`   // Unix socket path (local)
	Server   string `yaml:"server,omitempty"`   // mrvl://user@host[:port] (remote)
	Identity string `yaml:"identity,omitempty"` // client private key for this cluster
	// Bus is the cluster's local NATS broker, when it has one. Topology and
	// credentials live here on the daemon's host, never in a workspace
	// manifest (brief 10 section 3, candidate R-96).
	//
	// Bus is sugar: the cluster's services are the Services list, and a
	// bus: block is read as the entry named "bus" of class message-bus and
	// provider nats-server (docs/design/services-list.md section 1.3).
	// Declaring both a bus: block and a services: entry of that class is
	// ErrInvalidService, because the two spellings would name one broker
	// twice. Neither spelling is rewritten into the other.
	Bus *Bus `yaml:"bus,omitempty"`
	// Services is the cluster-level list of services marvel runs, adopts,
	// or reaches (docs/design/services-list.md). Each entry carries the
	// four common fields and a provider body decoded by the driver.
	Services []Service `yaml:"services,omitempty"`
	// ScheduleHistoryMax caps schedule.history on any role this cluster
	// applies.
	ScheduleHistoryMax int `yaml:"schedule_history_max,omitempty"`
	// TeamFileUnknownKeys is what apply does with a team file key this release
	// does not know: "report" (the default) or "refuse".
	TeamFileUnknownKeys string `yaml:"team_file_unknown_keys,omitempty"`
	// ResumeOnBoot and ResumeOnBootWithin are the cluster's resume-on-boot
	// setting and its freshness window (docs/design/resume-on-boot.md section
	// 2.5). Read them through ResumeOnBootEnabled and ResumeOnBootWindow.
	ResumeOnBoot       *bool  `yaml:"resume_on_boot,omitempty"`
	ResumeOnBootWithin string `yaml:"resume_on_boot_within,omitempty"`
	// HostVitals turns on the host vitals sampler (docs/design/host-vitals.md):
	// swap and memory pressure read once a minute and reported, nothing acted
	// on. Unset is off.
	HostVitals bool `yaml:"host_vitals,omitempty"`
	// HostVitalsOrphanExclude lists bundle or executable paths whose processes
	// the host vitals orphan vital never counts. Unset is empty: nothing is
	// excluded.
	HostVitalsOrphanExclude []string `yaml:"host_vitals_orphan_exclude,omitempty"`
	// LoginExpiry turns the login expiry service on or off
	// (docs/design/native-checks.md section 2): a bounded read of each login's
	// own status command, and an event 72 hours before it expires. Unset reads
	// as DefaultLoginExpiry.
	LoginExpiry   *bool `yaml:"login_expiry,omitempty"`
	FailoverMoves *bool `yaml:"failover_moves,omitempty"`
	// AllowCredentialReveal lets the daemon answer credential.reveal on its
	// local socket. Unset or false means reveal is refused.
	AllowCredentialReveal bool `yaml:"allow_credential_reveal,omitempty"`
	// AllowRemoteAttach lets the daemon serve a terminal on its mrvl:// listener
	// (marvel attach on a remote cluster). Unset or false means an attach open
	// and a pty request are refused. The daemon reads it at start.
	// What it reaches: the attach runs a full interactive tmux client, and
	// marvel unbinds nothing in it (the daemon user's own ~/.tmux.conf may
	// change that). An admin key with this on can
	// open windows, run commands and switch to any session on this daemon's tmux
	// server, so it is a shell as the daemon's user, not one desk.
	// The daemon has no deadline of its own for a vanished client: its end of the
	// connection and its tmux client stay attached until TCP keepalive drops the
	// socket, about 2 to 3 minutes by Go's documented defaults (read, not
	// measured), and tmux may size the window to that client meanwhile. A
	// server-side deadline is a separate ticket.
	AllowRemoteAttach bool `yaml:"allow_remote_attach,omitempty"`
	// AccountWarnPercent is the used percentage at which an account's
	// rate-limit window reads as near its limit in get budgets and is reported
	// once. Unset means DefaultAccountWarnPercent; 0 turns it off; 1 to 100 is
	// the level. It is a report and gates nothing.
	AccountWarnPercent *int `yaml:"account_warn_percent,omitempty"`
	// SeatEnv is the environment change the daemon makes for every seat pane it
	// starts on this cluster (docs/admin-guide, seat environment).
	SeatEnv *SeatEnv `yaml:"seat_env,omitempty"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// DefaultLoginExpiry is the login expiry service's state on a cluster that sets
// none. Director ruled it on by default on 2026-11-23, conditional on the proof
// of docs/design/native-checks.md section 2.7 that a daemon-run status read
// raises no keychain dialog. Until that proof is recorded it stays off.
const DefaultLoginExpiry = false

// FailoverMovesOn reports whether this host lets marvel carry out an account
// move. Off by default; off means proposals only.
func (c *Cluster) FailoverMovesOn() bool {
	return c != nil && c.FailoverMoves != nil && *c.FailoverMoves
}

// LoginExpiryOn resolves the cluster's login expiry switch: the cluster's own
// setting, else the default. A nil cluster reads the default.
func (c *Cluster) LoginExpiryOn() bool { return c.loginExpiryOr(DefaultLoginExpiry) }

// loginExpiryOr is LoginExpiryOn with the default passed in, so a test can
// tell "reads the default" from "reads false" while the default is false.
func (c *Cluster) loginExpiryOr(def bool) bool {
	if c != nil && c.LoginExpiry != nil {
		return *c.LoginExpiry
	}
	return def
}

// DefaultAccountWarnPercent is the warning level of a cluster that sets none.
const DefaultAccountWarnPercent = 80

// AccountWarnLevel resolves the cluster's warning level: the default for an
// unset key, 0 for off, and an error for a value outside 0 to 100.
func (c *Cluster) AccountWarnLevel() (int, error) {
	if c == nil || c.AccountWarnPercent == nil {
		return DefaultAccountWarnPercent, nil
	}
	if v := *c.AccountWarnPercent; v >= 0 && v <= 100 {
		return v, nil
	}
	return 0, fmt.Errorf("account_warn_percent %d is outside 0 to 100", *c.AccountWarnPercent)
}

// Service is one entry of a cluster's Services list. The four common
// fields are validated against the registries in internal/service; the
// rest of the mapping is the provider body, kept as parsed so the driver
// decodes it (BusSpec for nats-server) and so Save writes it back as it
// was read.
type Service struct {
	// Name is unique per cluster. The lifted bus: block is named "bus".
	Name string `yaml:"name"`
	// Class is the interface a consumer depends on; registered classes
	// only (service.Class).
	Class string `yaml:"class"`
	// Provider is the driver of the class; registered providers only, and
	// the provider must drive this class (service.Check).
	Provider string `yaml:"provider"`
	// Mode is managed, adopted, or external (service.Mode); "internal" is
	// reserved and refused.
	Mode string `yaml:"mode"`
	// CallerIdentity is what a consumer presents, from the class
	// contract's set. Parsed here; the structural check against the class
	// set and the driver's Delivers, and single-value defaulting, land
	// under aae-orc-chwhk.
	CallerIdentity string `yaml:"caller_identity,omitempty"`
	// URL is what consumers receive.
	URL string `yaml:"url,omitempty"`
	// CAFile trusts the service's own listener when it is TLS.
	CAFile string `yaml:"ca_file,omitempty"`

	// body is the whole mapping as parsed, for the provider to decode its
	// own keys from and for Save to round-trip. Nil for an entry built in
	// code, which then carries its provider body in bus.
	body *yaml.Node
	// bus is the provider body of a lifted bus: block.
	bus *Bus
}

// UnmarshalYAML decodes the common fields and keeps the mapping, so the
// provider body survives without a schema here for every driver's keys.
func (s *Service) UnmarshalYAML(n *yaml.Node) error {
	type plain Service
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*s = Service(p)
	s.body = n
	return nil
}

// MarshalYAML writes the entry back as it was read when it came from a
// file, so a Save after a cluster add does not strip the provider body.
func (s Service) MarshalYAML() (any, error) {
	if s.body != nil {
		return s.body, nil
	}
	type plain Service
	return plain(s), nil
}

// BusSpec is the nats-server provider's body: the Bus fields, decoded
// from the entry's mapping (or carried whole from a lifted bus: block).
// Callers check Provider first; a body decoded for the wrong driver is
// meaningless, not an error.
func (s *Service) BusSpec() (*Bus, error) {
	if s.bus != nil {
		return s.bus, nil
	}
	if s.body == nil {
		return nil, fmt.Errorf("service %q has no provider body", s.Name)
	}
	var b Bus
	if err := s.body.Decode(&b); err != nil {
		return nil, fmt.Errorf("service %q: decode %s body: %w", s.Name, s.Provider, err)
	}
	// The entry's common fields are the record; a duplicate inside the
	// body must agree with them.
	if b.Mode == "" {
		b.Mode = s.Mode
	}
	if b.Class == "" {
		b.Class = s.Class
	}
	if b.Provider == "" {
		b.Provider = s.Provider
	}
	return &b, nil
}

// BusServiceName is the name the lifted bus: block takes in the Services
// list, and the name marvel bus status projects.
const BusServiceName = "bus"

// ErrInvalidService marks a Services entry the registries refuse or a list
// that names one service twice. Callers match it with errors.Is; like
// ErrInvalidBus it rides beside the parsed config.
var ErrInvalidService = errors.New("invalid service entry")

// AllServices returns the cluster's Services list with the bus: block
// lifted in as the entry named "bus". The lift is a read-time view: the
// config file keeps whichever spelling it had. A cluster declaring both a
// bus: block and a message-bus entry is refused, since the two would name
// one broker twice.
func (c *Cluster) AllServices() ([]Service, error) {
	out := append([]Service(nil), c.Services...)
	if c.Bus == nil {
		return out, nil
	}
	for _, s := range c.Services {
		if s.Class == service.ClassMessageBus || s.Name == BusServiceName {
			return nil, fmt.Errorf("%w: cluster %q declares both a bus: block and services entry %q of class %s; keep one spelling", ErrInvalidService, c.Name, s.Name, service.ClassMessageBus)
		}
	}
	lifted, err := c.Bus.lift()
	if err != nil {
		return nil, fmt.Errorf("%w: cluster %q: bus: %w", ErrInvalidService, c.Name, err)
	}
	return append(out, lifted), nil
}

// BusService returns the cluster's message-bus entry, from either
// spelling, or nil when the cluster has none.
func (c *Cluster) BusService() (*Service, error) {
	all, err := c.AllServices()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Class == service.ClassMessageBus {
			return &all[i], nil
		}
	}
	return nil, nil
}

// ValidateServices checks a cluster's Services list, both spellings: names
// unique, class and provider registered and paired, mode one of the three,
// and each nats-server body valid under ValidateBus. Every refusal is
// structural (ADR-007 clause 3).
func ValidateServices(c *Cluster) error {
	_, fails, err := checkServices(c)
	if err != nil {
		return err
	}
	errs := make([]error, 0, len(fails))
	for _, f := range fails {
		errs = append(errs, f.err)
	}
	return errors.Join(errs...)
}

// serviceFailure is one entry's refusal and the entry's position in the list.
type serviceFailure struct {
	index int
	err   error
}

// checkServices runs the per-entry checks of ValidateServices and keeps each
// refusal beside its entry. The error is the list's own (both spellings, or a
// malformed record), which no entry carries.
func checkServices(c *Cluster) ([]Service, []serviceFailure, error) {
	all, err := c.AllServices()
	if err != nil {
		return nil, nil, err
	}
	var fails []serviceFailure
	fail := func(i int, e error) { fails = append(fails, serviceFailure{index: i, err: e}) }
	seen := map[string]bool{}
	for i := range all {
		s := &all[i]
		if s.Name == "" {
			fail(i, fmt.Errorf("%w: cluster %q: services[%d] has no name", ErrInvalidService, c.Name, i))
			continue
		}
		if seen[s.Name] {
			fail(i, fmt.Errorf("%w: cluster %q: service %q is declared twice", ErrInvalidService, c.Name, s.Name))
			continue
		}
		seen[s.Name] = true
		mode, merr := service.ParseMode(s.Mode)
		if merr != nil {
			fail(i, fmt.Errorf("%w: cluster %q: service %q: %w", ErrInvalidService, c.Name, s.Name, merr))
			continue
		}
		if _, _, cerr := service.Check(s.Class, s.Provider, mode); cerr != nil {
			fail(i, fmt.Errorf("%w: cluster %q: service %q: %w", ErrInvalidService, c.Name, s.Name, cerr))
			continue
		}
		if s.Provider == service.ProviderNATSServer {
			b, berr := s.BusSpec()
			if berr != nil {
				fail(i, fmt.Errorf("%w: cluster %q: service %q: %w", ErrInvalidService, c.Name, s.Name, berr))
				continue
			}
			if verr := ValidateBus(c.Name, b); verr != nil {
				fail(i, verr)
			}
		}
	}
	return all, fails, nil
}

// PartitionServices splits a cluster's Services list into the entries the
// daemon can attach and the refusals of the entries it skips. An entry whose
// class, provider, pairing or mode the registries do not carry
// (service.ErrUnregistered) is skipped on its own, so a class declared before
// its driver lands does not take the message bus down with it (marvel#916).
// Any other refusal, or a list that cannot be read, refuses the whole list as
// before: nothing is attachable and every refusal is returned.
func PartitionServices(c *Cluster) ([]Service, []error) {
	all, fails, err := checkServices(c)
	if err != nil {
		return nil, []error{err}
	}
	errs := make([]error, 0, len(fails))
	skip := make(map[int]bool, len(fails))
	whole := false
	for _, f := range fails {
		errs = append(errs, f.err)
		skip[f.index] = true
		if !errors.Is(f.err, service.ErrUnregistered) {
			whole = true
		}
	}
	if whole {
		return nil, errs
	}
	ok := make([]Service, 0, len(all))
	for i := range all {
		if !skip[i] {
			ok = append(ok, all[i])
		}
	}
	return ok, errs
}

// Bus describes a cluster's local broker. There is no credential path (the
// leaf seed is the Store's transient bus/leaf credential and reaches the
// broker through its environment) and no CA field yet (TLS is deferred under
// the interim LAN posture); both are added when their feature is.
type Bus struct {
	// Class and Provider are the Services record's common fields, optional
	// inside a bus: block where they can only be message-bus and
	// nats-server; any other value is refused.
	Class    string `yaml:"class,omitempty"`
	Provider string `yaml:"provider,omitempty"`
	// Mode is managed, adopted, or external (service.Mode). Empty derives
	// from Managed: true is managed, false with a url is adopted. When both
	// are present mode wins and a disagreement is refused. "internal" is
	// reserved by comment in internal/service and refused.
	//
	// ADR-009 reads through this field. Marvel-held secrets for a bus are
	// issuance only while the broker is marvel-supervised, which is mode
	// managed: the daemon mints the admin, seat, and team passwords, can
	// rewrite and reload them, and no third party's console is involved.
	// An adopted or external record carries no marvel-minted secret, and
	// has no field for a foreign one on purpose: holding a credential for
	// a broker marvel did not configure would be custody. The one
	// credential marvel holds for an external broker is the hub leaf
	// seed, ruled separately (the hub operator mints, marvel distributes).
	// Moving a managed broker out of marvel's supervision is the ADR-009
	// tripwire; change the mode and the secrets go with it.
	Mode string `yaml:"mode,omitempty"`
	// CallerIdentity is the Services record's field; see Service.
	CallerIdentity string `yaml:"caller_identity,omitempty"`
	// Managed true means marvel renders the conf and supervises the broker;
	// false adopts an existing broker at URL (the phase-0 path). It is the
	// spelling brief 10's examples use and keeps parsing; Mode is the
	// record.
	Managed bool `yaml:"managed"`
	// managedSet records whether the managed key was present, so a
	// disagreement with mode can be told from an absent bool.
	managedSet bool
	// Listen is the explicit host:port the broker binds. It is never derived
	// from the HOME tag: two daemons in one HOME would derive the same port.
	Listen string `yaml:"listen,omitempty"`
	// URL is what sessions receive as NATS_URL. Defaults to nats://<listen>.
	URL string `yaml:"url,omitempty"`
	// StoreDir is the JetStream store root. Defaults to <StateDir>/nats.
	StoreDir string `yaml:"store_dir,omitempty"`
	// MaxFileStore and MaxMemoryStore cap the broker's JetStream file and
	// memory stores, as a whole number of bytes or a count with a binary
	// unit (KiB, MiB, GiB, TiB). Empty renders no cap, which leaves the
	// broker's own default, so a cluster that sets neither is unchanged.
	MaxFileStore   string `yaml:"max_file_store,omitempty"`
	MaxMemoryStore string `yaml:"max_memory_store,omitempty"`
	// Binary is the absolute path of the nats-server the supervisor execs
	// (aae-orc-n5a4y). Empty keeps today's lookup of nats-server on PATH. It
	// is never relative, never ~-relative and never a version-manager shim
	// directory: that binary receives the leaf seed in its environment, and a
	// shim's answer depends on the caller's working directory. Only a managed
	// bus runs a binary marvel chooses.
	Binary string `yaml:"binary,omitempty"`
	// Seat is the human director seat's home subtree. The seat is not a
	// marvel session, so marvel cannot know it; declaring it renders a
	// broker user named director confined to that subtree (the R-95 seat
	// row) and writes its password to <StateDir>/nats/director.pass.
	// Absent, no director user renders. Only meaningful under mode
	// managed.
	Seat *Seat `yaml:"seat,omitempty"`
	// Hub, when set, makes the broker a leaf of the global tier.
	Hub *Hub `yaml:"hub,omitempty"`
	// LeafClass is the class of this cluster's hub leaf. Empty is a plain
	// leaf. LeafClassDirector marks the one cluster whose broker also
	// carries the director seat, so the seat user gets the director's hub
	// grants. Any other value is refused, and so is the class without a seat
	// and a hub.
	LeafClass string `yaml:"leaf_class,omitempty"`
	// HubMonitor is the loopback address of a hub's monitor, read by this
	// cluster when it shares the hub's host (aae-orc-stqn9). HubExpectedLeafs
	// names the clusters it expects the hub to list.
	HubMonitor       string   `yaml:"hub_monitor,omitempty"`
	HubExpectedLeafs []string `yaml:"hub_expected_leafs,omitempty"`
	// GlobalRoles are the role names this cluster admits to the global tier,
	// beside `supervisor`, which is admitted without being listed. A manifest
	// can declare a role global only if the operator's config names it here.
	GlobalRoles []string `yaml:"global_roles,omitempty"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// LeafClassDirector is the one known bus.leaf_class value.
const LeafClassDirector = "leaf-director"

// Seat names the workspace and team the director seat lives in, both
// subject tokens (R-76). The team names the broker user's subtree, not a
// user: the user is always director.
type Seat struct {
	Workspace string `yaml:"workspace"`
	Team      string `yaml:"team"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// Hub is the global tier a managed broker joins as a leaf: a Service
// record of its own with mode external implied. Its health is the leaf
// link, which the supervisor polls on /leafz every 30s and reports as
// bus.leaf.up and bus.leaf.down.
type Hub struct {
	URL string `yaml:"url"`
	// URLs is the list form of URL, for a hub reachable at more than one
	// address. Set one of url or urls, not both (marvel#575).
	URLs []string `yaml:"urls,omitempty"`
	// CAFile trusts the hub's TLS listener from the rendered leaf remote
	// (aae-orc-i9i23). Empty for a plaintext hub.
	CAFile string `yaml:"ca_file,omitempty"`
	// HostKey is the SHA256 fingerprint of the hub's SSH host key, as a person
	// read it on the hub. With it the daemon may reach the hub at a new
	// address whose computer shows that key; without it nothing changes.
	HostKey string `yaml:"host_key,omitempty"`
	// HostKeyPort is the SSH port the key is read from; zero is 6785.
	HostKeyPort int `yaml:"host_key_port,omitempty"`
	// Extra keeps the keys this release does not know, so Save writes them
	// back.
	Extra map[string]any `yaml:",inline"`
}

// AllURLs is every hub address in order: urls when it is set, else the one
// url, else none.
func (h *Hub) AllURLs() []string {
	if len(h.URLs) > 0 {
		return append([]string(nil), h.URLs...)
	}
	if h.URL != "" {
		return []string{h.URL}
	}
	return nil
}

// ReservedBusUsers are broker user names the renderer owns; a team or
// seat by any of these names is refused, never merged. "marvel" is the sender
// agent id of the escalations the daemon publishes, so no seat may carry it
// (docs/design/handoff-missing-delivery.md, H2).
var ReservedBusUsers = []string{"director", "marvel_admin", "marvel"}

// DefaultGlobalRoleByName is the global role a role holds when its manifest
// declares none, keyed by role name. It is read only when global_role is
// absent, so an old manifest behaves as it always did and nothing widens at
// upgrade.
var DefaultGlobalRoleByName = map[string]string{"supervisor": "supervisor"}

// validSubjectToken checks a name against the R-76 class [A-Za-z0-9_-],
// naming what the name is for in the error.
func validSubjectToken(kind, s string) error {
	if s == "" {
		return fmt.Errorf("%s is empty", kind)
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-'
		if !ok {
			return fmt.Errorf("%s %q contains %q; the class is [A-Za-z0-9_-] and a name is rejected, not rewritten (R-76)", kind, s, string(r))
		}
	}
	return nil
}

// UnmarshalYAML decodes the block and notes whether managed was written,
// which the mode derivation needs and a bool cannot carry.
func (b *Bus) UnmarshalYAML(n *yaml.Node) error {
	type plain Bus
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*b = Bus(p)
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "managed" {
				b.managedSet = true
			}
		}
	}
	return nil
}

// EffectiveMode resolves mode from the two spellings: an explicit mode
// wins; otherwise managed: true is managed and anything else is adopted.
// An explicit mode that disagrees with a written managed bool is refused,
// as is the reserved word or an unknown value.
func (b *Bus) EffectiveMode() (service.Mode, error) {
	if b.Mode == "" {
		if b.Managed {
			return service.ModeManaged, nil
		}
		return service.ModeAdopted, nil
	}
	mode, err := service.ParseMode(b.Mode)
	if err != nil {
		return "", err
	}
	if b.managedSet {
		if b.Managed && mode != service.ModeManaged {
			return "", fmt.Errorf("managed: true disagrees with mode: %s", mode)
		}
		if !b.Managed && mode == service.ModeManaged {
			return "", fmt.Errorf("managed: false disagrees with mode: managed")
		}
	}
	return mode, nil
}

// lift turns a bus: block into the Services entry named "bus". The class
// and provider are implied by the spelling; a value written inside the
// block must agree.
func (b *Bus) lift() (Service, error) {
	if b.Class != "" && b.Class != service.ClassMessageBus {
		return Service{}, fmt.Errorf("class %q is not %s; a bus: block can only be the message bus", b.Class, service.ClassMessageBus)
	}
	if b.Provider != "" && b.Provider != service.ProviderNATSServer {
		return Service{}, fmt.Errorf("provider %q is not %s; a bus: block can only be the nats-server driver", b.Provider, service.ProviderNATSServer)
	}
	mode, err := b.EffectiveMode()
	if err != nil {
		return Service{}, err
	}
	return Service{
		Name:           BusServiceName,
		Class:          service.ClassMessageBus,
		Provider:       service.ProviderNATSServer,
		Mode:           string(mode),
		CallerIdentity: b.CallerIdentity,
		URL:            b.URL,
		bus:            b,
	}, nil
}

// ErrInvalidBus marks a cluster whose bus section is unusable. Callers
// match it with errors.Is; like ErrInvalidClusterName it rides beside the
// parsed config so tolerant callers can proceed.
var ErrInvalidBus = errors.New("invalid bus section")

// storeSizeRE is a whole number with an optional binary unit.
var storeSizeRE = regexp.MustCompile(`^([0-9]+)\s*(KiB|MiB|GiB|TiB)?$`)

// ParseStoreSize reads a JetStream store cap: a positive whole number of
// bytes, or a positive count with a binary unit (KiB, MiB, GiB, TiB). A
// decimal unit such as GB is refused, not guessed at, because it reads as
// 10^9 to some people and 2^30 to others, and the broker's own parser takes
// its own view; the result is rendered as plain bytes so the broker has
// nothing to interpret.
func ParseStoreSize(s string) (int64, error) {
	in := strings.TrimSpace(s)
	m := storeSizeRE.FindStringSubmatch(in)
	if m == nil {
		return 0, fmt.Errorf("%q is not a size: write whole bytes, or a count with a binary unit such as 512MiB or 2GiB (a decimal unit like 2GB is ambiguous and is refused)", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is too large", s)
	}
	mult := int64(1)
	switch m[2] {
	case "KiB":
		mult = 1 << 10
	case "MiB":
		mult = 1 << 20
	case "GiB":
		mult = 1 << 30
	case "TiB":
		mult = 1 << 40
	}
	if n < 1 || n > math.MaxInt64/mult {
		return 0, fmt.Errorf("%q is not a size from 1 byte up to what fits in 63 bits", s)
	}
	return n * mult, nil
}

// defaultHubHostKeyPort is the port of marvel's SSH listener.
const defaultHubHostKeyPort = 6785

// wholeFingerprint reports whether s is an SSH SHA256 fingerprint, all of it.
func wholeFingerprint(s string) bool {
	rest, ok := strings.CutPrefix(s, "SHA256:")
	if !ok {
		return false
	}
	sum, err := base64.RawStdEncoding.DecodeString(rest)
	return err == nil && len(sum) == 32
}

// ValidateBus checks a bus section. A managed broker needs an explicit
// listen host:port; a url or hub url must parse with a nats scheme.
func ValidateBus(cluster string, b *Bus) error {
	if b == nil {
		return nil
	}
	var errs []error
	mode, merr := b.EffectiveMode()
	if merr != nil {
		return fmt.Errorf("%w: cluster %q: %w", ErrInvalidBus, cluster, merr)
	}
	managed := mode == service.ModeManaged
	if b.Class != "" && b.Class != service.ClassMessageBus {
		errs = append(errs, fmt.Errorf("%w: cluster %q: class %q is not %s", ErrInvalidBus, cluster, b.Class, service.ClassMessageBus))
	}
	if b.Provider != "" && b.Provider != service.ProviderNATSServer {
		errs = append(errs, fmt.Errorf("%w: cluster %q: provider %q is not %s", ErrInvalidBus, cluster, b.Provider, service.ProviderNATSServer))
	}
	if managed && b.Listen == "" {
		errs = append(errs, fmt.Errorf("%w: cluster %q: managed bus needs an explicit listen host:port (no derivation from the socket or HOME)", ErrInvalidBus, cluster))
	}
	if b.Listen != "" {
		host, port, err := net.SplitHostPort(b.Listen)
		if err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: listen %q is not host:port: %v", ErrInvalidBus, cluster, b.Listen, err))
		} else {
			if host == "" {
				errs = append(errs, fmt.Errorf("%w: cluster %q: listen %q needs an explicit host", ErrInvalidBus, cluster, b.Listen))
			}
			if n, perr := strconv.Atoi(port); perr != nil || n < 1 || n > 65535 {
				errs = append(errs, fmt.Errorf("%w: cluster %q: listen %q has a bad port", ErrInvalidBus, cluster, b.Listen))
			}
		}
	}
	if !managed && b.Listen == "" && b.URL == "" {
		errs = append(errs, fmt.Errorf("%w: cluster %q: an %s bus needs url", ErrInvalidBus, cluster, mode))
	}
	if b.URL != "" {
		if err := checkNATSURL(b.URL, "nats", "tls"); err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: url: %v", ErrInvalidBus, cluster, err))
		}
	}
	if b.Binary != "" {
		switch {
		case !managed:
			errs = append(errs, fmt.Errorf("%w: cluster %q: binary %q names the nats-server marvel execs, which only a managed bus runs; this bus is %s", ErrInvalidBus, cluster, b.Binary, mode))
		default:
			if err := CheckBusBinary(b.Binary); err != nil {
				errs = append(errs, fmt.Errorf("%w: cluster %q: binary %q %v", ErrInvalidBus, cluster, b.Binary, err))
			}
		}
	}
	for key, val := range map[string]string{"max_file_store": b.MaxFileStore, "max_memory_store": b.MaxMemoryStore} {
		if val == "" {
			continue
		}
		if !managed {
			errs = append(errs, fmt.Errorf("%w: cluster %q: %s caps a broker marvel renders, which only a managed bus is; this bus is %s", ErrInvalidBus, cluster, key, mode))
			continue
		}
		if _, err := ParseStoreSize(val); err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: %s: %v", ErrInvalidBus, cluster, key, err))
		}
	}
	if b.Hub != nil {
		switch {
		case b.Hub.URL != "" && len(b.Hub.URLs) > 0:
			errs = append(errs, fmt.Errorf("%w: cluster %q: hub sets both url and urls; set one, not both", ErrInvalidBus, cluster))
		case len(b.Hub.URLs) > 0:
			for i, u := range b.Hub.URLs {
				if err := checkNATSURL(u, "nats-leaf", "nats", "tls"); err != nil {
					errs = append(errs, fmt.Errorf("%w: cluster %q: hub.urls[%d]: %v", ErrInvalidBus, cluster, i, err))
				}
			}
		default:
			if err := checkNATSURL(b.Hub.URL, "nats-leaf", "nats", "tls"); err != nil {
				errs = append(errs, fmt.Errorf("%w: cluster %q: hub.url: %v", ErrInvalidBus, cluster, err))
			}
		}
		if b.Hub.CAFile != "" && !filepath.IsAbs(cleanPath(b.Hub.CAFile)) {
			errs = append(errs, fmt.Errorf("%w: cluster %q: hub.ca_file %q must be an absolute path (or ~-relative); the broker resolves it, not the daemon", ErrInvalidBus, cluster, b.Hub.CAFile))
		}
		if b.Hub.HostKey != "" && !wholeFingerprint(b.Hub.HostKey) {
			errs = append(errs, fmt.Errorf("%w: cluster %q: hub.host_key %q is not a whole SHA256 fingerprint, as marvel keys host-fingerprint prints it", ErrInvalidBus, cluster, b.Hub.HostKey))
		}
		if b.Hub.HostKeyPort < 0 || b.Hub.HostKeyPort > 65535 {
			errs = append(errs, fmt.Errorf("%w: cluster %q: hub.host_key_port %d is not a port", ErrInvalidBus, cluster, b.Hub.HostKeyPort))
		}
	}
	if b.LeafClass != "" && b.LeafClass != LeafClassDirector {
		errs = append(errs, fmt.Errorf("%w: cluster %q: leaf_class %q is not a known class; write %s or leave it out", ErrInvalidBus, cluster, b.LeafClass, LeafClassDirector))
	}
	if b.LeafClass == LeafClassDirector && (b.Seat == nil || b.Hub == nil) {
		errs = append(errs, fmt.Errorf("%w: cluster %q: leaf_class %s needs both seat and hub; without them it grants nothing", ErrInvalidBus, cluster, b.LeafClass))
	}
	if b.HubMonitor != "" {
		if err := checkHubMonitor(b.HubMonitor); err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: hub_monitor: %v", ErrInvalidBus, cluster, err))
		}
	}
	for _, name := range b.HubExpectedLeafs {
		if err := validSubjectToken("hub_expected_leafs entry", name); err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: hub_expected_leafs: %v", ErrInvalidBus, cluster, err))
		}
	}
	for _, name := range b.GlobalRoles {
		if err := validSubjectToken("global_roles entry", name); err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: %v", ErrInvalidBus, cluster, err))
		}
	}
	if b.Seat != nil {
		if !managed {
			errs = append(errs, fmt.Errorf("%w: cluster %q: seat renders a director user, which only a managed bus can carry; this bus is %s", ErrInvalidBus, cluster, mode))
		}
		if err := validSubjectToken("seat.workspace", b.Seat.Workspace); err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: %v", ErrInvalidBus, cluster, err))
		}
		if err := validSubjectToken("seat.team", b.Seat.Team); err != nil {
			errs = append(errs, fmt.Errorf("%w: cluster %q: %v", ErrInvalidBus, cluster, err))
		}
		for _, r := range ReservedBusUsers {
			if b.Seat.Team == r {
				errs = append(errs, fmt.Errorf("%w: cluster %q: seat.team %q is a reserved broker user name", ErrInvalidBus, cluster, r))
			}
		}
	}
	return errors.Join(errs...)
}

func checkNATSURL(raw string, schemes ...string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q does not parse: %v", raw, err)
	}
	for _, sch := range schemes {
		if u.Scheme == sch {
			if u.Host == "" {
				return fmt.Errorf("%q has no host", raw)
			}
			return nil
		}
	}
	return fmt.Errorf("%q scheme %q is not one of %v", raw, u.Scheme, schemes)
}

// ResolvedBus is a bus section with its defaults filled in. Defaults are
// applied here, at read time, never written back into the config file.
type ResolvedBus struct {
	// Class and Provider are filled to the bus defaults when the block
	// left them implicit; CallerIdentity is carried as declared (its
	// defaulting is aae-orc-chwhk).
	Class          string
	Provider       string
	CallerIdentity string
	// Mode is the effective service.Mode; Managed is true exactly when it
	// is managed, kept for the callers that only ask that.
	Mode     service.Mode
	Managed  bool
	Listen   string
	URL      string
	StoreDir string
	// Binary is the configured nats-server path, or empty for the PATH lookup.
	Binary string
	// MaxFileStore and MaxMemoryStore are the parsed caps in bytes; zero is
	// no cap rendered.
	MaxFileStore   int64
	MaxMemoryStore int64
	HubURL         string
	// HubMonitor and HubExpectedLeafs are the Bus fields of the same names.
	HubMonitor       string
	HubExpectedLeafs []string
	// LeafClass is the Bus field of the same name.
	LeafClass string
	// HubURLs is every hub address, in order; HubURL is its first entry.
	HubURLs []string
	// HubCAFile is ~-expanded, since the broker process reads it.
	HubCAFile string
	// HubHostKey and HubHostKeyPort are the Hub fields of the same names,
	// the port filled in.
	HubHostKey     string
	HubHostKeyPort int
	// Seat is copied through when declared.
	Seat *Seat
	// GlobalRoles is the admitted set as declared, without the implicit
	// supervisor, which ResolvedGlobalRole adds.
	GlobalRoles []string
}

// Resolve fills the bus defaults: url from listen, store_dir under
// stateDir/nats. stateDir is the daemon's Layout.StateDir().
func (b *Bus) Resolve(stateDir string) ResolvedBus {
	mode, err := b.EffectiveMode()
	if err != nil {
		// Resolve does not validate; a section ValidateBus refused resolves
		// as adopted so callers that skipped validation still get a URL.
		mode = service.ModeAdopted
	}
	r := ResolvedBus{
		Class: b.Class, Provider: b.Provider, CallerIdentity: b.CallerIdentity,
		Mode: mode, Managed: mode == service.ModeManaged,
		Listen: b.Listen, URL: b.URL, StoreDir: b.StoreDir, Seat: b.Seat,
		GlobalRoles: b.GlobalRoles,
		LeafClass:   b.LeafClass,
	}
	// Resolve does not validate: a value ValidateBus refuses resolves to no
	// cap rather than to a guess.
	r.Binary = b.Binary
	r.HubMonitor = b.HubMonitor
	r.HubExpectedLeafs = append([]string(nil), b.HubExpectedLeafs...)
	r.MaxFileStore, _ = ParseStoreSize(b.MaxFileStore)
	r.MaxMemoryStore, _ = ParseStoreSize(b.MaxMemoryStore)
	if r.Class == "" {
		r.Class = service.ClassMessageBus
	}
	if r.Provider == "" {
		r.Provider = service.ProviderNATSServer
	}
	if r.URL == "" && r.Listen != "" {
		r.URL = "nats://" + r.Listen
	}
	if r.StoreDir == "" {
		r.StoreDir = filepath.Join(stateDir, "nats")
	}
	if b.Hub != nil {
		r.HubURLs = b.Hub.AllURLs()
		if len(r.HubURLs) > 0 {
			r.HubURL = r.HubURLs[0]
		}
		if b.Hub.CAFile != "" {
			r.HubCAFile = cleanPath(b.Hub.CAFile)
		}
		if b.Hub.HostKey != "" {
			r.HubHostKey, r.HubHostKeyPort = b.Hub.HostKey, b.Hub.HostKeyPort
			if r.HubHostKeyPort == 0 {
				r.HubHostKeyPort = defaultHubHostKeyPort
			}
		}
	}
	return r
}

// ClusterForSocket returns the cluster entry whose socket is the daemon's
// own listen path, or nil. A cluster with neither socket nor server is the
// default local socket. Paths are ~-expanded and cleaned before comparing;
// nothing is rewritten. This is how a daemon finds its bus section: the
// client config names clusters by how to reach them, and the daemon is
// reached at exactly one path.
func (c *Config) ClusterForSocket(socket string) *Cluster {
	want := cleanPath(socket)
	for i := range c.Clusters {
		cl := &c.Clusters[i]
		if cl.Server != "" {
			continue
		}
		have := cl.Socket
		if have == "" {
			have = ResolveSocket()
		}
		if cleanPath(have) == want {
			return cl
		}
	}
	return nil
}

func cleanPath(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	return filepath.Clean(p)
}

// configPath returns config.yaml in the layout root: ~/.marvel, or the root
// MARVEL_HOME names.
func configPath() (string, error) {
	layout, err := paths.Default()
	if err != nil {
		return "", err
	}
	return layout.Config(), nil
}

// Load reads the config from config.yaml in the layout root.
// Returns a default config if the file doesn't exist.
func Load() (*Config, error) {
	path, err := configPath()
	if err != nil {
		return nil, err
	}
	return loadFile(path)
}

// loadFile is Load for the config at path.
func loadFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return defaultConfig(), nil
		}
		return nil, fmt.Errorf("read config: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	// A bad cluster name is reported, not repaired, and the parsed config
	// still comes back beside the error: a caller that can proceed per
	// cluster (listing, removing the offender, resolving an unaffected
	// cluster) checks errors.Is(err, ErrInvalidClusterName) and carries on;
	// every other caller treats it as the failure it is.
	// A refused display.account_names map is display text gone wrong, not an
	// unreadable config, so it never comes back as a load error: it rides on the
	// config for the column loader, and the file's own entry stays as written so
	// a command that loads and saves the config does not erase it.
	if err := cfg.Display.CheckAccountNames(); err != nil {
		cfg.AccountNamesRefused = err
	}
	if err := cfg.Validate(); err != nil {
		return &cfg, err
	}
	return &cfg, nil
}

// ErrInvalidClusterName marks a cluster whose name is outside the subject
// token class. Callers match it with errors.Is.
var ErrInvalidClusterName = errors.New("invalid cluster name")

// ValidateClusterName checks a cluster name against the closed class
// [A-Za-z0-9_-]. The name is the subject token for the cluster's JetStream
// domain, its global inbox, and its presence keys (R-94), so a dot, star,
// right angle bracket, or space would build a subject that is not the
// cluster's. It rejects, naming the offending byte, and never rewrites
// (the R-76 validToken shape from the director shim).
func ValidateClusterName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: name is empty", ErrInvalidClusterName)
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-'
		if !ok {
			return fmt.Errorf("%w: %q contains %q; the class is [A-Za-z0-9_-] and a name is rejected, not rewritten, because a dot, star or right angle bracket would build a subject that is not this cluster's (R-94)", ErrInvalidClusterName, name, string(r))
		}
	}
	return nil
}

// Validate checks every cluster name and bus section. It reports all
// offenders at once, joined, so one load names every entry the operator has
// to fix.
func (c *Config) Validate() error {
	var errs []error
	for _, cl := range c.Clusters {
		if err := ValidateClusterName(cl.Name); err != nil {
			errs = append(errs, err)
		}
		if err := ValidateServices(&cl); err != nil {
			errs = append(errs, err)
		}
		if _, err := cl.SeatEnvSpec(); err != nil {
			errs = append(errs, err)
		}
		if _, err := cl.ResumeOnBootWindow(); err != nil {
			errs = append(errs, fmt.Errorf("cluster %q: %w", cl.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Save writes the config to config.yaml in the layout root, whole or not at
// all.
// It takes no lock: a command that changes the config uses Update or
// EditCompanies.
func Save(cfg *Config) error {
	path, err := configPath()
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	data, err := marshal(cfg)
	if err != nil {
		return err
	}
	return writeWhole(path, data)
}

func marshal(cfg *Config) ([]byte, error) {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}
	return data, nil
}

// defaultConfig returns the config for a fresh install — just the local
// cluster.
//
// Socket is deliberately left empty rather than filled with the resolved
// default, so the address is computed at use time. Baking a path here
// would freeze one home's layout into a file that may be read under
// another, which is the same class of mistake as the hardcoded constant
// this replaced.
func defaultConfig() *Config {
	return &Config{
		Clusters: []Cluster{
			{Name: "local"},
		},
		CurrentCluster: "local",
	}
}

// ResolveCluster returns the connection address for a cluster name.
// If name is empty, uses current_cluster.
func (c *Config) ResolveCluster(name string) (string, error) {
	cl, err := c.GetCluster(name)
	if err != nil {
		return "", err
	}
	if cl == nil {
		return ResolveSocket(), nil
	}
	if cl.Server != "" {
		return cl.Server, nil
	}
	if cl.Socket != "" {
		return cl.Socket, nil
	}
	return ResolveSocket(), nil
}

// GetCluster returns the Cluster struct for a given name, or for the
// current cluster when name is empty. Returns (nil, nil) when there is
// no configured cluster at all (fresh install).
func (c *Config) GetCluster(name string) (*Cluster, error) {
	if name == "" {
		name = c.CurrentCluster
	}
	if name == "" {
		return nil, nil
	}
	for i := range c.Clusters {
		if c.Clusters[i].Name == name {
			return &c.Clusters[i], nil
		}
	}
	return nil, fmt.Errorf("unknown cluster %q (run 'marvel config list' to see available clusters)", name)
}

// AddCluster adds or updates a cluster in the config. identity is
// optional and is preserved or updated when provided. The name must be in
// the subject token class (ValidateClusterName); a bad name is refused
// before anything is written.
func (c *Config) AddCluster(name, addr, identity string) error {
	if err := ValidateClusterName(name); err != nil {
		return err
	}
	for i, cl := range c.Clusters {
		if cl.Name == name {
			if isMRVL(addr) || isSSH(addr) {
				c.Clusters[i].Server = addr
				c.Clusters[i].Socket = ""
			} else {
				c.Clusters[i].Socket = addr
				c.Clusters[i].Server = ""
			}
			if identity != "" {
				c.Clusters[i].Identity = identity
			}
			return nil
		}
	}

	cl := Cluster{Name: name, Identity: identity}
	if isMRVL(addr) || isSSH(addr) {
		cl.Server = addr
	} else {
		cl.Socket = addr
	}
	c.Clusters = append(c.Clusters, cl)
	return nil
}

// RemoveCluster removes a cluster from the config.
func (c *Config) RemoveCluster(name string) error {
	for i, cl := range c.Clusters {
		if cl.Name == name {
			c.Clusters = append(c.Clusters[:i], c.Clusters[i+1:]...)
			if c.CurrentCluster == name {
				c.CurrentCluster = ""
				if len(c.Clusters) > 0 {
					c.CurrentCluster = c.Clusters[0].Name
				}
			}
			return nil
		}
	}
	return fmt.Errorf("cluster %q not found", name)
}

func isMRVL(addr string) bool {
	return len(addr) >= 7 && addr[:7] == "mrvl://"
}

func isSSH(addr string) bool {
	return len(addr) >= 6 && addr[:6] == "ssh://"
}

// ErrInvalidAccountNames marks a display.account_names map the loader refused.
// The map is display text only, so a caller that can do without it matches this
// with errors.Is and carries on with the rest of the config.
var ErrInvalidAccountNames = errors.New("display.account_names")

// accountNameKey is an account id: six lowercase hex characters, optionally
// qualified with the cluster name and a slash.
var accountNameKey = regexp.MustCompile(`^([A-Za-z0-9._-]+/)?[0-9a-f]{6}$`)

// tokenPrefixed is a value that starts the way a known credential does.
var tokenPrefixed = regexp.MustCompile(`^(sk-|ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|xox[abprs]-|eyJ|AKIA)[A-Za-z0-9_-]{10,}`)

// tokenRun is an unbroken run of 32 or more letters and digits. A - or _ ends a
// run, so a hyphenated name such as platform-team-production-account-02 is not
// one (director's ruling on #1443, option 2).
var tokenRun = regexp.MustCompile(`[A-Za-z0-9]{32,}`)

// looksLikeCredential reports whether v is shaped like a credential: a known
// prefix, or one unbroken run of 32 or more letters and digits holding both a
// letter and a digit. A long plain word has no digit and is display text, and a
// run broken by - or _ is a name.
func looksLikeCredential(v string) bool {
	if tokenPrefixed.MatchString(v) {
		return true
	}
	for _, run := range tokenRun.FindAllString(v, -1) {
		var letter, digit bool
		for _, r := range run {
			switch {
			case r >= '0' && r <= '9':
				digit = true
			default:
				letter = true
			}
		}
		if letter && digit {
			return true
		}
	}
	return false
}

// CheckAccountNames checks the display.account_names map. The map is display
// text only: a malformed key, an empty or padded value, a control character, or
// a credential-shaped value is refused. No error carries the value, which could
// be the secret; an error for a value names the key, which has passed the id
// pattern by then. Each error wraps ErrInvalidAccountNames.
func (d Display) CheckAccountNames() error {
	var errs []error
	for k, v := range d.AccountNames {
		switch {
		case !accountNameKey.MatchString(k):
			errs = append(errs, fmt.Errorf("%w: a key is not an account id (six lowercase hex characters, optionally cluster/id)", ErrInvalidAccountNames))
		case v == "" || strings.TrimSpace(v) != v || strings.ContainsFunc(v, unicode.IsControl):
			errs = append(errs, fmt.Errorf("%w: the name for %s is empty, padded with spaces, or holds a control character", ErrInvalidAccountNames, k))
		case looksLikeCredential(v):
			errs = append(errs, fmt.Errorf("%w: the name for %s looks like a credential; names are display text only", ErrInvalidAccountNames, k))
		}
	}
	return errors.Join(errs...)
}

// CheckBusBinary reports why path is not an acceptable bus.binary: it must be
// an absolute path, not ~-relative, and no directory in it may be a shim
// directory ("shims"), because a shim's answer depends on the working
// directory of the caller (aae-orc-n5a4y).
func CheckBusBinary(path string) error {
	if path == "" {
		return errors.New("is empty")
	}
	if !filepath.IsAbs(path) {
		return errors.New("must be an absolute path, not a bare name, a relative path or a ~-relative one")
	}
	for _, part := range strings.Split(filepath.Clean(path), string(filepath.Separator)) {
		if part == "shims" {
			return errors.New("is inside a shim directory, whose answer depends on the caller's working directory; name the real binary")
		}
	}
	return nil
}

// checkHubMonitor accepts a loopback host:port: the hub's monitor takes no
// credential and is read only from the hub's own host, so a host name other
// than localhost, a LAN address, a URL or a bad port is refused.
func checkHubMonitor(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not a host:port", addr)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%q: port %q is out of range 1..65535", addr, port)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("%q is not a loopback address; the monitor is read from the hub's own host", addr)
}

// DefaultResumeOnBootWindow is the freshness bound when a cluster sets none
// (operator ruling 2026-11-23, docs/design/resume-on-boot.md section 5, S2).
const DefaultResumeOnBootWindow = 7 * 24 * time.Hour

// ResumeOnBootEnabled reports the cluster's resume-on-boot setting
// (docs/design/resume-on-boot.md section 2.5): on unless the cluster sets it
// off. A cluster set off is a hard lock that no team or role setting lifts.
func (c *Cluster) ResumeOnBootEnabled() bool {
	return c == nil || c.ResumeOnBoot == nil || *c.ResumeOnBoot
}

// ResumeOnBootWindow is the freshness bound for resume on boot: the cluster's
// resume_on_boot_within, or 7 days when unset or blank. A value that is not a
// positive duration is an error. It reads whole days ("3d") as well as the
// units time.ParseDuration knows.
func (c *Cluster) ResumeOnBootWindow() (time.Duration, error) {
	if c == nil {
		return DefaultResumeOnBootWindow, nil
	}
	raw := strings.TrimSpace(c.ResumeOnBootWithin)
	if raw == "" {
		return DefaultResumeOnBootWindow, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("resume_on_boot_within %q is not a positive duration", raw)
		}
		// A count outside 1 to this bound is no window. Past the bound, and
		// below its negative, the 64-bit nanosecond total wraps, and a wrap can
		// land on a positive value that reads as a valid window.
		if n <= 0 || n > int(math.MaxInt64/int64(24*time.Hour)) {
			return 0, fmt.Errorf("resume_on_boot_within %q is not a positive duration", raw)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return 0, fmt.Errorf("resume_on_boot_within %q is not a positive duration", raw)
		}
		d = parsed
	}
	if d <= 0 {
		return 0, fmt.Errorf("resume_on_boot_within %q is not a positive duration", raw)
	}
	return d, nil
}

// Companies is the companies section of the client config: where installed
// libraries are read from, and which of them a role may use.
type Companies struct {
	Roots    []string          `yaml:"roots,omitempty"`
	Accepted []AcceptedLibrary `yaml:"accepted,omitempty"`
	// Tools names the programs a recipe may ask for as tool:<name>, each an
	// absolute path; Vars the values behind {var:<name>}. SpawnLog is the
	// file a launch from a definition appends its line to; unset, none is
	// written.
	Tools    map[string]string `yaml:"tools,omitempty"`
	Vars     map[string]string `yaml:"vars,omitempty"`
	SpawnLog string            `yaml:"spawn_log,omitempty"`
	// Checks lists the programs a recipe's pre-flight may run, and
	// CheckTimeoutMax the longest limit a recipe may name.
	Checks          []AllowedCheck `yaml:"checks,omitempty"`
	CheckTimeoutMax string         `yaml:"check_timeout_max,omitempty"`
	Extra           map[string]any `yaml:",inline"`
}

// AllowedCheck is one program a pre-flight may run, by absolute path, with the
// names it may take from the recipe's and the role's environment.
type AllowedCheck struct {
	Path  string         `yaml:"path"`
	Env   []string       `yaml:"env,omitempty"`
	Extra map[string]any `yaml:",inline"`
}

// AcceptedLibrary is one entry of the accepted list.
type AcceptedLibrary struct {
	Name    string         `yaml:"name"`
	Version string         `yaml:"version"`
	Hash    string         `yaml:"hash"`
	Extra   map[string]any `yaml:",inline"`
}
