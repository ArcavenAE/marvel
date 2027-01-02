package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/arcavenae/marvel/internal/events"
)

const takenOffText = "taken off the list at once, also with the link up, which drops the link for a moment"

func (r *hubRig) writeBook(t *testing.T, addrs []hubAddr, given []string) {
	t.Helper()
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(hubBook{Key: r.approved, Addrs: addrs, Given: given})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// serveChangingHostKey is serveHostKey with a key the test can replace.
func (r *hubRig) serveChangingHostKey(t *testing.T) func(ssh.Signer) {
	t.Helper()
	var current atomic.Pointer[ssh.Signer]
	current.Store(&r.signer)
	l := r.listenSSH(t)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				cfg := &ssh.ServerConfig{NoClientAuth: false, PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
					return nil, errors.New("no")
				}}
				cfg.AddHostKey(*current.Load())
				_, _, _, _ = ssh.NewServerConn(c, cfg)
				_ = c.Close()
			}(c)
		}
	}()
	return func(s ssh.Signer) { current.Store(&s) }
}

// roundNow makes the round that runs with the link up due at once.
func roundNow(s *Supervisor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hubCollected = time.Time{}
}

// throughGiven is a daemon whose only path to the hub is an address marvel
// gave the broker, with the link up through it.
func throughGiven(t *testing.T, opts ...func(*Supervisor)) (*hubRig, func(ssh.Signer), *Supervisor, *Manager, *events.Ring) {
	t.Helper()
	r := newHubRig(t)
	swapKey := r.serveChangingHostKey(t)
	r.writeBook(t, []hubAddr{{Host: "::1", LastProven: time.Now()}}, []string{"::1"})
	s, m, ring := r.daemon(t, loopbackListen(t), r.approved, opts...)
	waitFor(t, loadedBrokerWait, "the link through the given address", leafIs(s, "up"))
	return r, swapKey, s, m, ring
}

// givenBesideAWorkingLink is a daemon whose link is up through the configured
// address, with ::1 then written into the list.
func givenBesideAWorkingLink(t *testing.T, serve bool) (*hubRig, func(ssh.Signer), *Supervisor, *events.Ring) {
	t.Helper()
	r := newHubRig(t)
	var swapKey func(ssh.Signer)
	if serve {
		swapKey = r.serveChangingHostKey(t)
	}
	r.forward(t)
	s, m, ring := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
		s.hubLookup = noAddresses
	})
	waitFor(t, loadedBrokerWait, "the link through the configured address", leafIs(s, "up"))
	m.hubs.record([]string{"::1"}, nil, time.Now())
	m.hubs.setGiven([]string{"::1"})
	if _, err := m.Render(); err != nil {
		t.Fatal(err)
	}
	return r, swapKey, s, ring
}

// An address saved as given is not given to a new broker when it is too old or
// no longer remembered.
func TestASavedGivenAddressIsRenderedOnlyWhileRemembered(t *testing.T) {
	for name, addrs := range map[string][]hubAddr{
		"too old":        {{Host: "::1", LastProven: time.Now().Add(-31 * 24 * time.Hour)}},
		"not remembered": nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := newHubRig(t)
			r.writeBook(t, addrs, []string{"::1"})
			r.daemon(t, loopbackListen(t), r.approved)
			if c := r.conf(t); strings.Contains(c, r.newAddr()) {
				t.Errorf("the saved address is in the conf:\n%s", c)
			}
		})
	}
}

// An address the broker holds that shows another key is taken off at once,
// also with the link up through it, and the link through it ends.
func TestAnotherKeyTakesTheAddressOffWithTheLinkUpThroughIt(t *testing.T) {
	r, swapKey, s, m, ring := throughGiven(t)
	// Two more given addresses: one shows the approved key, one never answers.
	const shows, silent = "127.0.0.1", "127.0.0.2"
	l, err := net.Listen("tcp", shows+":"+strconv.Itoa(r.sshPort))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		return nil, errors.New("no")
	}}
	cfg.AddHostKey(r.signer)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _, _, _ = ssh.NewServerConn(c, cfg); _ = c.Close() }()
		}
	}()
	markStarted(net.JoinHostPort(shows, strconv.Itoa(r.sshPort)))
	markStarted(net.JoinHostPort(silent, strconv.Itoa(r.sshPort)))
	m.hubs.record([]string{shows, silent}, nil, time.Now())
	m.hubs.setGiven([]string{"::1", shows, silent})
	swapKey(newSigner(t))
	roundNow(s)
	waitFor(t, 15*time.Second, "the address to leave the conf", func() bool { return !strings.Contains(r.conf(t), r.newAddr()) })
	waitFor(t, 15*time.Second, "the link through it to end", leafIs(s, "down"))
	got := messages(ring, events.KindBusHubAddressWrongKey)
	if len(got) == 0 || !strings.Contains(got[0], takenOffText) {
		t.Errorf("bus.hub-address.wrong-key = %q, want it to say %q", got, takenOffText)
	}
	if given := m.hubs.given(); !slices.Equal(given, []string{shows, silent}) {
		t.Errorf("given = %q, want the other two to stay", given)
	}
	if c := r.conf(t); !strings.Contains(c, "nats-leaf://"+silent+":") {
		t.Errorf("the address that does not answer left the conf:\n%s", c)
	}
}

