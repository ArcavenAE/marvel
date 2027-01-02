package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
)

// TeamLister is the slice of the Store the manager reads: which teams are
// applied, and whether one holds a supervisor role.
type TeamLister interface {
	ListTeams() []api.Team
}

// BrokerNamer reports the server name the running broker holds. running is
// false when no broker of ours is running; an error means the answer could not
// be read, which a render treats as not knowing.
type BrokerNamer interface {
	ServerName() (name string, running bool, err error)
}

// Reloader tells a running broker to re-read authorization. Supervision
// (aae-orc-xy1dh) wires SIGHUP here; until then the field is nil and a
// regenerate only rewrites the files.
type Reloader interface {
	Reload() error
}

// readingReloader is a Reloader that also says whether the broker's answer to
// the reload was read.
type readingReloader interface {
	ReloadRead() (read bool, err error)
}

// quietable is a Reloader whose events for a reload can be held back.
type quietable interface {
	setQuiet(bool)
}

// Manager keeps a managed broker's rendered configuration current with the
// applied teams. Team passwords are minted here, held in memory for
// injection into session environments (aae-orc-1qyo3), and written only to
// the 0600 authorization file (D3). They are marvel-issued, mean nothing
// outside this broker, and are revoked by rewrite and reload: issuance under
// ADR-009.
//
// Passwords survive a daemon restart or reexec. The authorization file
// marvel renders is already the persisted form of every password it has
// minted, at 0600 in its own state directory, so NewManager reads it back
// instead of minting fresh: a running session's team credential stays
// valid at its next reconnect, the adopted-broker reload after a reexec
// is a no-op when nothing changed, and no material is at rest that was
// not already (bus-as-service.md section 8.2; decided in aae-orc-wzexa).
// A team no longer applied still loses its line at the first Regenerate,
// which is the revocation path, unchanged.
type Manager struct {
	mu          sync.Mutex
	dir         string
	domain      string
	bus         config.ResolvedBus
	teams       TeamLister
	hasLeafSeed func() bool
	admin       User
	seat        string            // the director seat's password; empty when no seat is declared
	hubs        *hubStore         // remembered hub addresses; nil without hub.host_key or a file
	passwords   map[string]string // broker user name (a team, or <team>.supervisor) -> password

	// reloadMu keeps one render and reload at a time: each reads its answer
	// from the broker's log. Taken before mu.
	reloadMu sync.Mutex

	// leafAttached is the operator's connect/disconnect decision, persisted
	// beside the conf and defaulting to attached. It is an atomic rather than
	// mu-guarded state because Supervisor.Status reads it while holding the
	// supervisor lock (aae-orc-ct0l4).
	//
	// Lock order: the supervisor lock, then m.mu, as when Status and Started
	// call a Manager method that takes m.mu. Regenerate calls Reload only after
	// Render has returned, so nothing holds m.mu across Reload. A Process
	// Snapshot is taken before the supervisor lock and never under it
	// (docs/design/code-restructure-plan.md, section 3).
	leafAttached atomic.Bool

	// Reloader is set by supervision once a broker process exists.
	Reloader Reloader
	// Broker answers what the running broker is called, so a render never
	// puts a server_name into a conf the running broker would refuse to
	// reload (aae-orc-a7h5h). Nil reads as no broker running.
	Broker BrokerNamer
	// rendered is the hub remote of the last render, and freshRender that no
	// broker was running for it; baselineRead and heldLogged keep what
	// listedOnly does once.
	rendered                              hubRemote
	freshRender, baselineRead, heldLogged bool

	// Events receives bus.global-role-unadmitted. Nil is safe: the daemon wires
	// its ring, and a test may leave it unset.
	Events events.Emitter

	// known is the set of per-role users the broker has been seen to accept: a
	// real login as the user succeeded. Render mints a user and writes the file,
	// but the broker reads it on a reload that lands later, so Credential hands
	// a per-role user out only from this set and falls back to the team user
	// until then. It is not persisted: after a restart the broker is asked again.
	known map[string]bool
	// verify dials the broker as one user; nil means a real connection.
	verify func(ctx context.Context, url, user, password string) error
	// unadmitted is the set of team/role keys already reported as declaring a
	// global role the cluster does not admit, so the event fires once per
	// change and not at every render.
	unadmitted map[string]bool
	// grantUsers is the set of `<team>.<role>` users the last render minted for
	// a supervises relation, and unresolved the supervises names already
	// reported as naming no applied team (aae-orc-spk60). Both guarded by mu.
	grantUsers map[string]bool
	unresolved map[string]bool
	// confirming and confirmAgain single-flight the background confirmation.
	confirming   atomic.Bool
	confirmAgain atomic.Bool
}

