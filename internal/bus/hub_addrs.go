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
}

// hubStore is the book in memory and on disk. Its lock is taken after the
// supervisor's and the manager's, and it takes neither.
type hubStore struct {
	mu   sync.Mutex
	path string
	book hubBook
	// key is the approved fingerprint, "" when none is: then nothing is
	// probed, remembered or given.
	key string
	// owed counts reloads the broker must take that no change of the conf
	// would ask for again; taken is the last one it took.
	owed, taken uint64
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
// proven under key is read as empty with a warning.
func openHubStore(dir, key string) *hubStore {
	h := &hubStore{path: filepath.Join(dir, hubAddrsName), key: key}
	book, err := readHubBook(h.path)
	if err != nil {
		log.Printf("bus: %s is not usable and is read as empty: %v", h.path, err)
		return h
	}
	if book.Key != key {
		if len(book.Addrs) > 0 || len(book.Given) > 0 {
			log.Printf("bus: %s was proven under another host key, or names none, and is read as empty", h.path)
		}
		return h
	}
	h.book = book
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

// writeHubBook writes book to path, whole or not at all.
func writeHubBook(path string, book hubBook) error {
	body, err := json.Marshal(book)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// saveLocked writes the book, whole or not at all. The caller holds h.mu.
func (h *hubStore) saveLocked() {
	h.book.Key = h.key
	if err := writeHubBook(h.path, h.book); err != nil {
		log.Printf("bus: write %s: %v", h.path, err)
	}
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

func (h *hubStore) approved() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.key
}

// setKey changes the approved fingerprint and forgets what the old one
// proved. It reports whether the value changed.
func (h *hubStore) setKey(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if key == h.key {
		return false
	}
	h.key = key
	// A broker holding an address the old key proved is owed a reload.
	if len(h.book.Given) > 0 {
		h.owed++
	}
	if len(h.book.Addrs) > 0 || len(h.book.Given) > 0 {
		h.book = hubBook{}
		h.saveLocked()
	}
	return true
}

func (h *hubStore) oweReload() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.owed++
}

// pendingReload reports whether a reload is owed, and which.
func (h *hubStore) pendingReload() (uint64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.owed, h.owed > h.taken
}

// reloadTaken settles the reloads owed up to which. One owed since stays.
func (h *hubStore) reloadTaken(which uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.taken = max(h.taken, which)
}

// record applies one round of probes made against key: proven addresses are
// kept, ones that showed another key are dropped, and the book is pruned and
// written. A round against a key no longer approved is ignored.
func (h *hubStore) record(key string, proven, wrong []string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if key != h.key {
		return false
	}
	for _, host := range proven {
		if i := slices.IndexFunc(h.book.Addrs, func(a hubAddr) bool { return a.Host == host }); i >= 0 {
			h.book.Addrs[i].LastProven = now
		} else {
			h.book.Addrs = append(h.book.Addrs, hubAddr{Host: host, LastProven: now})
		}
	}
	h.book.Addrs = slices.DeleteFunc(h.book.Addrs, func(a hubAddr) bool { return slices.Contains(wrong, a.Host) })
	h.book.Addrs = pruneAddrs(h.book.Addrs, now)
	h.saveLocked()
	return true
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

// setGiven records the list given to the broker. An address forgotten since
// the list was made is left out.
func (h *hubStore) setGiven(hosts []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.book.Given = slices.DeleteFunc(slices.Clone(hosts), func(host string) bool {
		return !slices.ContainsFunc(h.book.Addrs, func(a hubAddr) bool { return a.Host == host })
	})
	h.saveLocked()
}

// lines are what bus status shows: each remembered address, when it was last
// proven, and whether the broker holds it.
func (h *hubStore) lines() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	if h.key == "" {
		return nil
	}
	for _, a := range h.book.Addrs {
		held := "not in the broker's list"
		if slices.Contains(h.book.Given, a.Host) {
			held = "in the broker's list"
		}
		out = append(out, fmt.Sprintf("hub address %s: proven %s, %s", a.Host, a.LastProven.UTC().Format(time.RFC3339), held))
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
		u := url.URL{Scheme: first.Scheme, Host: net.JoinHostPort(host, port)}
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
	failed        map[string]error  // why an address showed no key
}

// probeHub asks each address for its SSH host key, all at once. No
// credential is sent.
func probeHub(hosts []string, port int, approved string) hubProbe {
	keys := make([]ssh.PublicKey, len(hosts))
	errs := make([]error, len(hosts))
	var wg sync.WaitGroup
	for i, host := range hosts {
		hostport := net.JoinHostPort(host, strconv.Itoa(port))
		if errs[i] = checkDial(hostport); errs[i] != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			keys[i], errs[i] = knownhosts.Probe(hostport)
		}()
	}
	wg.Wait()
	out := hubProbe{shown: map[string]string{}, failed: map[string]error{}}
	for i, k := range keys {
		switch {
		case k == nil:
			out.failed[hosts[i]] = errs[i]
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
	// First, and with the link up too: the reload may be what ends it.
	s.settleOwedReload()
	key := s.mgr.HubKey()
	if key == "" || !s.mgr.leafEnrolled() || !s.mgr.LeafAttached() {
		s.mu.Lock()
		s.noPath, s.noPathSaid = "", false
		s.mu.Unlock()
		return
	}
	now := s.now()
	back := false
	defer func() {
		if back {
			s.emit(events.KindBusHubPathBack, events.SeverityInfo, "the path to the hub is back: the leaf link is up")
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	// A new key makes both kinds of round due at once.
	if key != s.hubKeySeen {
		s.hubKeySeen = key
		s.hubCollected, s.hubRecovered = time.Time{}, time.Time{}
	}
	if up {
		back = s.noPathSaid
		s.noPath, s.noPathSaid = "", false
	}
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

// settleOwedReload asks the broker again for a reload it has not taken, off the
// loop, one at a time.
func (s *Supervisor) settleOwedReload() {
	if _, owed := s.mgr.hubs.pendingReload(); !owed {
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settling || s.hubStopped || (!s.settledAt.IsZero() && now.Sub(s.settledAt) < s.hubRetry) {
		return
	}
	s.settling, s.settledAt = true, now
	go func() {
		defer func() {
			s.mu.Lock()
			s.settling = false
			s.mu.Unlock()
		}()
		s.hubMu.Lock()
		defer s.hubMu.Unlock()
		if s.hubIsStopped() {
			return
		}
		if err := s.mgr.settleHubReload(); err != nil {
			s.emit(events.KindBusHubAddressNotTaken, events.SeverityWarning, fmt.Sprintf("the broker has not taken the changed hub list (%v); trying again", err))
		}
	}()
}

// collectHubAddrs remembers, of the link's far end and every address the
// configured names resolve to, those that show the approved key.
func (s *Supervisor) collectHubAddrs(farEnds []string) {
	candidates := slices.Clone(farEnds)
	for _, raw := range s.mgr.bus.HubURLs {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), hubLookupTimeout)
		found, err := s.hubLookup(ctx, u.Hostname())
		cancel()
		if err == nil {
			candidates = append(candidates, found...)
		}
	}
	s.probeAndRecord(hubHosts(nil, candidates))
}

// hubHosts appends to hosts each candidate that is an address and not yet in
// it, up to the bound of one round.
func hubHosts(hosts, candidates []string) []string {
	for _, c := range candidates {
		if h, ok := hubHost(c); ok && !slices.Contains(hosts, h) && len(hosts) < 2*hubAddrsMax {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// probeAndRecord probes hosts, writes what it found, and warns of each that
// showed another key.
func (s *Supervisor) probeAndRecord(hosts []string) []string {
	key := s.mgr.HubKey()
	found := probeHub(hosts, s.mgr.bus.HubHostKeyPort, key)
	return s.recordProbe(key, found)
}

// recordProbe writes one round made against key and returns what it proved.
func (s *Supervisor) recordProbe(key string, found hubProbe) []string {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if s.hubIsStopped() || !s.mgr.hubs.record(key, found.proven, found.wrong, s.now()) {
		return nil
	}
	for _, host := range found.wrong {
		s.emit(events.KindBusHubAddressWrongKey, events.SeverityWarning, fmt.Sprintf("hub address %s showed host key %s, not the approved %s; dropped", host, found.shown[host], key))
	}
	return found.proven
}

// probeForRecovery probes the remembered addresses and, to tell whether there
// is any path at all, what the configured names resolve to. Only remembered
// addresses are recorded. It returns those proven.
func (s *Supervisor) probeForRecovery() []string {
	key := s.mgr.HubKey()
	remembered := s.mgr.hubs.hosts(s.now())
	hosts := slices.Clone(remembered)
	var unresolved []string
	for _, raw := range s.mgr.bus.HubURLs {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), hubLookupTimeout)
		found, err := s.hubLookup(ctx, u.Hostname())
		cancel()
		if err != nil {
			unresolved = append(unresolved, u.Hostname()+" (name not found)")
			continue
		}
		hosts = hubHosts(hosts, found)
	}
	found := probeHub(hosts, s.mgr.bus.HubHostKeyPort, key)
	s.noteHubPath(hosts, unresolved, found)
	unremembered := func(h string) bool { return !slices.Contains(remembered, h) }
	found.proven = slices.DeleteFunc(found.proven, unremembered)
	found.wrong = slices.DeleteFunc(found.wrong, unremembered)
	return s.recordProbe(key, found)
}

// recoverHubLink gives the broker the remembered addresses that showed the
// approved key when probed in this round or an earlier one. It changes the
// list only when the link still reads down, since a change drops a link: an
// address that has since shown another key stays in the broker's list until
// then. A list the broker has not taken is tried again in the next round.
func (s *Supervisor) recoverHubLink() {
	proven := s.probeForRecovery()
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if s.hubIsStopped() {
		return
	}
	next, added := s.mgr.hubs.wanted(proven)
	changed := !slices.Equal(next, s.mgr.hubs.given())
	if !changed && !s.hubOwed {
		return
	}
	if n, _, ok := s.readLeafz(); !ok || n > 0 {
		return
	}
	if changed {
		s.mgr.hubs.setGiven(next)
		s.hubOwed = true
	}
	for _, host := range added {
		if !slices.Contains(s.hubUnreported, host) {
			s.hubUnreported = append(s.hubUnreported, host)
		}
	}
	s.hubUnreported = slices.DeleteFunc(s.hubUnreported, func(h string) bool { return !slices.Contains(next, h) })
	taken, err := s.mgr.reloadRendered()
	if err != nil || !taken {
		why := "no answer to the reload was read"
		if err != nil {
			why = err.Error()
		}
		s.emit(events.KindBusHubAddressNotTaken, events.SeverityWarning, fmt.Sprintf("the broker has not taken the new hub list (%s); trying again", why))
		return
	}
	s.hubOwed = false
	s.reportHubAddrsLocked(s.hubUnreported)
}

// reportHubAddrsLocked says each of hosts is now in use, once. The caller
// holds s.hubMu.
func (s *Supervisor) reportHubAddrsLocked(hosts []string) {
	for _, host := range slices.Clone(hosts) {
		s.emit(events.KindBusHubAddressUsed, events.SeverityInfo, fmt.Sprintf("leaf link was down; hub address %s showed the approved host key and was given to the broker", host))
		s.hubUnreported = slices.DeleteFunc(s.hubUnreported, func(h string) bool { return h == host })
	}
}

// hubLinkCameUp takes a link whose far end is an address not yet reported as
// proof the broker took the list, whatever the reload said.
func (s *Supervisor) hubLinkCameUp(farEnds []string) {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	var through []string
	for _, f := range farEnds {
		if h, ok := hubHost(f); ok && slices.Contains(s.hubUnreported, h) {
			through = append(through, h)
		}
	}
	if len(through) > 0 {
		s.hubOwed = false
		s.reportHubAddrsLocked(through)
	}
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