// The given addresses are probed in a round with the link up, also when the
// link does not run through them and no name resolves to them.
func TestAnotherKeyTakesOffAnAddressTheLinkDoesNotRunThrough(t *testing.T) {
	r, swapKey, s, ring := givenBesideAWorkingLink(t, true)
	swapKey(newSigner(t))
	roundNow(s)
	waitFor(t, 15*time.Second, "the address to leave the conf", func() bool { return !strings.Contains(r.conf(t), r.newAddr()) })
	if n := len(messages(ring, events.KindBusHubAddressWrongKey)); n == 0 {
		t.Error("no bus.hub-address.wrong-key event")
	}
	// A reload of the list reconnects the link; it comes back and stays.
	time.Sleep(2 * time.Second)
	if !leafIs(s, "up")() {
		t.Error("the working link did not stay up")
	}
}

// A removal the broker has not taken is asked again until it is.
func TestARemovalTheBrokerDidNotTakeIsTriedAgain(t *testing.T) {
	for name, first := range map[string]func() (bool, error){
		"the reload fails":         func() (bool, error) { return false, errors.New("no signal") },
		"the reload is refused":    func() (bool, error) { return false, ErrReloadRefused },
		"the reload has no answer": func() (bool, error) { return false, nil },
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			r, swapKey, s, m, ring := throughGiven(t, func(s *Supervisor) {
				swap := &swapReloader{}
				swap.set(s.ReloadRead)
				s.mgr.Reloader = swap
			})
			swapIn(m, func() (bool, error) {
				if calls.Add(1) <= 2 {
					return first()
				}
				return s.ReloadRead()
			})
			swapKey(newSigner(t))
			roundNow(s)
			waitFor(t, 15*time.Second, "the address to leave the conf", func() bool { return !strings.Contains(r.conf(t), r.newAddr()) })
			waitFor(t, 15*time.Second, "the link through it to end", leafIs(s, "down"))
			if n := calls.Load(); n != 3 {
				t.Errorf("%d reloads, want two not taken and one more", n)
			}
			if n := len(messages(ring, events.KindBusHubAddressNotTaken)); n != 1 {
				t.Errorf("bus.hub-address.not-taken fired %d times for one owed reload, want 1", n)
			}
		})
	}
}