// ConfirmRoleUsers logs in to the broker as each rendered per-role user that is
// not yet known to be accepted, with that user's own password, and records the
// ones that succeed. The dial retries an authorization refusal for a few
// seconds, since the reload that makes the broker read the new file is
// asynchronous. It returns an error naming every user the broker did not accept.
func (m *Manager) ConfirmRoleUsers(ctx context.Context) error {
	type candidate struct{ user, password string }
	m.mu.Lock()
	url, verify := m.bus.URL, m.verify
	var pending []candidate
	for user, pw := range m.passwords {
		if strings.Contains(user, ".") && !m.known[user] {
			pending = append(pending, candidate{user, pw})
		}
	}
	m.mu.Unlock()
	if verify == nil {
		verify = dialAs
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].user < pending[j].user })
	var errs []error
	for _, c := range pending {
		if err := verify(ctx, url, c.user, c.password); err != nil {
			errs = append(errs, fmt.Errorf("the broker does not accept %s yet: %w", c.user, err))
			continue
		}
		m.mu.Lock()
		// The password may have changed, or the user gone, while the dial ran.
		if m.passwords[c.user] == c.password {
			m.known[c.user] = true
		}
		m.mu.Unlock()
	}
	return errors.Join(errs...)
}

// dialAs opens and closes one connection as user.
func dialAs(ctx context.Context, url, user, password string) error {
	nc, err := connectAdmin(ctx, url, user, password)
	if err != nil {
		return err
	}
	nc.Close()
	return nil
}

// confirmAsync runs ConfirmRoleUsers off the caller's path (the caller is often
// the apply RPC under the manager lock). One runs at a time; a request that
// arrives while one is running makes it go round once more.
func (m *Manager) confirmAsync() {
	if !m.confirming.CompareAndSwap(false, true) {
		m.confirmAgain.Store(true)
		return
	}
	go func() {
		defer m.confirming.Store(false)
		for {
			m.confirmAgain.Store(false)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			if err := m.ConfirmRoleUsers(ctx); err != nil {
				log.Printf("bus: %v; a supervisor keeps the team user until it does", err)
			}
			cancel()
			if !m.confirmAgain.Load() {
				return
			}
		}
	}()
}

// SeatPassName is the file beside the rendered conf that holds the director
// seat's password, 0600, rewritten atomically on every render that mints
// it. The operator's MCP env points DIRECTOR_NATS_PASS_FILE at it once and
// rotation needs no re-paste.
const SeatPassName = "director.pass"

// LeafStateName holds the operator's connect/disconnect decision beside the
// rendered conf, so a daemon restart or reexec keeps a disconnected leaf
// disconnected instead of silently reattaching on the next regenerate. Its
// content is "true" or "false"; an absent file means attached, the default
// when a seed is enrolled (aae-orc-ct0l4).
const LeafStateName = "leaf-attached"

