package bus

// A computer that changes network, or whose name stops resolving, loses the
// bus link until a person writes a new address. With hub.host_key set the
// daemon remembers addresses where the computer showed that SSH host key, and
// while the link is down gives them to the broker beside the configured ones,
// by a reload.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/knownhosts"
)

// hubAddrsName is the file in the bus state directory that holds the hub
// addresses this daemon has proven.
const hubAddrsName = "hub-addrs.json"

const (
	hubAddrsMax       = 8
	hubAddrMaxAge     = 30 * 24 * time.Hour
	hubAddrsBytes     = 64 << 10
	hubCollectEvery   = 5 * time.Minute
	defaultHubRetry   = time.Minute
	hubDownReadings   = 2
	hubUnprovenRounds = 3
	hubLookupTimeout  = 5 * time.Second
	defaultNATSLeafPt = "7422"
)

// hubAddr is one address of the hub, as an IP literal.
type hubAddr struct {
	Host       string    `json:"host"`
	LastProven time.Time `json:"last_proven"`
}

// hubBook is the file: the host key fingerprint the addresses were proven
// under, every proven address, and those given to the broker.
type hubBook struct {
	Key   string    `json:"key"`
	Addrs []hubAddr `json:"addrs"`
	Given []string  `json:"given"`
	// Owed is saved while the broker has a reload to take, so that a restart
	// keeps it.
	Owed bool `json:"owed,omitempty"`
	// Took is the hub list of the last conf the broker took, and Sent that of
	// a reload since with no answer read.
	Took *hubRemote `json:"took,omitempty"`
	Sent *hubRemote `json:"sent,omitempty"`
}

// hubStore is the book in memory and on disk. Its lock is taken after the
// supervisor's and the manager's, and it takes neither.
type hubStore struct {
	mu   sync.Mutex
	path string
	book hubBook
	key  string // the approved fingerprint
	// owed counts the reloads the broker must take, taken is the last count
	// it took, and removal the last count that took an address off.
	owed, taken, removal uint64
	// The pause and the warning belong to a count: a new one starts afresh.
	tried, warned uint64
	pause         time.Duration
	next          time.Time
	// gone is the last count that took a given address off.
	gone uint64
	// proven holds each address's last proof, also once it is no longer among
	// those kept; aged marks a given address that got too old; unproven counts
	// the rounds a given far end showed no key.
	proven   map[string]time.Time
	aged     map[string]bool
	unproven map[string]int
	// wrong is what showed another key, for the warnings and bus status.
	wrong map[string]wrongHub
}

// wrongHub is an address that showed another key.
type wrongHub struct {
	shown               string
	removed, configured bool
}

// zoneRE bounds an IPv6 zone, which netip takes as any text at all.
var zoneRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// hubHost is s as an address the broker can be given, in canonical form.
func hubHost(s string) (string, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.IsUnspecified() || a.IsMulticast() {
		return "", false
	}
	// A link-local address means nothing without the interface it is on.
	if a.Is6() && a.IsLinkLocalUnicast() && a.Zone() == "" {
		return "", false
	}
	if a.Zone() != "" && !zoneRE.MatchString(a.Zone()) {
		return "", false
	}
	return a.Unmap().String(), true
}

// openHubStore reads the book in dir for the approved key. A file that cannot
// be read whole, that holds anything but addresses, or whose addresses were not
// proven under key is read as empty with a warning. A given address no longer
// remembered is left out. Whatever the broker may hold is owed a reload: after
// a file that listed given addresses, said one was owed, or could not be read.
// A file that names no key proves nothing.
func openHubStore(dir, key string) *hubStore {
	h := &hubStore{
		path: filepath.Join(dir, hubAddrsName), key: key,
		proven: map[string]time.Time{}, aged: map[string]bool{}, unproven: map[string]int{}, wrong: map[string]wrongHub{},
	}
	book, err := readHubBook(h.path)
	switch {
	case err != nil:
		log.Printf("bus: %s is not usable and is read as empty: %v", h.path, err)
		h.oweLocked(true)
	case book.Key == "" || book.Key != key:
		// What the broker took does not depend on the key.
		h.book.Took, h.book.Sent = book.Took, book.Sent
		if len(book.Addrs) > 0 || len(book.Given) > 0 {
			log.Printf("bus: %s was proven under another host key, or names none, and is read as empty", h.path)
		}
		if len(book.Given) == 0 && !book.Owed {
			return h
		}
		h.oweLocked(true)
	default:
		h.book = book
		h.book.Addrs = pruneAddrs(book.Addrs, time.Now())
		for _, a := range h.book.Addrs {
			h.proven[a.Host] = a.LastProven
		}
		if len(book.Given) == 0 && !book.Owed {
			if len(h.book.Addrs) != len(book.Addrs) {
				h.saveLocked()
			}
			return h
		}
		h.book.Given = slices.DeleteFunc(h.book.Given, func(host string) bool {
			return !slices.ContainsFunc(h.book.Addrs, func(a hubAddr) bool { return a.Host == host })
		})
		h.oweLocked(true)
	}
	h.saveLocked()
	return h
}