// When the address file cannot be written the removal goes ahead in memory,
// and the warning says the file was not written.
func TestARemovalIsMadeWhenTheAddressFileCannotBeWritten(t *testing.T) {
	var mu sync.Mutex
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logged.Write(p) }))
	t.Cleanup(func() { log.SetOutput(prev) })

	r, swapKey, s, _, _ := throughGiven(t)
	// A directory where the temporary file goes makes every write fail.
	if err := os.MkdirAll(filepath.Join(r.dir, hubAddrsName+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	swapKey(newSigner(t))
	roundNow(s)
	waitFor(t, 15*time.Second, "the address to leave the conf", func() bool { return !strings.Contains(r.conf(t), r.newAddr()) })
	waitFor(t, 15*time.Second, "the link through it to end", leafIs(s, "down"))
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(logged.String(), "was not written") {
		t.Errorf("no warning says the file was not written:\n%s", logged.String())
	}
}

// An address that only got too old leaves the list in a round with the link up,
// and the broker is asked to take that in the same round.
func TestAnOldGivenAddressLeavesTheListAtOnce(t *testing.T) {
	r, _, s, ring := givenBesideAWorkingLink(t, false)
	before := len(messages(ring, events.KindBusReloaded))
	s.mgr.hubs.mu.Lock()
	for i := range s.mgr.hubs.book.Addrs {
		s.mgr.hubs.book.Addrs[i].LastProven = time.Now().Add(-31 * 24 * time.Hour)
	}
	s.mgr.hubs.mu.Unlock()
	roundDone(t, s)
	if given := s.mgr.hubs.given(); len(given) != 0 {
		t.Errorf("given = %q at 31 days, want none", given)
	}
	if c := r.conf(t); strings.Contains(c, r.newAddr()) {
		t.Errorf("a 31 day old address is still in the conf:\n%s", c)
	}
	waitFor(t, 15*time.Second, "the reload with the link up", func() bool { return len(messages(ring, events.KindBusReloaded)) > before })
	time.Sleep(2 * time.Second)
	if n := len(messages(ring, events.KindBusReloaded)) - before; n != 1 {
		t.Errorf("%d reloads, want one", n)
	}
	if statusHolds(s, removalNotTaken)() {
		t.Errorf("status still says %q after an answered reload", removalNotTaken)
	}
}

// An address the person configured is reported and never taken off.
func TestAConfiguredAddressWithAnotherKeyStays(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, newSigner(t))
	r.configured = r.newAddr()
	s, _, ring := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the link to come up", leafIs(s, "up"))
	waitFor(t, loadedBrokerWait, "the wrong key to be reported", func() bool { return len(messages(ring, events.KindBusHubAddressWrongKey)) > 0 })
	time.Sleep(time.Second)
	if c := r.conf(t); !strings.Contains(c, r.newAddr()) {
		t.Errorf("the configured address left the conf:\n%s", c)
	}
}

// An address marvel never remembered is not reported as dropped.
func TestAnAddressNeverRememberedIsNotReportedDropped(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, newSigner(t))
	r.forward(t)
	s, _, ring := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the link to come up", leafIs(s, "up"))
	waitFor(t, loadedBrokerWait, "the wrong key to be reported", func() bool { return len(messages(ring, events.KindBusHubAddressWrongKey)) > 0 })
	for _, m := range messages(ring, events.KindBusHubAddressWrongKey) {
		if strings.Contains(m, "dropped") || strings.Contains(m, "taken off") {
			t.Errorf("%q says marvel removed an address it never held", m)
		}
	}
}

// The added addresses carry the configured one's user and password.
func TestAnAddedAddressKeepsTheUserAndPassword(t *testing.T) {
	got := hubURLsWith([]string{"nats-leaf://seat:made-up@hub.invalid:7442"}, []string{"::1"})
	want := "nats-leaf://seat:made-up@[::1]:7442"
	if !slices.Contains(got, want) {
		t.Errorf("hub addresses = %q, want %q among them", got, want)
	}
}

// A saved file under another key, or a damaged one, is set aside, but what the
// broker was given stays owed, and so does a flag saved as owed: an adopted
// broker is asked for a reload until it takes one.
func TestAFileSetAsideLeavesTheReloadOwedToAnAdoptedBroker(t *testing.T) {
	for _, kind := range []string{"another key", "damaged", "saved as owed", "clean"} {
		t.Run(kind, func(t *testing.T) {
			r := newHubRig(t)
			r.serveHostKey(t, r.signer)
			listen := loopbackListen(t)
			s1, _, _ := r.daemon(t, listen, r.approved)
			pid := s1.Status().PID
			s1.Stop(true)
			t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })

			approved := r.approved
			if kind == "clean" {
				saved := fmt.Sprintf(`{"key":%q,"addrs":[],"given":[]}`, approved)
				if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), []byte(saved), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if kind == "saved as owed" {
				saved := fmt.Sprintf(`{"key":%q,"addrs":[],"given":[],"owed":true}`, approved)
				if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), []byte(saved), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if kind == "another key" {
				// The file is left under the first key; the config names another.
				r.writeBook(t, []hubAddr{{Host: "::1", LastProven: time.Now()}}, []string{"::1"})
				approved = ssh.FingerprintSHA256(newSigner(t).PublicKey())
			} else if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), []byte(`{"given":[`), 0o600); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(r.dir, "t1", r.bus(t, listen, approved), &teams{}, func() bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Regenerate(); err != nil {
				t.Fatal(err)
			}
			s2, _ := successor(t, s1, m, func() []string { return []string{LeafSeedEnv + "=" + string(r.seed)} })
			s2.leafPoll, s2.hubRetry = 200*time.Millisecond, 200*time.Millisecond
			s2.hubLookup = noAddresses
			var calls atomic.Int32
			m.Reloader = reloaderFunc(func() (bool, error) {
				if calls.Add(1) == 1 {
					return false, errors.New("no signal")
				}
				return s2.ReloadRead()
			})
			if err := s2.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !s2.Status().Adopted {
				t.Fatal("the second daemon did not adopt the broker")
			}
			if c := r.conf(t); strings.Contains(c, r.newAddr()) {
				t.Errorf("an address from the file that was set aside is in the conf:\n%s", c)
			}
			if kind == "clean" {
				time.Sleep(2 * time.Second)
				if n := calls.Load(); n != 0 {
					t.Errorf("%d reloads after a clean file, want none", n)
				}
				return
			}
			waitFor(t, 15*time.Second, "the owed reload to be asked until taken", func() bool { return calls.Load() >= 2 })
			time.Sleep(2 * time.Second)
			if n := calls.Load(); n != 2 {
				t.Errorf("%d reloads, want the failed one and one more", n)
			}
		})
	}
}