// NewManager builds a manager for a managed bus. dir is where the rendered
// files live (Layout.StateDir()/nats); domain is the validated cluster
// name; hasLeafSeed reports whether the Store holds the bus/leaf
// credential. Passwords already in dir's authorization file are recovered;
// only what is missing is minted.
func NewManager(dir, domain string, rb config.ResolvedBus, teams TeamLister, hasLeafSeed func() bool) (*Manager, error) {
	if !rb.Managed {
		return nil, fmt.Errorf("cluster %s: bus is not managed; nothing to render", domain)
	}
	recovered := RecoverPasswords(filepath.Join(dir, AuthName))
	m := &Manager{
		dir:         dir,
		domain:      domain,
		bus:         rb,
		teams:       teams,
		hasLeafSeed: hasLeafSeed,
		passwords:   map[string]string{},
		known:       map[string]bool{},
	}
	pw, ok := recovered[AdminUser]
	if !ok {
		var err error
		if pw, err = NewPassword(); err != nil {
			return nil, err
		}
	}
	m.admin = User{Name: AdminUser, Password: pw}
	if rb.Seat != nil {
		m.seat, ok = recovered[SeatUserName]
		if !ok {
			var err error
			if m.seat, err = NewPassword(); err != nil {
				return nil, err
			}
		}
	}
	for name, pw := range recovered {
		if name == AdminUser || name == SeatUserName {
			continue
		}
		m.passwords[name] = pw
	}
	if n := len(recovered); n > 0 {
		log.Printf("bus: recovered %d password(s) from %s; running sessions keep their credentials", n, filepath.Join(dir, AuthName))
	}
	m.leafAttached.Store(readLeafAttached(filepath.Join(dir, LeafStateName)))
	// A file left by a key since removed still says what the broker was given.
	if _, err := os.Stat(filepath.Join(dir, hubAddrsName)); rb.HubHostKey != "" || err == nil {
		m.hubs = openHubStore(dir, rb.HubHostKey)
	}
	return m, nil
}

// readLeafAttached reads the persisted connect/disconnect decision. A missing
// or unreadable file is attached, the default: an enrolled cluster that never
// issued a disconnect renders and reloads its leaf exactly as before.
func readLeafAttached(path string) bool {
	body, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(body)) != "false"
}

// SeatCredential is the director seat's broker user and password, when the
// cluster declares a seat. It is never injected into a session; it reaches
// the seat through SeatPassPath.
func (m *Manager) SeatCredential() (string, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seat == "" {
		return "", "", false
	}
	return SeatUserName, m.seat, true
}

// SeatPassPath is where the seat password is written.
func (m *Manager) SeatPassPath() string { return filepath.Join(m.dir, SeatPassName) }

// Bus is the resolved section the manager renders from.
func (m *Manager) Bus() config.ResolvedBus { return m.bus }

// Dir is the directory holding the rendered files.
func (m *Manager) Dir() string { return m.dir }

// ConfPath is the path a broker is started with (-c).
func (m *Manager) ConfPath() string { return filepath.Join(m.dir, ConfName) }

// URL is what sessions receive as NATS_URL.
func (m *Manager) URL() string { return m.bus.URL }

// Credential is the broker user and password a seat of the given role presents,
// the session.BusEnv contract. A role that holds a global address
// (config.ResolvedGlobalRole) gets its own `<team>.<role>` user once the broker
// has accepted it (ConfirmRoleUsers); every other role, and a global role whose
// user is absent, not yet written or not yet accepted, gets the team user
// (section 4).
func (m *Manager) Credential(team, role string) (string, string, bool) {
	if user := team + "." + role; m.holdsGlobalRole(team, role) || m.hasGrantUser(user) {
		m.mu.Lock()
		pw, ok := m.passwords[user]
		known := m.known[user]
		m.mu.Unlock()
		// Only a user the broker has been seen to accept: until then, and
		// after a failed write, the team user is the one that works.
		if ok && known {
			return user, pw, true
		}
	}
	pw, ok := m.TeamPassword(team)
	if !ok {
		return "", "", false
	}
	return team, pw, true
}

// GlobalRole is the global role a role holds on this cluster: the resolver's
// answer with this cluster's admitted set, "" for none. The renderer,
// Credential and the seat env all read it, so they cannot disagree.
func (m *Manager) GlobalRole(role api.Role) string {
	return config.ResolvedGlobalRole(role, m.bus.GlobalRoles)
}