func readHubBook(path string) (hubBook, error) {
	var book hubBook
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return book, nil
	}
	if err != nil {
		return book, err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, hubAddrsBytes))
	if err != nil {
		return book, err
	}
	if err := json.Unmarshal(body, &book); err != nil {
		return hubBook{}, err
	}
	all := slices.Clone(book.Given)
	for _, a := range book.Addrs {
		all = append(all, a.Host)
	}
	for _, s := range all {
		if c, ok := hubHost(s); !ok || c != s {
			return hubBook{}, fmt.Errorf("%q is not an address", s)
		}
	}
	if len(book.Addrs) > hubAddrsMax || len(book.Given) > hubAddrsMax {
		return hubBook{}, fmt.Errorf("more than %d addresses", hubAddrsMax)
	}
	return book, nil
}

// saveLocked writes the book, whole or not at all, and reports whether it did.
// The caller holds h.mu.
func (h *hubStore) saveLocked() bool {
	h.book.Key = h.key
	body, err := json.Marshal(h.book)
	if err == nil {
		tmp := h.path + ".tmp"
		if err = os.WriteFile(tmp, body, 0o600); err == nil {
			err = os.Rename(tmp, h.path)
		}
	}
	if err != nil {
		log.Printf("bus: %s was not written (%v); what it should say is held in memory", h.path, err)
	}
	return err == nil
}

// pruneAddrs drops addresses last proven too long ago and keeps the newest
// hubAddrsMax, one of them routed when any is: a link-local address never
// reaches another segment.
func pruneAddrs(addrs []hubAddr, now time.Time) []hubAddr {
	out := slices.DeleteFunc(slices.Clone(addrs), func(a hubAddr) bool { return now.Sub(a.LastProven) > hubAddrMaxAge })
	slices.SortStableFunc(out, func(a, b hubAddr) int { return b.LastProven.Compare(a.LastProven) })
	if len(out) <= hubAddrsMax {
		return out
	}
	kept := out[:hubAddrsMax]
	if !slices.ContainsFunc(kept, routed) {
		if i := slices.IndexFunc(out[hubAddrsMax:], routed); i >= 0 {
			kept[hubAddrsMax-1] = out[hubAddrsMax+i]
		}
	}
	return kept
}

func routed(a hubAddr) bool {
	ip, err := netip.ParseAddr(a.Host)
	return err == nil && !ip.IsLinkLocalUnicast() && !ip.IsLoopback()
}

