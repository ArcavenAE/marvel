package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/events"
)

const oldFarEnd, newFarEnd = "192.0.2.1", "192.0.2.2"

// bareHub is a supervisor with a hub store and no broker, for what follows from
// the order of proofs, reloads and link readings.
func bareHub(t *testing.T) (*Supervisor, *Manager, *events.Ring) {
	t.Helper()
	r := newHubRig(t)
	m, err := NewManager(r.dir, "t1", r.bus(t, loopbackListen(t), r.approved), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	ring := events.NewRing(64)
	return &Supervisor{mgr: m, ring: ring, now: time.Now}, m, ring
}

// give proves host and writes it into the list, as a round with the link down does.
func give(s *Supervisor, host string) {
	s.mgr.hubs.record([]string{host}, nil, time.Now())
	s.mgr.hubs.setGiven(append(s.mgr.hubs.given(), host))
	s.hubUnreported = append(s.hubUnreported, host)
}

// A link that is up through an address just added does not show that the broker
// took an earlier removal: the address can be the one the name resolves to.
func TestALinkThroughAnAddedAddressDoesNotSettleARemoval(t *testing.T) {
	s, m, _ := bareHub(t)
	give(s, oldFarEnd)
	m.hubs.settled(m.hubs.count())
	m.hubs.record(nil, []string{oldFarEnd}, time.Now())
	give(s, newFarEnd)
	s.hubLinkCameUp([]string{newFarEnd})
	if _, _, due := m.hubs.claim(time.Now(), true); !due {
		t.Error("the removal the broker never took is no longer owed")
	}
}

// Nor does it show that the broker took the addition.
func TestALinkThroughAnAddedAddressDoesNotSettleTheAddition(t *testing.T) {
	s, m, ring := bareHub(t)
	give(s, newFarEnd)
	s.hubLinkCameUp([]string{newFarEnd})
	if _, _, due := m.hubs.claim(time.Now(), false); !due {
		t.Error("an addition no reload was answered for is no longer owed")
	}
	got := messages(ring, events.KindBusHubAddressUsed)
	if len(got) != 1 || strings.Contains(got[0], "given to the broker") {
		t.Errorf("bus.hub-address.used = %q, want one that does not say the broker was given it", got)
	}
}

// An address added and then taken off before the broker answered was never used.
func TestARemovedAddressIsNotReportedAsUsed(t *testing.T) {
	s, m, ring := bareHub(t)
	give(s, newFarEnd)
	m.Reloader = reloaderFunc(func() (bool, error) { return false, ErrReloadRefused })
	s.settle(false)
	m.hubs.record(nil, []string{newFarEnd}, time.Now())
	m.Reloader = reloaderFunc(func() (bool, error) { return true, nil })
	s.settle(false)
	if _, _, due := m.hubs.claim(time.Now(), false); due {
		t.Fatal("the answered reload did not settle the removal")
	}
	if got := messages(ring, events.KindBusHubAddressUsed); len(got) != 0 {
		t.Errorf("bus.hub-address.used = %q for an address taken off", got)
	}
}

// An addition owed from before waits when the link is up again by the time the
// reload would be asked, and goes once the link is down.
func TestAnOwedAdditionIsNotReloadedOnAStaleDownReading(t *testing.T) {
	r := newHubRig(t)
	f := r.forward(t)
	s, m, _ := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
		s.hubLookup = noAddresses
		swap := &swapReloader{}
		swap.set(s.ReloadRead)
		s.mgr.Reloader = swap
	})
	waitFor(t, loadedBrokerWait, "the link through the configured address", leafIs(s, "up"))
	var calls atomic.Int32
	swapIn(m, func() (bool, error) { calls.Add(1); return s.ReloadRead() })
	m.hubs.record([]string{"::1"}, nil, time.Now())
	m.hubs.setGiven([]string{"::1"})
	// What a round that found the link down does last, with the link up since.
	s.settle(false)
	if n := calls.Load(); n != 0 {
		t.Errorf("%d reloads with the link up for an addition, want none", n)
	}
	f.cut()
	waitFor(t, loadedBrokerWait, "the owed addition once the link is down", func() bool { return calls.Load() > 0 })
	time.Sleep(2 * time.Second)
	if n := calls.Load(); n != 1 {
		t.Errorf("%d reloads, want one", n)
	}
}