// hasGrantUser reports whether the last render minted user for a supervises
// relation.
func (m *Manager) hasGrantUser(user string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.grantUsers[user]
}

// holdsGlobalRole reports whether the stored role team/role resolves to the
// global tier on this cluster.
func (m *Manager) holdsGlobalRole(team, role string) bool {
	for _, t := range m.teams.ListTeams() {
		if t.Name != team {
			continue
		}
		for _, r := range t.Roles {
			if r.Name == role {
				return m.GlobalRole(r) != ""
			}
		}
	}
	return false
}

// Domain is the cluster name the broker serves as its JetStream domain.
func (m *Manager) Domain() string { return m.domain }

// Admin returns marvel's own broker identity, for provisioning. Never hand
// it to a session.
func (m *Manager) Admin() User {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.admin
}

// TeamPassword returns the password minted for a broker user (a team, or a
// per-role `<team>.<role>` user), if it has been rendered. The 1qyo3 spawn path injects it as DIRECTOR_NATS_PASS.
func (m *Manager) TeamPassword(team string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pw, ok := m.passwords[team]
	return pw, ok
}

// PasswordFor returns the password minted for the named broker user, if it has
// been rendered. A seat that launched as one user is restored with that user's
// password, whichever user Credential would name now.
func (m *Manager) PasswordFor(user string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pw, ok := m.passwords[user]
	return pw, ok
}

// Regenerate renders both files and, when anything changed, asks the broker to
// reload. It is the path for a change a running broker can pick up on SIGHUP:
// applied teams, and the leaf connect/disconnect toggle, whose seed already
// rides the broker's environment. A team keeps its password across
// regenerations, so a running session's credential stays valid; a removed
// team's password is dropped and its user disappears from the file, which is
// revocation.
func (m *Manager) Regenerate() (bool, error) {
	changed, _, err := m.regenerate()
	return changed, err
}

// regenerate is Regenerate, also reporting whether a reload was asked for and
// the broker's answer to it was read.
func (m *Manager) regenerate() (changed, read bool, err error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	changed, err = m.Render()
	if err != nil {
		return changed, false, err
	}
	if changed && m.Reloader != nil {
		if r, ok := m.Reloader.(readingReloader); ok {
			read, err = r.ReloadRead()
		} else {
			err = m.Reloader.Reload()
		}
		if err != nil {
			return changed, false, fmt.Errorf("reload broker after rewrite: %w", err)
		}
		_, reading := m.Reloader.(readingReloader)
		m.remoteSent(read || !reading)
	}
	if m.Reloader != nil {
		m.confirmAsync()
	}
	return changed, read, nil
}

// reloadRendered renders and asks the broker to reload even when the files did
// not change, for a list written earlier that the broker has not taken. taken
// is true when the broker answered the reload, or when the reloader cannot
// say and returned no error.
func (m *Manager) reloadRendered() (taken bool, err error) {
	return m.reloadHubList(false)
}

// reloadHubList is reloadRendered, with the broker's own events held back when
// quiet.
func (m *Manager) reloadHubList(quiet bool) (taken bool, err error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	if q, ok := m.Reloader.(quietable); ok {
		q.setQuiet(quiet)
		defer q.setQuiet(false)
	}
	if _, err := m.Render(); err != nil {
		return false, err
	}
	switch r := m.Reloader.(type) {
	case nil:
		return false, errors.New("no broker to reload")
	case readingReloader:
		taken, err = r.ReloadRead()
	default:
		err = r.Reload()
		taken = err == nil
	}
	if err != nil {
		return false, fmt.Errorf("reload broker after rewrite: %w", err)
	}
	m.remoteSent(taken)
	m.confirmAsync()
	return taken, nil
}