// roundDone makes a round with the link up run and waits until it has ended.
func roundDone(t *testing.T, s *Supervisor) {
	t.Helper()
	roundNow(s)
	waitFor(t, 15*time.Second, "the round to end", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.hubCollected.IsZero() && !s.hubBusy
	})
}

func warnings(r *events.Ring, holding string) []string {
	var out []string
	for _, e := range r.Snapshot(events.Filter{}, 0) {
		if e.Severity == events.SeverityWarning && strings.Contains(e.Message, holding) {
			out = append(out, e.Message)
		}
	}
	return out
}

// A given address the link runs through that shows no key is warned about once,
// and is taken off as soon as it is too old, with the link still up.
func TestAGivenFarEndThatShowsNoKeyIsWarnedAndRemovedWhenOld(t *testing.T) {
	r := newHubRig(t)
	r.writeBook(t, []hubAddr{{Host: "::1", LastProven: time.Now()}}, []string{"::1"})
	s, _, ring := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the link through the given address", leafIs(s, "up"))
	for range 5 {
		roundDone(t, s)
	}
	if got := warnings(ring, "not proven"); len(got) != 1 || !strings.Contains(got[0], "::1") {
		t.Errorf("warnings that the far end is not proven = %q, want one naming it", got)
	}
	if c := r.conf(t); !strings.Contains(c, r.newAddr()) {
		t.Errorf("the address left the conf before it was old:\n%s", c)
	}
	s.mgr.hubs.mu.Lock()
	for i := range s.mgr.hubs.book.Addrs {
		s.mgr.hubs.book.Addrs[i].LastProven = time.Now().Add(-31 * 24 * time.Hour)
	}
	s.mgr.hubs.mu.Unlock()
	roundNow(s)
	waitFor(t, 15*time.Second, "the old address to leave the conf", func() bool { return !strings.Contains(r.conf(t), r.newAddr()) })
	waitFor(t, 15*time.Second, "the link through it to end", leafIs(s, "down"))
}

// An addition the broker has not taken waits for a link that is down: asking
// for it with the link up would drop a good link.
func TestAnOwedAdditionWaitsForADownLink(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	f := r.forward(t)
	s, m, _ := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
		swap := &swapReloader{}
		swap.set(s.ReloadRead)
		s.mgr.Reloader = swap
	})
	waitFor(t, loadedBrokerWait, "the link through the configured address", leafIs(s, "up"))
	waitFor(t, loadedBrokerWait, "the other address to be remembered", func() bool { return len(r.remembered(t).Addrs) == 1 })
	var calls atomic.Int32
	swapIn(m, func() (bool, error) { calls.Add(1); return false, nil })
	f.cut()
	waitFor(t, loadedBrokerWait, "the reload", func() bool { return calls.Load() > 0 })
	swapIn(m, func() (bool, error) { calls.Add(1); return true, nil })
	// Bring the configured address back before the next try.
	s.mu.Lock()
	s.hubRetry = 3 * time.Second
	s.mu.Unlock()
	r.forward(t)
	waitFor(t, loadedBrokerWait, "the link to return", leafIs(s, "up"))
	n := calls.Load()
	time.Sleep(5 * time.Second)
	if got := calls.Load(); got != n {
		t.Errorf("%d more reloads with the link up for an addition", got-n)
	}
}

