package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/events"
)

// The reload an adopted broker answers at start is what it then holds: the URL
// and the key change with the broker kept, then the key is removed.
func TestTheReloadOfAnAdoptedBrokerIsRecorded(t *testing.T) {
	r := newHubRig(t)
	listen := loopbackListen(t)
	s1, _, _ := r.daemon(t, listen, "")
	r.configured = strings.Replace(r.configured, "127.0.0.1", "localhost", 1)
	s2, _ := r.adoptedBy(t, s1, listen, r.approved)
	_, m := r.adoptedBy(t, s2, listen, "")
	answered(t, m, "with the key removed")
}

// A render between the start of a broker and the end of its readiness does not
// change what marvel takes the broker to hold.
func TestARenderWhileABrokerStartsKeepsTheRecord(t *testing.T) {
	// renderWhileReady renders once from the readiness step, when armed.
	renderWhileReady := func(armed *atomic.Bool) func(*Supervisor) {
		return func(s *Supervisor) {
			provision := s.AfterReady
			s.AfterReady = func() error {
				if armed.CompareAndSwap(true, false) {
					if _, err := s.mgr.Render(); err != nil {
						return err
					}
				}
				if provision == nil {
					return nil
				}
				return provision()
			}
		}
	}
	t.Run("a new daemon", func(t *testing.T) {
		r := newHubRig(t)
		listen := loopbackListen(t)
		s1, _, _ := r.daemon(t, listen, "")
		s1.Stop(false)
		var armed atomic.Bool
		armed.Store(true)
		_, m, _ := r.daemon(t, listen, r.approved, renderWhileReady(&armed))
		answered(t, m, "after the start")
	})
	t.Run("a restart", func(t *testing.T) {
		r := newHubRig(t)
		listen := loopbackListen(t)
		s1, _, _ := r.daemon(t, listen, "")
		var armed atomic.Bool
		s2, m := r.adoptedBy(t, s1, listen, r.approved, renderWhileReady(&armed))
		old := s2.Status().PID
		armed.Store(true)
		if err := s2.Restart("test"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, loadedBrokerWait, "the new broker to be ready", func() bool {
			return s2.Status().PID != old && s2.Ready()
		})
		if armed.Load() {
			t.Fatal("no render ran while the broker started")
		}
		answered(t, m, "after the restart")
	})
}

// The one reload sent after an authorization miss is kept as sent.
func TestTheReloadAfterAnAuthorizationMissIsRecorded(t *testing.T) {
	r := newHubRig(t)
	s, m, _ := r.daemon(t, loopbackListen(t), r.approved)
	s.mu.Lock()
	s.checkStructureFn = func(context.Context) (Structure, error) { return Structure{}, nil }
	s.authReloaded = false
	s.mu.Unlock()
	s.checkStructure(context.Background())
	m.hubs.mu.Lock()
	defer m.hubs.mu.Unlock()
	if m.hubs.book.Sent == nil {
		t.Error("the reload is not recorded as sent")
	}
}

// A quiet retry stays quiet through the daemon's handle on the supervisor.
func TestAQuietRetryIsQuietThroughTheLifecycle(t *testing.T) {
	r := newHubRig(t)
	s, m, ring := r.daemon(t, loopbackListen(t), r.approved)
	m.Reloader = NewLifecycle(s)
	// A record that says the opposite of what the broker holds draws a
	// refusal, which is answered at once.
	m.hubs.mu.Lock()
	m.hubs.book.Took.Only = false
	m.hubs.mu.Unlock()
	refused := func() int {
		return len(ring.Snapshot(events.Filter{Kind: events.KindBusReloadRefused}, 0))
	}
	before := refused()
	if _, err := m.reloadHubList(true); !errors.Is(err, ErrReloadRefused) {
		t.Fatalf("reload error = %v, want a refusal", err)
	}
	if n := refused() - before; n != 0 {
		t.Errorf("a quiet retry raised %d events", n)
	}
}

// Proofs of addresses that are neither remembered nor given are let go.
func TestProofsOfForgottenAddressesAreDropped(t *testing.T) {
	h := openHubStore(t.TempDir(), "SHA256:test")
	now := time.Now()
	h.record([]string{"10.0.0.1"}, nil, now)
	h.setGiven([]string{"10.0.0.1"})
	for i := 2; i < 60; i++ {
		h.record([]string{fmt.Sprintf("10.0.0.%d", i)}, nil, now.Add(time.Duration(i)*time.Second))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := len(h.proven); n > hubAddrsMax+len(h.book.Given) {
		t.Errorf("%d proofs kept for %d remembered and %d given addresses", n, len(h.book.Addrs), len(h.book.Given))
	}
	if _, ok := h.proven["10.0.0.1"]; !ok {
		t.Error("the proof of a given address was dropped")
	}
}

// A broker about to start without a hub remote holds nothing, so what an
// earlier one was given is let go. A running one keeps it.
func TestAStartWithoutAHubRemoteClearsTheRecord(t *testing.T) {
	for name, running := range map[string]bool{"no broker": false, "a running broker": true} {
		t.Run(name, func(t *testing.T) {
			m, _ := bareListed(t)
			m.hubs.sent(hubRemote{List: "taken", Only: true}, true)
			m.hubs.sent(hubRemote{List: "sent", Only: true}, false)
			m.Broker = namedBroker{name: "t1", running: running}
			m.leafAttached.Store(false)
			if _, err := m.Render(); err != nil {
				t.Fatal(err)
			}
			m.hubs.mu.Lock()
			defer m.hubs.mu.Unlock()
			if kept := m.hubs.book.Took != nil && m.hubs.book.Sent != nil; kept != running {
				t.Errorf("record kept = %v, want %v", kept, running)
			}
		})
	}
}

// A render that fails leaves nothing that a later answered reload could record.
func TestAFailedRenderLeavesNothingToRecord(t *testing.T) {
	m, _ := bareListed(t)
	broken := &switchTeams{}
	broken.broken.Store(true)
	m.teams = broken
	if _, err := m.Render(); err == nil {
		t.Fatal("the render did not fail")
	}
	if m.rendered != (hubRemote{}) {
		t.Errorf("a failed render left %+v to be recorded", m.rendered)
	}
}