// omitServerName reports whether the conf leaves server_name out: when a broker
// is running and does not already hold the cluster's name, or when its name
// cannot be read. With no broker running the next start reads the conf, so the
// name goes in (aae-orc-a7h5h).
func (m *Manager) omitServerName() bool {
	if m.Broker == nil {
		return false
	}
	name, running, err := m.Broker.ServerName()
	switch {
	case !running:
		return false
	case err != nil:
		return true
	default:
		return name != m.domain
	}
}

// Render renders both files and writes them if anything changed, WITHOUT
// asking the broker to reload. The enrollment path uses it when only a fresh
// process can pick the change up: the leaf seed reaches the broker through its
// environment, read once at start (aae-orc-vqq2c), so a broker that booted
// unenrolled cannot resolve a newly rendered leaf remote on SIGHUP and the
// caller restarts instead of reloading a conf the process cannot honor.
func (m *Manager) Render() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	spec := Spec{
		Domain:       m.domain,
		Listen:       m.bus.Listen,
		StoreDir:     m.bus.StoreDir,
		MaxFileStore: m.bus.MaxFileStore, MaxMemoryStore: m.bus.MaxMemoryStore,
		HubURL:       m.bus.HubURL,
		HubURLs:      m.bus.HubURLs,
		LeafClass:    m.bus.LeafClass,
		HubCAFile:    m.bus.HubCAFile,
		LeafSeed:     m.hasLeafSeed != nil && m.hasLeafSeed(),
		LeafAttached: m.leafAttached.Load(),
		Admin:        m.admin,
	}
	spec.OmitServerName = m.omitServerName()
	m.rendered, m.freshRender = hubRemote{}, false
	if m.hubs != nil && m.Broker != nil {
		_, running, _ := m.Broker.ServerName()
		m.freshRender = !running
	}
	// Only a conf that was written can be recorded.
	written := false
	defer func() {
		if !written {
			m.rendered = hubRemote{}
		}
	}()
	if m.hubs != nil {
		// What was given stays listed across renders and restarts, so a
		// render for another reason never drops a good link.
		spec.HubURLs = hubURLsWith(spec.HubURLs, m.hubs.given())
	}
	if spec.HubURL != "" && spec.LeafSeed && spec.LeafAttached {
		urls := spec.HubURLs
		if len(urls) == 0 {
			urls = []string{spec.HubURL}
		}
		spec.ListedOnly = m.listedOnly(urls)
	}
	if m.bus.Seat != nil && m.seat != "" {
		spec.Seat = &SeatUser{Workspace: m.bus.Seat.Workspace, Team: m.bus.Seat.Team, Password: m.seat}
	}
	live := map[string]bool{}
	all := m.teams.ListTeams()
	grants, err := SupervisedGrants(appliedTeams(all))
	if err != nil {
		return false, err
	}
	m.noteUnresolved(all)
	m.grantUsers = make(map[string]bool, len(grants))
	for u := range grants {
		m.grantUsers[u] = true
	}
	for _, t := range all {
		pw, ok := m.passwords[t.Name]
		if !ok {
			var err error
			if pw, err = NewPassword(); err != nil {
				return false, err
			}
			m.passwords[t.Name] = pw
		}
		live[t.Name] = true
		tu := TeamUser{
			Workspace: t.Workspace,
			Team:      t.Name,
			Password:  pw,
		}
		// Each role's own user, minted only when missing and keyed by user name
		// like the team's: a global role's (with a hub), and any role that
		// carries a supervises grant (with or without one). Roles are taken in
		// name order so the rendered file is the same from one render to the
		// next.
		roles := slices.Clone(t.Roles)
		slices.SortFunc(roles, func(a, b api.Role) int { return strings.Compare(a.Name, b.Name) })
		for _, r := range roles {
			user := t.Name + "." + r.Name
			global := m.bus.HubURL != "" && m.GlobalRole(r) != ""
			extra := grants[user]
			if !global && len(extra) == 0 {
				continue
			}
			rpw, ok := m.passwords[user]
			if !ok {
				var err error
				if rpw, err = NewPassword(); err != nil {
					return false, err
				}
				m.passwords[user] = rpw
			}
			live[user] = true
			ru := RoleUser{Role: r.Name, Password: rpw, Inboxes: extra}
			if global {
				tu.GlobalRoles = append(tu.GlobalRoles, ru)
			} else {
				tu.GrantRoles = append(tu.GrantRoles, ru)
			}
		}
		m.noteUnadmitted(t)
		spec.Teams = append(spec.Teams, tu)
	}
	for name := range m.passwords {
		if !live[name] {
			delete(m.passwords, name)
			delete(m.known, name)
		}
	}

	conf, err := RenderConf(spec)
	if err != nil {
		return false, fmt.Errorf("render %s: %w", ConfName, err)
	}
	auth, err := RenderAuth(spec)
	if err != nil {
		return false, fmt.Errorf("render %s: %w", AuthName, err)
	}
	changed, err := WriteFiles(m.dir, conf, auth)
	if err != nil {
		return changed, err
	}
	// The seat file rides every render: written when a seat is declared,
	// removed when none is, so a stale secret never outlives its user
	// line. It does not count as a broker change; the broker reads
	// authorization.conf, not this file.
	if err := m.writeSeatPass(spec.Seat); err != nil {
		return changed, err
	}
	written = true
	m.startsWith()
	return changed, nil
}