// An address that fell out because eight are kept still leaves the list when it
// is 30 days old.
func TestADisplacedGivenAddressLeavesWhenItIsTooOld(t *testing.T) {
	h := openHubStore(t.TempDir(), "made-up-key")
	start := time.Now()
	h.record([]string{oldFarEnd}, nil, start)
	h.setGiven([]string{oldFarEnd})
	newer := []string{"198.51.100.1", "198.51.100.2", "198.51.100.3", "198.51.100.4", "198.51.100.5", "198.51.100.6", "198.51.100.7", "198.51.100.8"}
	h.record(newer, nil, start.Add(time.Hour))
	if slices.Contains(h.hosts(start.Add(time.Hour)), oldFarEnd) {
		t.Fatal("the address was not displaced")
	}
	h.record(newer, nil, start.Add(29*24*time.Hour))
	if old, _, _ := h.dropFarEnds([]string{oldFarEnd}, nil); len(old) != 0 {
		t.Errorf("taken off at 29 days: %q", old)
	}
	h.record(newer, nil, start.Add(31*24*time.Hour))
	if old, _, _ := h.dropFarEnds([]string{oldFarEnd}, nil); !slices.Equal(old, []string{oldFarEnd}) {
		t.Errorf("taken off at 31 days: %q, want the displaced address", old)
	}
}

// A start settles what was owed only when the broker it started read a conf
// rendered for it.
func TestAStartSettlesNothingWhenItsRenderFailed(t *testing.T) {
	for name, fails := range map[string]bool{"render fails": true, "render works": false} {
		t.Run(name, func(t *testing.T) {
			r := newHubRig(t)
			r.writeBook(t, []hubAddr{{Host: "::1", LastProven: time.Now()}}, []string{"::1"})
			var calls atomic.Int32
			broken := &switchTeams{}
			broken.broken.Store(fails)
			r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
				s.hubLookup = noAddresses
				s.mgr.Reloader = reloaderFunc(func() (bool, error) { calls.Add(1); return true, nil })
				s.mgr.teams = broken
			})
			broken.broken.Store(false)
			if fails {
				waitFor(t, loadedBrokerWait, "the reload still owed after a start whose render failed", func() bool { return calls.Load() > 0 })
			}
			// Several readings of the leaf, each a chance to ask.
			time.Sleep(1500 * time.Millisecond)
			want := int32(0)
			if fails {
				want = 1
			}
			if n := calls.Load(); n != want {
				t.Errorf("%d reloads after the start, want %d", n, want)
			}
		})
	}
}

// A file that names no key proves nothing, also with no key set.
func TestAnEmptyKeyInTheFileProvesNothing(t *testing.T) {
	r := newHubRig(t)
	r.approved = ""
	r.writeBook(t, []hubAddr{{Host: "::1", LastProven: time.Now()}}, []string{"::1"})
	m, err := NewManager(r.dir, "t1", r.bus(t, loopbackListen(t), ""), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Render(); err != nil {
		t.Fatal(err)
	}
	if got := r.conf(t); strings.Contains(got, r.newAddr()) {
		t.Errorf("an address proven under no key is in the conf:\n%s", got)
	}
	if n := m.hubs.count(); n != 1 {
		t.Errorf("%d reloads owed, want one", n)
	}
}

// An address too old to use does not stay in the file or in bus status after a
// start.
func TestAStartDropsWhatIsTooOld(t *testing.T) {
	dir := t.TempDir()
	body, err := json.Marshal(hubBook{Key: "made-up-key", Addrs: []hubAddr{{Host: oldFarEnd, LastProven: time.Now().Add(-31 * 24 * time.Hour)}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, hubAddrsName)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	h := openHubStore(dir, "made-up-key")
	if lines := h.lines(); len(lines) != 0 {
		t.Errorf("bus status still lists it: %q", lines)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), oldFarEnd) {
		t.Errorf("the file still holds it: %s", saved)
	}
}
