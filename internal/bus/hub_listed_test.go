package bus

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/requiretool"
	"github.com/nats-io/nkeys"
	"golang.org/x/crypto/ssh"
)

const listedOnly = "ignore_discovered_servers: true"

// With hub.host_key set the rendered leaf remote keeps to the listed hub
// addresses. Without it the option is not written.
func TestTheLeafRemoteKeepsToTheListWhenAHostKeyIsSet(t *testing.T) {
	for name, set := range map[string]bool{"key set": true, "key unset": false} {
		t.Run(name, func(t *testing.T) {
			r := newHubRig(t)
			key := ""
			if set {
				key = r.approved
			}
			m, err := NewManager(r.dir, "t1", r.bus(t, loopbackListen(t), key), &teams{}, func() bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Render(); err != nil {
				t.Fatal(err)
			}
			if got := r.conf(t); strings.Contains(got, listedOnly) != set {
				t.Errorf("%q in the conf = %v, want %v:\n%s", listedOnly, !set, set, got)
			}
		})
	}
}

// advertisingRig is newHubRig with a hub that advertises a second address,
// which is carried to it and counts what arrives.
func advertisingRig(t *testing.T) (*hubRig, *forwarder, func() int32) {
	t.Helper()
	ns := requiretool.Path(t, "nats-server")
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := kp.PublicKey()
	seed, _ := kp.Seed()
	ports := freePorts(t, 4)
	r := &hubRig{leafPort: ports[0], sshPort: ports[1], signer: newSigner(t), seed: seed}
	advertised := ports[3]
	r.configured = "nats-leaf://127.0.0.1:" + strconv.Itoa(r.leafPort)
	r.approved = ssh.FingerprintSHA256(r.signer.PublicKey())
	root := t.TempDir()
	r.dir, r.runDir = filepath.Join(root, "state", "nats"), root
	markStarted(net.JoinHostPort("::1", strconv.Itoa(r.sshPort)))
	conf := filepath.Join(t.TempDir(), "hub.conf")
	if err := os.WriteFile(conf, []byte(fmt.Sprintf("listen: \"127.0.0.1:%d\"\nleafnodes { listen: \"[::1]:%d\", advertise: \"127.0.0.1:%d\" }\nauthorization { users: [ { nkey: %s } ] }\n", ports[2], r.leafPort, advertised, pub)), 0o600); err != nil {
		t.Fatal(err)
	}
	startNats(t, ns, conf, nil)
	f := r.forward(t)
	_, arrived := forwardTo(t, advertised, r.leafPort)
	return r, f, arrived.Load
}

// After a reload and the loss of the configured address, the broker does not go
// to an address that is not in the list.
func TestTheBrokerStaysWithTheListedHubAddresses(t *testing.T) {
	r, f, arrived := advertisingRig(t)
	s, m, _ := r.daemon(t, loopbackListen(t), r.approved, func(s *Supervisor) { s.hubLookup = noAddresses })
	waitFor(t, loadedBrokerWait, "the link through the configured address", leafIs(s, "up"))
	if _, err := m.reloadRendered(); err != nil {
		t.Fatal(err)
	}
	f.cut()
	// A broker that keeps an advertised address is there about a second after
	// the cut.
	time.Sleep(5 * time.Second)
	if n := arrived(); n != 0 {
		t.Errorf("%d connections to an address that is not in the list", n)
	}
	if got := s.Status().Leaf; got != "down" {
		t.Errorf("leaf = %s with no listed address reachable, want down", got)
	}
}

// adoptedBy is a second daemon, under the host key given, that takes over the
// broker s1 leaves running.
func (r *hubRig) adoptedBy(t *testing.T, s1 *Supervisor, listen, key string, opts ...func(*Supervisor)) (*Supervisor, *Manager) {
	t.Helper()
	pid := s1.Status().PID
	s1.Stop(true)
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	m, err := NewManager(r.dir, "t1", r.bus(t, listen, key), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Regenerate(); err != nil {
		t.Fatal(err)
	}
	s2, _ := successor(t, s1, m, func() []string { return []string{LeafSeedEnv + "=" + string(r.seed)} })
	s2.leafPoll, s2.hubRetry = 200*time.Millisecond, 200*time.Millisecond
	s2.hubLookup = noAddresses
	m.Reloader = s2
	for _, opt := range opts {
		opt(s2)
	}
	if err := s2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !s2.Status().Adopted {
		t.Fatal("the second daemon did not adopt the broker")
	}
	waitFor(t, loadedBrokerWait, "the adopted broker to be ready", s2.Ready)
	return s2, m
}

func answered(t *testing.T, m *Manager, after string) {
	t.Helper()
	if taken, err := m.reloadRendered(); err != nil || !taken {
		t.Errorf("the reload %s: taken %v, %v; want it taken", after, taken, err)
	}
}

// A broker started before the key was set, with the same list, takes a reload.
func TestAnAdoptedBrokerTakesAReloadOnceTheKeyIsSet(t *testing.T) {
	r := newHubRig(t)
	listen := loopbackListen(t)
	s1, _, _ := r.daemon(t, listen, "")
	_, m := r.adoptedBy(t, s1, listen, r.approved)
	answered(t, m, "with the same list")
}

// An addition the broker never took, then removed again, leaves the broker with
// the list it had: the reload is taken, and the option arrives with the next
// change of the list.
func TestAReloadIsTakenAfterAnAdditionThatNeverReachedTheBroker(t *testing.T) {
	r := newHubRig(t)
	listen := loopbackListen(t)
	s1, _, _ := r.daemon(t, listen, "")
	_, m := r.adoptedBy(t, s1, listen, r.approved)
	m.hubs.record([]string{"::1"}, nil, time.Now())
	m.hubs.setGiven([]string{"::1"})
	if _, err := m.Render(); err != nil {
		t.Fatal(err)
	}
	m.hubs.record(nil, []string{"::1"}, time.Now())
	answered(t, m, "after the addition was taken back")
	m.hubs.record([]string{"::1"}, nil, time.Now())
	m.hubs.setGiven([]string{"::1"})
	answered(t, m, "with a changed list")
	if got := r.conf(t); !strings.Contains(got, listedOnly) {
		t.Errorf("a changed list does not carry %q:\n%s", listedOnly, got)
	}
}

// A broker that has the option keeps it while its list stays the same, also
// after the key is removed from the config.
func TestAReloadIsTakenAfterTheKeyIsRemoved(t *testing.T) {
	r := newHubRig(t)
	listen := loopbackListen(t)
	s1, _, _ := r.daemon(t, listen, r.approved)
	_, m := r.adoptedBy(t, s1, listen, "")
	answered(t, m, "with the key removed")
	if got := r.conf(t); !strings.Contains(got, listedOnly) {
		t.Errorf("the conf dropped %q with the list unchanged:\n%s", listedOnly, got)
	}
}

// After a reload with no answer read, the broker may hold either list, and a
// list equal to one of them is rendered as that one was.
func TestAListSentWithNoAnswerReadKeepsItsOption(t *testing.T) {
	m, r := bareListed(t)
	taken := true
	m.Reloader = reloaderFunc(func() (bool, error) { return taken, nil })
	m.hubs.record([]string{"::1"}, nil, time.Now())
	m.hubs.setGiven([]string{"::1"})
	answered(t, m, "that adds an address")
	if got := r.conf(t); !strings.Contains(got, listedOnly) {
		t.Fatalf("the first list does not carry %q:\n%s", listedOnly, got)
	}
	m.hubs.record(nil, []string{"::1"}, time.Now())
	key := m.bus.HubHostKey
	taken, m.bus.HubHostKey = false, ""
	if _, err := m.reloadRendered(); err != nil {
		t.Fatal(err)
	}
	m.bus.HubHostKey = key
	if _, err := m.reloadRendered(); err != nil {
		t.Fatal(err)
	}
	if got := r.conf(t); strings.Contains(got, listedOnly) {
		t.Errorf("the list just sent without %q is sent again with it:\n%s", listedOnly, got)
	}
}

// bareListed is a manager with a host key and no broker.
func bareListed(t *testing.T) (*Manager, *hubRig) {
	t.Helper()
	r := newHubRig(t)
	m, err := NewManager(r.dir, "t1", r.bus(t, loopbackListen(t), r.approved), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Render(); err != nil {
		t.Fatal(err)
	}
	return m, r
}

// A broker started anew holds nothing, so its conf is the wanted one, whatever
// the conf on disk had.
func TestABrokerStartedAnewGetsTheOption(t *testing.T) {
	r := newHubRig(t)
	listen := loopbackListen(t)
	s1, _, _ := r.daemon(t, listen, "")
	s1.Stop(false)
	r.daemon(t, listen, r.approved)
	if got := r.conf(t); !strings.Contains(got, listedOnly) {
		t.Errorf("a new broker's conf does not carry %q:\n%s", listedOnly, got)
	}
}

// When the file cannot be written as an address is removed, the next start does
// not read the address back, and owes the reload.
func TestAnUnsavedRemovalIsNotUndoneByARestart(t *testing.T) {
	const gone = "192.0.2.1"
	for name, given := range map[string]bool{"given to the broker": true, "only remembered": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			h := openHubStore(dir, "made-up-key")
			h.record([]string{gone}, nil, time.Now())
			if given {
				h.setGiven([]string{gone})
				h.settled(h.count())
			}
			// A directory where the temporary file goes makes every save fail.
			if err := os.Mkdir(filepath.Join(dir, hubAddrsName+".tmp"), 0o700); err != nil {
				t.Fatal(err)
			}
			h.record(nil, []string{gone}, time.Now())
			again := openHubStore(dir, "made-up-key")
			if slices.Contains(again.hosts(time.Now()), gone) || slices.Contains(again.given(), gone) {
				t.Errorf("the removed address is back after a restart: remembered %q, given %q", again.hosts(time.Now()), again.given())
			}
			if n := again.count(); n != 1 {
				t.Errorf("%d reloads owed after the restart, want one", n)
			}
		})
	}
}

// A failed save in a round that removed nothing leaves the file as it was.
func TestAFailedSaveWithNothingRemovedKeepsTheFile(t *testing.T) {
	const kept = "192.0.2.1"
	dir := t.TempDir()
	h := openHubStore(dir, "made-up-key")
	h.record([]string{kept}, nil, time.Now())
	if err := os.Mkdir(filepath.Join(dir, hubAddrsName+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.record([]string{kept}, nil, time.Now())
	if got := openHubStore(dir, "made-up-key").hosts(time.Now()); !slices.Contains(got, kept) {
		t.Errorf("remembered = %q after a failed save, want %q kept", got, kept)
	}
}

// forwardTo carries 127.0.0.1:from to [::1]:to, counting connections, until cut.
func forwardTo(t *testing.T, from, to int) (cut func(), accepted *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(from))
	if err != nil {
		t.Fatal(err)
	}
	f := &forwarder{l: l}
	accepted = &atomic.Int32{}
	t.Cleanup(f.cut)
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			out, err := net.Dial("tcp", "[::1]:"+strconv.Itoa(to))
			if err != nil {
				_ = in.Close()
				continue
			}
			f.mu.Lock()
			f.conns = append(f.conns, in, out)
			f.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); _ = out.Close() }()
			go func() { _, _ = io.Copy(in, out); _ = in.Close() }()
		}
	}()
	return f.cut, accepted
}