// writeSeatPass keeps <dir>/director.pass equal to the seat password, or
// absent when there is no seat. Atomic (temp plus rename) so a reader never
// sees a partial value, 0600 because it is a credential.
func (m *Manager) writeSeatPass(seat *SeatUser) error {
	path := m.SeatPassPath()
	if seat == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
		return nil
	}
	want := []byte(seat.Password + "\n")
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, want) {
		_ = os.Chmod(path, 0o600)
		return nil
	}
	return writeFileAtomic(path, want, 0o600)
}

// writeFileAtomic writes data to a temp file beside path, sets mode, and
// renames it into place.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("rename %s to %s: %w", tmpName, path, err)
	}
	return nil
}

// userLine matches one rendered user entry: `{ user: NAME, password: "PW",`.
// NAME may carry a dot: the per-role user is `<team>.supervisor`, and a pattern
// that stopped at the dot would remint its password on every restart.
// The renderer writes exactly this shape and passwords are URL-safe base64,
// so there is nothing to unescape.
var userLine = regexp.MustCompile(`\{ user: ([A-Za-z0-9_.-]+), password: "([^"]*)",`)

// RecoverPasswords reads the passwords back from a rendered authorization
// file, keyed by user. A missing or unreadable file recovers nothing, which
// is the fresh-start case.
func RecoverPasswords(authPath string) map[string]string {
	out := map[string]string{}
	body, err := os.ReadFile(authPath)
	if err != nil {
		return out
	}
	for _, m := range userLine.FindAllStringSubmatch(string(body), -1) {
		if m[2] != "" {
			out[m[1]] = m[2]
		}
	}
	return out
}

// Adopted is the session.BusEnv for a cluster whose bus is managed: false,
// an existing broker marvel did not configure (the phase-0 path). Sessions
// get the URL and no credential; the broker's own authorization, if any,
// is outside marvel's knowledge.
type Adopted struct {
	url string
	bus config.ResolvedBus
}

// NewAdopted returns the provider for an adopted or external broker.
func NewAdopted(rb config.ResolvedBus) Adopted { return Adopted{url: rb.URL, bus: rb} }

// URL is what sessions receive as NATS_URL.
func (a Adopted) URL() string { return a.url }

// Bus is the resolved section, for status.
func (a Adopted) Bus() config.ResolvedBus { return a.bus }

// GlobalRole is the same resolver answer as the managed broker's, from the
// section the cluster declared.
func (a Adopted) GlobalRole(role api.Role) string {
	return config.ResolvedGlobalRole(role, a.bus.GlobalRoles)
}

// Credential is never available for an adopted broker.
func (a Adopted) Credential(string, string) (string, string, bool) { return "", "", false }

