package bus

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/childproof"
	"github.com/arcavenae/marvel/internal/events"
)

// A key approved on a running daemon heals the link from then on, with the
// same broker: nothing is restarted and nothing is read from the config again.
func TestAHubKeySetOnARunningDaemonHeals(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	f := r.forward(t)
	s, m, _ := r.daemon(t, loopbackListen(t), "")
	waitFor(t, loadedBrokerWait, "the link through the configured address", leafIs(s, "up"))
	pid := s.Status().PID
	if err := m.SetHubKey(r.approved); err != nil {
		t.Fatal(err)
	}
	if got := m.HubKey(); got != r.approved {
		t.Fatalf("HubKey() = %q, want %q", got, r.approved)
	}
	waitFor(t, loadedBrokerWait, "the address to be remembered", func() bool { return len(r.remembered(t).Addrs) == 1 })
	f.cut()
	waitFor(t, loadedBrokerWait, "the other address to reach the broker", func() bool { return strings.Contains(r.conf(t), r.newAddr()) })
	waitFor(t, loadedBrokerWait, "the link to return", leafIs(s, "up"))
	if got := s.Status().PID; got != pid {
		t.Errorf("broker pid %d became %d", pid, got)
	}
}

// What one approved key proved says nothing under another key, or under none:
// changing or clearing it drops every remembered address, from the file and
// from the broker's list.
func TestAChangedHubKeyForgetsWhatTheOldOneProved(t *testing.T) {
	for name, next := range map[string]func(*testing.T) string{
		"another key": func(t *testing.T) string {
			return "SHA256:" + strings.Repeat("A", 43)
		},
		"unset": func(*testing.T) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newHubRig(t)
			r.serveHostKey(t, r.signer)
			r.remember(t, time.Now())
			s, m, _ := r.daemon(t, loopbackListen(t), r.approved)
			waitFor(t, loadedBrokerWait, "the link to come up", leafIs(s, "up"))
			want := next(t)
			if err := m.SetHubKey(want); err != nil {
				t.Fatal(err)
			}
			if got := m.HubKey(); got != want {
				t.Errorf("HubKey() = %q, want %q", got, want)
			}
			// Longer than several rounds, so a late probe would show.
			time.Sleep(2 * time.Second)
			if book := r.remembered(t); len(book.Addrs) != 0 || len(book.Given) != 0 {
				t.Errorf("remembered after the change: %+v", book)
			}
			if strings.Contains(r.conf(t), "[::1]") {
				t.Errorf("an address the old key proved is still in the conf:\n%s", r.conf(t))
			}
		})
	}
}

// A daemon that adopts a running broker with a hub list, and cannot get the
// broker to take it at that moment, asks again while the link is down.
func TestAnAdoptedBrokerThatDidNotTakeTheHubListIsAskedAgain(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	listen := loopbackListen(t)
	first, _, _ := r.daemon(t, listen, "")
	waitFor(t, loadedBrokerWait, "the link to read down", leafIs(first, "down"))
	pid := first.Status().PID
	first.Stop(true)
	r.remember(t, time.Now())
	if err := writeHubBook(filepath.Join(r.dir, hubAddrsName), hubBook{Key: r.approved, Addrs: []hubAddr{{Host: "::1", LastProven: time.Now()}}, Given: []string{"::1"}}); err != nil {
		t.Fatal(err)
	}

	m, err := NewManager(r.dir, "t1", r.bus(t, listen, r.approved), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Regenerate(); err != nil {
		t.Fatal(err)
	}
	s, err := NewSupervisor(m, filepath.Join(r.runDir, "run"), filepath.Join(r.runDir, "log"), events.NewRing(256))
	if err != nil {
		t.Fatal(err)
	}
	s.leafPoll, s.hubRetry = 200*time.Millisecond, 200*time.Millisecond
	s.Env = func() []string { return []string{LeafSeedEnv + "=" + string(r.seed)} }
	s.hubLookup = func(context.Context, string) ([]string, error) { return []string{"::1"}, nil }
	m.Reloader = s
	pt := newProcTable(t)
	attach(t, s, pt)
	pt.register(pid)
	// The first reload, the one at adoption, cannot be sent.
	failed := false
	prober, err := childproof.NewForTest(pt.read, func(p int, sig syscall.Signal) error {
		if sig == syscall.SIGHUP && !failed {
			failed = true
			return errors.New("no signal")
		}
		return pt.kill(p, sig)
	})
	if err != nil {
		t.Fatal(err)
	}
	s.prober = prober
	t.Cleanup(func() { s.Stop(false) })
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.Status().PID; got != pid || !failed {
		t.Fatalf("pid %d (was %d), failed reload %v: not the adopt case", got, pid, failed)
	}
	waitFor(t, loadedBrokerWait, "the broker to take the list and the link to come up", leafIs(s, "up"))
}

// noPathLines are the bus status lines that say there is no path.
func noPathLines(s *Supervisor) []string {
	var out []string
	for _, line := range s.Status().HubStatus {
		if strings.HasPrefix(line, "no path to the hub") {
			out = append(out, line)
		}
	}
	return out
}

// With the link down and no known address answering, marvel says so once,
// keeps it in bus status while it lasts, and says once when it ends.
func TestNoPathToTheHubIsSaidAtTheStartAndTheEnd(t *testing.T) {
	r := newHubRig(t)
	r.remember(t, time.Now())
	s, _, ring := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the no path event", func() bool { return len(messages(ring, events.KindBusHubNoPath)) > 0 })
	// Several more rounds.
	time.Sleep(2 * time.Second)
	if got := messages(ring, events.KindBusHubNoPath); len(got) != 1 {
		t.Errorf("bus.hub-path.none = %q, want one", got)
	}
	got := strings.Join(noPathLines(s), "\n")
	for _, want := range []string{"::1", "refused", "same network", "keeps trying"} {
		if !strings.Contains(got, want) {
			t.Errorf("bus status %q does not hold %q", got, want)
		}
	}
	if strings.Contains(got, "VPN") {
		t.Errorf("no route here uses a tunnel, but bus status says %q", got)
	}
	if n := len(messages(ring, events.KindBusHubPathBack)); n != 0 {
		t.Errorf("bus.hub-path.found fired %d times with no path", n)
	}
	r.forward(t)
	waitFor(t, loadedBrokerWait, "the link to come up", leafIs(s, "up"))
	waitFor(t, loadedBrokerWait, "the end to be said", func() bool { return len(messages(ring, events.KindBusHubPathBack)) > 0 })
	time.Sleep(time.Second)
	if got := messages(ring, events.KindBusHubPathBack); len(got) != 1 {
		t.Errorf("bus.hub-path.found = %q, want one", got)
	}
	if got := noPathLines(s); len(got) != 0 {
		t.Errorf("bus status still says %q with the link up", got)
	}
}

// A VPN is named only when the route to an address uses a tunnel.
func TestNoPathNamesATunnelTheRouteUses(t *testing.T) {
	r := newHubRig(t)
	r.remember(t, time.Now())
	s, _, _ := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
		s.hubTunnel = func(string) string { return "utun4" }
	})
	waitFor(t, loadedBrokerWait, "the no path line", func() bool { return len(noPathLines(s)) > 0 })
	got := strings.Join(noPathLines(s), "\n")
	for _, want := range []string{"VPN tunnel utun4", "local network traffic"} {
		if !strings.Contains(got, want) {
			t.Errorf("bus status %q does not hold %q", got, want)
		}
	}
}
