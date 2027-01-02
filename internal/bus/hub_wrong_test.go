package bus

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/arcavenae/marvel/internal/events"
)

const (
	wrongAtConfigured = "a configured URL leads to it and it shows another key"
	removalNotTaken   = "the broker has not taken a removal yet"
)

func statusHolds(s *Supervisor, want string) func() bool {
	return func() bool { return strings.Contains(strings.Join(s.Status().HubStatus, "\n"), want) }
}

// A daemon that starts with the link down still says which configured address
// shows another key, and gives none of it to the broker.
func TestADownRoundSaysWhichConfiguredAddressShowsAnotherKey(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, newSigner(t))
	r.configured = "nats-leaf://hub.invalid:" + strconv.Itoa(r.leafPort)
	s, m, _ := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the link to read down", leafIs(s, "down"))
	waitFor(t, 15*time.Second, "the status line for the configured address", statusHolds(s, wrongAtConfigured))
	if given := m.hubs.given(); len(given) != 0 {
		t.Errorf("given = %q, want nothing given", given)
	}
	if c := r.conf(t); strings.Contains(c, r.newAddr()) {
		t.Errorf("an address with another key is in the conf:\n%s", c)
	}
}

// The line for a configured address stays while nothing shows otherwise, and
// goes when the name leads elsewhere.
func TestTheLineForAConfiguredAddressFollowsTheName(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, newSigner(t))
	r.configured = "nats-leaf://hub.invalid:" + strconv.Itoa(r.leafPort)
	// Nothing listens for SSH there, and it refuses at once.
	const elsewhere = "127.0.0.1"
	markStarted(net.JoinHostPort(elsewhere, strconv.Itoa(r.sshPort)))
	var lookups atomic.Int32
	var moved, failing atomic.Bool
	s, _, _ := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
		s.hubLookup = func(context.Context, string) ([]string, error) {
			lookups.Add(1)
			switch {
			case failing.Load():
				return nil, errors.New("no answer")
			case moved.Load():
				return []string{elsewhere}, nil
			}
			return []string{"::1"}, nil
		}
	})
	waitFor(t, 15*time.Second, "the status line for the configured address", statusHolds(s, wrongAtConfigured))
	failing.Store(true)
	n := lookups.Load()
	waitFor(t, 15*time.Second, "two rounds with a failed lookup", func() bool { return lookups.Load() > n+1 })
	if !statusHolds(s, wrongAtConfigured)() {
		t.Error("a failed lookup dropped the line")
	}
	moved.Store(true)
	failing.Store(false)
	waitFor(t, 15*time.Second, "the line to go once the name leads elsewhere", func() bool { return !statusHolds(s, wrongAtConfigured)() })
}

// The same wrong key is warned about once; a different one is warned about
// again.
func TestAWrongKeyIsWarnedWhenItStartsAndWhenItChanges(t *testing.T) {
	r := newHubRig(t)
	swapKey := r.serveChangingHostKey(t)
	first, second := newSigner(t), newSigner(t)
	swapKey(first)
	r.configured = r.newAddr()
	s, _, ring := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the link to come up", leafIs(s, "up"))
	for range 3 {
		roundDone(t, s)
	}
	if got := messages(ring, events.KindBusHubAddressWrongKey); len(got) != 1 {
		t.Errorf("%d warnings for one wrong key, want one: %q", len(got), got)
	}
	swapKey(second)
	roundDone(t, s)
	got := messages(ring, events.KindBusHubAddressWrongKey)
	if len(got) == 0 || !strings.Contains(got[len(got)-1], ssh.FingerprintSHA256(second.PublicKey())) {
		t.Errorf("warnings = %q, want the last to name the new key", got)
	}
}

// While the broker has not taken a removal, status says so, and no event says
// marvel never gave the address it gave.
func TestARemovalNotTakenIsSaidSo(t *testing.T) {
	_, swapKey, s, m, ring := throughGiven(t, func(s *Supervisor) {
		swap := &swapReloader{}
		swap.set(s.ReloadRead)
		s.mgr.Reloader = swap
	})
	swapIn(m, func() (bool, error) { return false, ErrReloadRefused })
	swapKey(newSigner(t))
	roundDone(t, s)
	roundDone(t, s)
	if !statusHolds(s, removalNotTaken)() {
		t.Errorf("status does not say %q: %q", removalNotTaken, s.Status().HubStatus)
	}
	for _, got := range messages(ring, events.KindBusHubAddressWrongKey) {
		if strings.Contains(got, "not in the list marvel writes") {
			t.Errorf("%q speaks of the address as one marvel did not give", got)
		}
	}
	swapIn(m, s.ReloadRead)
	waitFor(t, loadedBrokerWait, "the line to go once the removal is taken", func() bool { return !statusHolds(s, removalNotTaken)() })
}

// The configured names are looked up once in a round, however many addresses
// show another key.
func TestAConfiguredNameIsLookedUpOnceARound(t *testing.T) {
	r := newHubRig(t)
	other := newSigner(t)
	r.serveHostKey(t, other)
	serveHostKeyAt(t, "127.0.0.1:"+strconv.Itoa(r.sshPort), other)
	r.configured = "nats-leaf://hub.invalid:7442"
	m, err := NewManager(r.dir, "t1", r.bus(t, loopbackListen(t), r.approved), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	var lookups atomic.Int32
	s := &Supervisor{mgr: m, ring: events.NewRing(16), now: time.Now}
	s.hubLookup = func(context.Context, string) ([]string, error) {
		lookups.Add(1)
		return []string{"192.0.2.1"}, nil
	}
	hosts := []string{"::1", "127.0.0.1"}
	s.probeAndRecord(hosts)
	if got := messages(s.ring, events.KindBusHubAddressWrongKey); len(got) != len(hosts) {
		t.Fatalf("warnings = %q, want one for each of %q", got, slices.Clone(hosts))
	}
	if n := lookups.Load(); n != 1 {
		t.Errorf("%d lookups of one configured name in a round, want one", n)
	}
}

// serveHostKeyAt answers SSH at addr with signer's host key.
func serveHostKeyAt(t *testing.T, addr string, signer ssh.Signer) {
	t.Helper()
	markStarted(addr)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		return nil, errors.New("no")
	}}
	cfg.AddHostKey(signer)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _, _, _ = ssh.NewServerConn(c, cfg); _ = c.Close() }()
		}
	}()
}

// An address marvel once gave and took off is not later said never to have been
// given, also after a round that did not probe it.
func TestAWarningNeverDeniesAnAddressMarvelGave(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, newSigner(t))
	m, err := NewManager(r.dir, "t1", r.bus(t, loopbackListen(t), r.approved), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	ring := events.NewRing(16)
	s := &Supervisor{mgr: m, ring: ring, now: time.Now, hubLookup: noAddresses}
	give(s, "::1")
	m.hubs.settled(m.hubs.count())
	s.probeAndRecord([]string{"::1"})
	s.probeAndRecord(nil)
	s.probeAndRecord([]string{"::1"})
	got := messages(ring, events.KindBusHubAddressWrongKey)
	if len(got) != 2 {
		t.Fatalf("warnings = %q, want the removal and the later one", got)
	}
	if !strings.Contains(got[1], "it is not in the list marvel writes") {
		t.Errorf("%q does not say that the address is off the list", got[1])
	}
}