// record applies one round of probes: proven addresses are kept, ones that
// showed another key are forgotten and, if given, taken off the list, and the
// book is pruned and written. An address that only got too old, or fell out
// because eight are kept, stays given. It returns what it took off the list
// and what it forgot.
func (h *hubStore) record(proven, wrong []string, now time.Time) (off, forgot []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, host := range proven {
		if i := slices.IndexFunc(h.book.Addrs, func(a hubAddr) bool { return a.Host == host }); i >= 0 {
			h.book.Addrs[i].LastProven = now
		} else {
			h.book.Addrs = append(h.book.Addrs, hubAddr{Host: host, LastProven: now})
		}
		delete(h.aged, host)
		delete(h.unproven, host)
	}
	for _, host := range wrong {
		switch {
		case slices.Contains(h.book.Given, host):
			off = append(off, host)
		case slices.ContainsFunc(h.book.Addrs, func(a hubAddr) bool { return a.Host == host }):
			forgot = append(forgot, host)
		}
	}
	h.book.Addrs = slices.DeleteFunc(h.book.Addrs, func(a hubAddr) bool { return slices.Contains(wrong, a.Host) })
	for _, a := range h.book.Addrs {
		h.proven[a.Host] = a.LastProven
	}
	for _, host := range h.book.Given {
		if at, ok := h.proven[host]; ok && now.Sub(at) > hubAddrMaxAge {
			h.aged[host] = true
		}
	}
	h.book.Addrs = pruneAddrs(h.book.Addrs, now)
	if len(off) > 0 {
		h.book.Given = slices.DeleteFunc(h.book.Given, func(g string) bool { return slices.Contains(off, g) })
		h.oweLocked(true)
		h.gone = h.owed
	}
	// A file that still holds what was just dropped would give it to the next
	// start. Emptied, it is read as unusable and a reload is owed; a missing
	// one would owe nothing.
	if !h.saveLocked() && len(off)+len(forgot) > 0 {
		if err := os.Truncate(h.path, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("bus: %s could not be emptied (%v)", h.path, err)
		}
	}
	return off, forgot
}

// hosts is every remembered address that is not too old.
func (h *hubStore) hosts(now time.Time) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, a := range pruneAddrs(h.book.Addrs, now) {
		out = append(out, a.Host)
	}
	return out
}

func (h *hubStore) given() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.book.Given)
}

// wanted is the list the broker should hold: what it holds that is still
// remembered, and what was just proven. An address that only failed to answer
// stays. added is what is new in it.
func (h *hubStore) wanted(proven []string) (next, added []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	remembered := func(host string) bool {
		return slices.ContainsFunc(h.book.Addrs, func(a hubAddr) bool { return a.Host == host })
	}
	for _, host := range h.book.Given {
		if remembered(host) {
			next = append(next, host)
		}
	}
	for _, host := range proven {
		if remembered(host) && !slices.Contains(next, host) {
			next = append(next, host)
			added = append(added, host)
		}
	}
	return next, added
}

// setGiven records the list given to the broker and owes the reload for it. An
// address forgotten since the list was made is left out.
func (h *hubStore) setGiven(hosts []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(hosts), func(host string) bool {
		return !slices.Contains(h.book.Given, host) &&
			!slices.ContainsFunc(h.book.Addrs, func(a hubAddr) bool { return a.Host == host })
	})
	removed := slices.ContainsFunc(h.book.Given, func(g string) bool { return !slices.Contains(next, g) })
	var added []string
	for _, host := range next {
		if !slices.Contains(h.book.Given, host) {
			added = append(added, host)
		}
	}
	h.book.Given = next
	if removed || len(added) > 0 {
		h.oweLocked(removed)
	}
	if removed {
		h.gone = h.owed
	}
	h.saveLocked()
}

// lines are what bus status shows: each remembered address, when it was last
// proven, and whether the broker holds it.
func (h *hubStore) lines() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, a := range h.book.Addrs {
		held := "not in the broker's list"
		if slices.Contains(h.book.Given, a.Host) {
			held = "in the broker's list"
		}
		out = append(out, fmt.Sprintf("hub address %s: proven %s, %s", a.Host, a.LastProven.UTC().Format(time.RFC3339), held))
	}
	for _, host := range slices.Sorted(maps.Keys(h.wrong)) {
		if h.wrong[host].configured {
			out = append(out, fmt.Sprintf("hub address %s: a configured URL leads to it and it shows another key; a person has to look", host))
		}
	}
	if h.gone > h.taken {
		out = append(out, "hub list: the broker has not taken a removal yet")
	}
	return out
}