// Two reloads never run at once: each reads its answer from the broker's log.
func TestReloadsRunOneAtATime(t *testing.T) {
	r := newHubRig(t)
	_, m, _ := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) {
		swap := &swapReloader{}
		swap.set(s.ReloadRead)
		s.mgr.Reloader = swap
	})
	var running, most atomic.Int32
	swapIn(m, func() (bool, error) {
		n := running.Add(1)
		for {
			seen := most.Load()
			if n <= seen || most.CompareAndSwap(seen, n) {
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
		running.Add(-1)
		return true, nil
	})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := m.reloadRendered(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := most.Load(); n != 1 {
		t.Errorf("%d reloads ran at once, want 1", n)
	}
}

// A stop waits for a reload already asked for, and asks for none after it.
func TestAStopWaitsForTheOwedReloadAndStartsNoOther(t *testing.T) {
	var calls, done atomic.Int32
	release := make(chan struct{})
	r, swapKey, s, m, _ := throughGiven(t, func(s *Supervisor) {
		swap := &swapReloader{}
		swap.set(s.ReloadRead)
		s.mgr.Reloader = swap
	})
	swapIn(m, func() (bool, error) {
		calls.Add(1)
		<-release
		done.Add(1)
		return false, nil
	})
	swapKey(newSigner(t))
	roundNow(s)
	waitFor(t, 15*time.Second, "the reload to be asked", func() bool { return calls.Load() == 1 })
	if c := r.conf(t); strings.Contains(c, r.newAddr()) {
		t.Errorf("the address is still in the conf:\n%s", c)
	}
	stopped := make(chan struct{})
	go func() { s.Stop(false); close(stopped) }()
	select {
	case <-stopped:
		t.Error("the stop did not wait for the reload in flight")
	case <-time.After(time.Second):
	}
	close(release)
	<-stopped
	time.Sleep(time.Second)
	if calls.Load() != 1 || done.Load() != 1 {
		t.Errorf("%d reloads asked and %d ended, want one of each", calls.Load(), done.Load())
	}
}

func noAddresses(context.Context, string) ([]string, error) { return nil, nil }

// Where a configured URL, by number or by name, still leads to an address that
// shows another key, only marvel's own entry comes off, and the event and the
// status say that a person has to look.
func TestAnotherKeyOnAnAddressAConfiguredURLStillLeadsTo(t *testing.T) {
	for name, byName := range map[string]bool{"by number": false, "by name": true} {
		t.Run(name, func(t *testing.T) {
			r := newHubRig(t)
			r.serveHostKey(t, newSigner(t))
			if byName {
				r.configured = "nats-leaf://hub.invalid:7442"
			} else {
				r.configured = r.newAddr()
			}
			r.writeBook(t, []hubAddr{{Host: "::1", LastProven: time.Now()}}, []string{"::1"})
			_, m, ring := r.daemon(t, loopbackListen(t), r.approved)
			const said = "a configured URL still leads to an address that shows another key"
			waitFor(t, loadedBrokerWait, "the event to say a configured URL still leads there", func() bool {
				return slices.ContainsFunc(messages(ring, events.KindBusHubAddressWrongKey), func(s string) bool { return strings.Contains(s, said) })
			})
			if lines := strings.Join(m.hubs.lines(), "\n"); !strings.Contains(lines, wrongAtConfigured) {
				t.Errorf("status lines do not say %q:\n%s", wrongAtConfigured, lines)
			}
			if got := m.hubs.given(); len(got) != 0 {
				t.Errorf("given = %q, want marvel's own entry gone", got)
			}
		})
	}
}

// A configured address marvel had remembered and never given, once it shows
// another key, is forgotten, stays configured, and needs a person to look.
func TestAnotherKeyOnARememberedConfiguredAddressSaysBoth(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, newSigner(t))
	r.configured = r.newAddr()
	r.writeBook(t, []hubAddr{{Host: "::1", LastProven: time.Now()}}, nil)
	_, _, ring := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the wrong key to be reported", func() bool { return len(messages(ring, events.KindBusHubAddressWrongKey)) > 0 })
	got := messages(ring, events.KindBusHubAddressWrongKey)[0]
	for _, want := range []string{"forgotten", "configured by hand and stays, so a person has to look"} {
		if !strings.Contains(got, want) {
			t.Errorf("bus.hub-address.wrong-key = %q, want it to say %q", got, want)
		}
	}
}