// leafEnrolled reports whether a leaf seed is in the store, so a rendered hub
// link can actually come up. Nil hasLeafSeed means never enrolled.
func (m *Manager) leafEnrolled() bool {
	return m.hasLeafSeed != nil && m.hasLeafSeed()
}

// LeafAttached reports the operator's current connect/disconnect decision.
func (m *Manager) LeafAttached() bool { return m.leafAttached.Load() }

// SetLeafAttached records connect (true) or disconnect (false), persists it
// beside the conf, and regenerates so the leafnodes block appears or
// disappears and the broker reloads without a bounce. It is a no-op reporting
// (false, nil) when the decision is already what is asked. Only the block
// moves: the seed stays enrolled, so a disconnect keeps the enrollment and a
// later connect needs no re-enrollment (aae-orc-ct0l4).
func (m *Manager) SetLeafAttached(attached bool) (bool, error) {
	changed, _, err := m.SetLeafAttachedRead(attached)
	return changed, err
}

// SetLeafAttachedRead is SetLeafAttached, also reporting whether the broker's
// answer to the reload was read. With no answer read the decision is still
// persisted and there is no error.
func (m *Manager) SetLeafAttachedRead(attached bool) (changed, read bool, err error) {
	prev := m.leafAttached.Load()
	if prev == attached {
		return false, false, nil
	}
	m.leafAttached.Store(attached)
	changed, read, err = m.regenerate()
	if err != nil {
		// The broker did not accept the change. Undo the in-memory decision and
		// re-render the previous conf so state, disk, and the broker are
		// consistent again; a retry then re-applies instead of the
		// prev==attached guard turning it into a silent no-op (codex review P1-3).
		m.leafAttached.Store(prev)
		if _, rerr := m.Regenerate(); rerr != nil {
			return changed, read, errors.Join(err, fmt.Errorf("roll back leaf state to %v: %w", prev, rerr))
		}
		return changed, read, err
	}
	// Persist only after the broker accepted the change, so a restart never
	// recovers a decision the broker never applied.
	if werr := m.writeLeafState(attached); werr != nil {
		return changed, read, fmt.Errorf("leaf %v applied but not persisted: %w", attached, werr)
	}
	return changed, read, nil
}

// writeLeafState persists the connect/disconnect decision atomically, 0644
// (it is a flag, not a secret). The directory already exists once the broker
// has been rendered, which is the only time connect/disconnect are reachable.
func (m *Manager) writeLeafState(attached bool) error {
	body := "true\n"
	if !attached {
		body = "false\n"
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return fmt.Errorf("create bus dir %s: %w", m.dir, err)
	}
	return writeFileAtomic(filepath.Join(m.dir, LeafStateName), []byte(body), 0o644)
}

// noteUnadmitted emits bus.global-role-unadmitted for each role of t whose
// manifest declares the supervisor global role but whose name the cluster does
// not admit, once until it is admitted again or the declaration goes. The
// caller holds m.mu.
func (m *Manager) noteUnadmitted(t api.Team) {
	if m.unadmitted == nil {
		m.unadmitted = map[string]bool{}
	}
	for _, r := range t.Roles {
		key := t.Workspace + "/" + t.Name + "/" + r.Name
		declared := r.GlobalRole == api.GlobalRoleSupervisor
		if !declared || m.GlobalRole(r) != "" {
			delete(m.unadmitted, key)
			continue
		}
		if m.unadmitted[key] {
			continue
		}
		m.unadmitted[key] = true
		events.Emit(m.Events, events.Event{
			Kind: events.KindBusGlobalRoleUnadmitted, Severity: events.SeverityWarning,
			Workspace: t.Workspace, Team: t.Name, Role: r.Name,
			Message: fmt.Sprintf("team %s role %s declares global_role %s but the cluster does not admit it (global_roles on the bus entry); it holds no global tier until it is admitted or the declaration is removed", t.Name, r.Name, api.GlobalRoleSupervisor),
		})
	}
}