// hubURLsWith is the configured hub addresses and then each given host, with
// the first configured address's scheme and port.
func hubURLsWith(configured, hosts []string) []string {
	if len(configured) == 0 || len(hosts) == 0 {
		return configured
	}
	first, err := url.Parse(configured[0])
	if err != nil {
		return configured
	}
	port := first.Port()
	if port == "" {
		port = defaultNATSLeafPt
	}
	out := slices.Clone(configured)
	for _, host := range hosts {
		u := url.URL{Scheme: first.Scheme, User: first.User, Host: net.JoinHostPort(host, port)}
		if s := u.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// hubProbe is what one round of probes found.
type hubProbe struct {
	proven, wrong []string
	shown         map[string]string // the fingerprint each wrong address showed
}

// probeHub asks each address for its SSH host key, all at once. No
// credential is sent.
func probeHub(hosts []string, port int, approved string) hubProbe {
	keys := make([]ssh.PublicKey, len(hosts))
	var wg sync.WaitGroup
	for i, host := range hosts {
		hostport := net.JoinHostPort(host, strconv.Itoa(port))
		if checkDial(hostport) != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if k, err := knownhosts.Probe(hostport); err == nil {
				keys[i] = k
			}
		}()
	}
	wg.Wait()
	out := hubProbe{shown: map[string]string{}}
	for i, k := range keys {
		switch {
		case k == nil:
		case ssh.FingerprintSHA256(k) == approved:
			out.proven = append(out.proven, hosts[i])
		default:
			out.wrong = append(out.wrong, hosts[i])
			out.shown[hosts[i]] = ssh.FingerprintSHA256(k)
		}
	}
	return out
}

// tendHubAddrs is called with each leaf reading. Probing runs off the loop,
// one round at a time: with the link up it remembers addresses, and with the
// link down for two readings it gives the proven ones to the broker.
func (s *Supervisor) tendHubAddrs(up bool, farEnds []string) {
	// First, and with the link up too: a removal does not wait.
	s.settleOwedReload(up)
	if s.mgr.bus.HubHostKey == "" || !s.mgr.leafEnrolled() || !s.mgr.LeafAttached() {
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	// A change of state makes the other kind of round due at once, and it
	// stays due while a round already running holds this one off.
	if up {
		if s.hubDown > 0 {
			s.hubCollected = time.Time{}
		}
		s.hubDown = 0
	} else {
		if s.hubDown == 0 {
			s.hubRecovered = time.Time{}
		}
		s.hubDown++
	}
	last, every := &s.hubRecovered, s.hubRetry
	if up {
		last, every = &s.hubCollected, hubCollectEvery
	}
	if s.hubBusy || s.hubStopped || (!up && s.hubDown < hubDownReadings) || (!last.IsZero() && now.Sub(*last) < every) {
		return
	}
	s.hubBusy, *last = true, now
	go func() {
		defer func() {
			s.mu.Lock()
			s.hubBusy = false
			s.mu.Unlock()
		}()
		if up {
			s.hubLinkCameUp(farEnds)
			s.collectHubAddrs(farEnds)
		} else {
			s.recoverHubLink()
		}
	}()
}

// collectHubAddrs remembers, of the given addresses, the link's far end and
// every address the configured names resolve to, those that show the approved
// key. The given ones are probed also when the link does not run through them.
func (s *Supervisor) collectHubAddrs(farEnds []string) {
	names := s.resolveConfigured()
	candidates := append(append(s.mgr.hubs.given(), farEnds...), names.found...)
	proven := s.probeRound(hubHosts(candidates), names, nil)
	s.hubMu.Lock()
	if !s.hubIsStopped() {
		old, stale, unproven := s.mgr.hubs.dropFarEnds(farEnds, proven)
		for _, host := range stale {
			s.emit(events.KindBusHubAddressUnproven, events.SeverityWarning, fmt.Sprintf("hub address %s was last proven more than 30 days ago; it is taken off the list at once, which reconnects the link once", host))
		}
		for _, host := range old {
			s.emit(events.KindBusHubAddressUnproven, events.SeverityWarning, fmt.Sprintf("hub address %s, which the link runs through, was last proven more than 30 days ago; it is taken off the list at once, also with the link up, which drops the link for a moment", host))
		}
		for _, host := range unproven {
			s.emit(events.KindBusHubAddressUnproven, events.SeverityWarning, fmt.Sprintf("hub address %s, which the link runs through, has not shown the approved host key in %d rounds: not proven", host, hubUnprovenRounds))
		}
	}
	s.hubMu.Unlock()
	s.settle(true)
}

// hubHosts is each candidate that is an address, once, up to the bound of one
// round.
func hubHosts(candidates []string) []string {
	var hosts []string
	for _, c := range candidates {
		if h, ok := hubHost(c); ok && !slices.Contains(hosts, h) && len(hosts) < 3*hubAddrsMax {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// configuredNames is what the configured URLs name: by number, or through
// names looked up once. found is what every lookup answered, and whole says
// they all did.
type configuredNames struct {
	leads, found []string
	whole        bool
}

func (s *Supervisor) resolveConfigured() configuredNames {
	out := configuredNames{whole: true}
	for _, raw := range s.mgr.bus.HubURLs {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), hubLookupTimeout)
		found, err := s.hubLookup(ctx, u.Hostname())
		cancel()
		if err == nil {
			out.found = append(out.found, found...)
		}
		switch _, numeric := hubHost(u.Hostname()); {
		case numeric:
			out.leads = append(out.leads, u.Hostname())
		case err == nil:
			out.leads = append(out.leads, found...)
		default:
			out.whole = false
		}
	}
	out.leads = hubHosts(out.leads)
	return out
}

// noteWrong brings the record of addresses with another key up to this round,
// and returns those whose warning is due: new, or changed. One that neither
// showed another key now nor is still named is dropped, unless a lookup failed.
func (h *hubStore) noteWrong(found hubProbe, off []string, names configuredNames) (warn map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	warn = map[string]bool{}
	for _, host := range found.proven {
		delete(h.wrong, host)
	}
	for _, host := range found.wrong {
		was, known := h.wrong[host]
		now := wrongHub{shown: found.shown[host], removed: was.removed || slices.Contains(off, host), configured: slices.Contains(names.leads, host)}
		if !now.configured && !names.whole {
			now.configured = was.configured
		}
		warn[host] = !known || was.shown != now.shown || was.configured != now.configured || slices.Contains(off, host)
		h.wrong[host] = now
	}
	for host := range h.wrong {
		if names.whole && !slices.Contains(found.wrong, host) && !slices.Contains(names.leads, host) {
			delete(h.wrong, host)
		}
	}
	return warn
}

func (h *hubStore) wasRemoved(host string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wrong[host].removed
}

// probeAndRecord is one round over hosts alone.
func (s *Supervisor) probeAndRecord(hosts []string) []string {
	return s.probeRound(hosts, s.resolveConfigured(), nil)
}

// probeRound probes hosts, writes what it found, and warns of each that shows
// another key, saying what was done about it. With keep set, only a proven
// address in it is remembered and returned.
func (s *Supervisor) probeRound(hosts []string, names configuredNames, keep []string) []string {
	approved := s.mgr.bus.HubHostKey
	found := probeHub(hosts, s.mgr.bus.HubHostKeyPort, approved)
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if s.hubIsStopped() {
		return nil
	}
	proven := found.proven
	if keep != nil {
		proven = slices.DeleteFunc(slices.Clone(proven), func(h string) bool { return !slices.Contains(keep, h) })
	}
	off, forgot := s.mgr.hubs.record(proven, found.wrong, s.now())
	warn := s.mgr.hubs.noteWrong(found, off, names)
	for _, host := range found.wrong {
		if !warn[host] {
			continue
		}
		configured := slices.Contains(names.leads, host)
		did := "marvel never gave it to the broker, so a person has to look"
		switch {
		case slices.Contains(off, host) && configured:
			did = "marvel's own entry is off the list, and a configured URL still leads to an address that shows another key, so a person has to look"
		case slices.Contains(off, host):
			did = "it is taken off the list at once, also with the link up, which drops the link for a moment; it can stay in use until the broker takes the change"
		case slices.Contains(forgot, host) && configured:
			did = "marvel has forgotten it; it is configured by hand and stays, so a person has to look"
		case slices.Contains(forgot, host):
			did = "forgotten"
		case configured:
			did = "it is configured by hand and stays, so a person has to look"
		case s.mgr.hubs.wasRemoved(host):
			did = "marvel has taken it off its list"
		}
		s.emit(events.KindBusHubAddressWrongKey, events.SeverityWarning, fmt.Sprintf("hub address %s showed host key %s, not the approved %s; %s", host, found.shown[host], approved, did))
	}
	return proven
}

// recoverHubLink gives the broker the remembered addresses that showed the
// approved key when probed in this round or an earlier one. It adds them only
// when the link still reads down, since a change drops a link.
func (s *Supervisor) recoverHubLink() {
	// The configured names are probed too, so that one with another key is
	// said; only what marvel already holds goes on to the list.
	names := s.resolveConfigured()
	held := hubHosts(append(s.mgr.hubs.given(), s.mgr.hubs.hosts(s.now())...))
	proven := s.probeRound(hubHosts(append(slices.Clone(held), names.leads...)), names, append([]string{}, held...))
	s.addToList(proven)
	s.settle(false)
}

func (s *Supervisor) addToList(proven []string) {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if s.hubIsStopped() {
		return
	}
	next, added := s.mgr.hubs.wanted(proven)
	if slices.Equal(next, s.mgr.hubs.given()) {
		return
	}
	if n, _, ok := s.readLeafz(); !ok || n > 0 {
		return
	}
	s.mgr.hubs.setGiven(next)
	for _, host := range added {
		if !slices.Contains(s.hubUnreported, host) {
			s.hubUnreported = append(s.hubUnreported, host)
		}
	}
	s.hubUnreported = slices.DeleteFunc(s.hubUnreported, func(h string) bool { return !slices.Contains(next, h) })
}

// settle asks the broker for a reload it is owed, if one is due. hubMu is held
// through the reload, so that a stop waits for one in flight and none starts
// after it.
func (s *Supervisor) settle(up bool) {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if s.hubIsStopped() {
		return
	}
	which, quiet, due := s.mgr.hubs.claim(s.now(), up)
	if due && !up {
		// The link may have come up since that reading; only a removal is
		// still due then.
		if n, _, ok := s.readLeafz(); !ok || n > 0 {
			which, quiet, due = s.mgr.hubs.claim(s.now(), true)
		}
	}
	if !due {
		return
	}
	taken, err := s.mgr.reloadHubList(quiet)
	if err != nil || !taken {
		why := "no answer to the reload was read"
		if err != nil {
			why = err.Error()
		}
		if s.mgr.hubs.failed(which, s.now(), s.hubRetry, max(s.hubRetry, hubCollectEvery)) {
			s.emit(events.KindBusHubAddressNotTaken, events.SeverityWarning, fmt.Sprintf("the broker has not taken the changed hub list (%s); trying again", why))
		}
		return
	}
	s.mgr.hubs.settled(which)
	s.reportHubAddrsLocked(s.hubUnreported, "leaf link was down; hub address %s showed the approved host key and was given to the broker")
}

// settleOwedReload is settle off the loop, one at a time.
func (s *Supervisor) settleOwedReload(up bool) {
	if s.mgr.hubs == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settling || s.hubStopped {
		return
	}
	s.settling = true
	go func() {
		defer func() {
			s.mu.Lock()
			s.settling = false
			s.mu.Unlock()
		}()
		s.settle(up)
	}()
}

// reportHubAddrsLocked reports each new address once, unless the daemon
// restarts before the broker takes it. One taken off since is not reported.
func (s *Supervisor) reportHubAddrsLocked(hosts []string, says string) {
	given := s.mgr.hubs.given()
	for _, host := range slices.Clone(hosts) {
		if slices.Contains(given, host) {
			s.emit(events.KindBusHubAddressUsed, events.SeverityInfo, fmt.Sprintf(says, host))
		}
		s.hubUnreported = slices.DeleteFunc(s.hubUnreported, func(h string) bool { return h == host })
	}
}

// hubLinkCameUp reports an address not yet reported that the link runs through.
// It settles nothing: the address can be the one a configured name leads to, so
// the link does not show that the broker read the list marvel wrote.
func (s *Supervisor) hubLinkCameUp(farEnds []string) {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	var through []string
	for _, f := range farEnds {
		if h, ok := hubHost(f); ok && slices.Contains(s.hubUnreported, h) {
			through = append(through, h)
		}
	}
	s.reportHubAddrsLocked(through, "leaf link is up through hub address %s, which showed the approved host key and is in the list marvel wrote")
}

func (s *Supervisor) hubIsStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hubStopped
}

// stopHubAddrs ends writing by any round still probing, and waits for one that
// is writing now.
func (s *Supervisor) stopHubAddrs() {
	s.mu.Lock()
	s.hubStopped = true
	s.mu.Unlock()
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
}
