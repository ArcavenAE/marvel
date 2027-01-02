package bus

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/requiretool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"golang.org/x/crypto/ssh"
)

// The hub here is one nats-server whose leaf port listens on ::1. The name the
// cluster is configured with is a forwarder on 127.0.0.1 at the same port, so
// closing it is the name going away while the hub stays reachable at ::1. The
// hub's SSH host key is served by a small server on ::1.
type hubRig struct {
	leafPort, sshPort int
	configured        string
	approved          string
	signer            ssh.Signer
	seed              []byte
	dir, runDir       string
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The hub advertises only the configured address. A broker learns what its hub
// advertises and would otherwise return to ::1 by itself, with no reload.
func newHubRig(t *testing.T) *hubRig {
	t.Helper()
	ns := requiretool.Path(t, "nats-server")
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := kp.PublicKey()
	seed, _ := kp.Seed()
	ports := freePorts(t, 3)
	r := &hubRig{leafPort: ports[0], sshPort: ports[1], signer: newSigner(t), seed: seed}
	r.configured = "nats-leaf://127.0.0.1:" + strconv.Itoa(r.leafPort)
	r.approved = ssh.FingerprintSHA256(r.signer.PublicKey())
	root := t.TempDir()
	r.dir, r.runDir = filepath.Join(root, "state", "nats"), root
	markStarted(net.JoinHostPort("::1", strconv.Itoa(r.sshPort)))
	conf := filepath.Join(t.TempDir(), "hub.conf")
	if err := os.WriteFile(conf, []byte(fmt.Sprintf("listen: \"127.0.0.1:%d\"\nleafnodes { listen: \"[::1]:%d\", advertise: \"127.0.0.1:%d\" }\nauthorization { users: [ { nkey: %s } ] }\n", ports[2], r.leafPort, r.leafPort, pub)), 0o600); err != nil {
		t.Fatal(err)
	}
	startNats(t, ns, conf, nil)
	return r
}

// forwarder carries the configured address to the hub until cut.
type forwarder struct {
	mu    sync.Mutex
	l     net.Listener
	conns []net.Conn
}

func (r *hubRig) forward(t *testing.T) *forwarder {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(r.leafPort))
	if err != nil {
		t.Fatal(err)
	}
	f := &forwarder{l: l}
	t.Cleanup(f.cut)
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", "[::1]:"+strconv.Itoa(r.leafPort))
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
	return f
}

func (f *forwarder) cut() {
	_ = f.l.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		_ = c.Close()
	}
}

// serveHostKey answers SSH on ::1 with signer's host key.
func (r *hubRig) serveHostKey(t *testing.T, signer ssh.Signer) {
	t.Helper()
	l := r.listenSSH(t)
	cfg := &ssh.ServerConfig{NoClientAuth: false, PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		return nil, fmt.Errorf("no")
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

func (r *hubRig) listenSSH(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "[::1]:"+strconv.Itoa(r.sshPort))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func (r *hubRig) bus(t *testing.T, listen, hostKey string) config.ResolvedBus {
	t.Helper()
	return config.ResolvedBus{
		Managed: true, Listen: listen, URL: "nats://" + listen, StoreDir: r.dir,
		HubURL: r.configured, HubURLs: []string{r.configured},
		HubHostKey: hostKey, HubHostKeyPort: r.sshPort,
	}
}

// daemon is one daemon life over the rig's state directory, started.
func (r *hubRig) daemon(t *testing.T, listen, hostKey string, opts ...func(*Supervisor)) (*Supervisor, *Manager, *events.Ring) {
	t.Helper()
	m, err := NewManager(r.dir, "t1", r.bus(t, listen, hostKey), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Regenerate(); err != nil {
		t.Fatal(err)
	}
	ring := events.NewRing(256)
	s, err := NewSupervisor(m, filepath.Join(r.runDir, "run"), filepath.Join(r.runDir, "log"), ring)
	if err != nil {
		t.Fatal(err)
	}
	s.backoff = func(int) time.Duration { return 200 * time.Millisecond }
	s.dialTimeout = loadedBrokerWait
	s.leafPoll, s.hubRetry = 200*time.Millisecond, 200*time.Millisecond
	s.Env = func() []string { return []string{LeafSeedEnv + "=" + string(r.seed)} }
	s.hubLookup = func(context.Context, string) ([]string, error) { return []string{"::1"}, nil }
	s.AfterReady = func() error {
		_, err := Provision(context.Background(), m.URL(), m.Admin().Name, m.Admin().Password)
		return err
	}
	m.Reloader = s
	attach(t, s, newProcTable(t))
	for _, opt := range opts {
		opt(s)
	}
	t.Cleanup(func() { s.Stop(false) })
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, m, ring
}

func loopbackListen(t *testing.T) string {
	t.Helper()
	return "127.0.0.1:" + strconv.Itoa(freePort(t))
}

// newAddr is what the conf holds once the daemon has given ::1 to the broker.
func (r *hubRig) newAddr() string { return "nats-leaf://[::1]:" + strconv.Itoa(r.leafPort) }

func (r *hubRig) conf(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, ConfName))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (r *hubRig) remember(t *testing.T, proven time.Time) {
	t.Helper()
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(hubBook{Key: r.approved, Addrs: []hubAddr{{Host: "::1", LastProven: proven}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *hubRig) remembered(t *testing.T) hubBook {
	t.Helper()
	var book hubBook
	b, err := os.ReadFile(filepath.Join(r.dir, hubAddrsName))
	if err != nil {
		return book
	}
	if err := json.Unmarshal(b, &book); err != nil {
		t.Fatalf("%s: %v", hubAddrsName, err)
	}
	return book
}

func leafIs(s *Supervisor, want string) func() bool {
	return func() bool { return s.Status().Leaf == want }
}

func messages(r *events.Ring, kind events.Kind) []string {
	var out []string
	for _, e := range r.Snapshot(events.Filter{}, 0) {
		if e.Kind == kind {
			out = append(out, e.Message)
		}
	}
	return out
}

// The finish line: with the configured name taken away the link comes back by
// itself, on the same broker, with a local client still connected.
func TestTheHubLinkReturnsByItselfWhenItsNameGoes(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	f := r.forward(t)
	listen := loopbackListen(t)
	s, m, ring := r.daemon(t, listen, r.approved)
	waitFor(t, loadedBrokerWait, "the link through the configured address", leafIs(s, "up"))
	waitFor(t, loadedBrokerWait, "the other address to be remembered", func() bool { return len(r.remembered(t).Addrs) == 1 })
	if strings.Contains(r.conf(t), r.newAddr()) {
		t.Fatalf("the list was changed with the link up:\n%s", r.conf(t))
	}
	var drops atomic.Int32
	nc, err := nats.Connect("nats://"+listen, nats.UserInfo(m.Admin().Name, m.Admin().Password),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { drops.Add(1) }))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	pid := s.Status().PID

	f.cut()
	waitFor(t, loadedBrokerWait, "the new address in the conf", func() bool { return strings.Contains(r.conf(t), r.newAddr()) })
	waitFor(t, loadedBrokerWait, "the link to return", leafIs(s, "up"))
	if !strings.Contains(r.conf(t), r.configured) {
		t.Errorf("the configured address left the list:\n%s", r.conf(t))
	}
	if got := s.Status().PID; got != pid {
		t.Errorf("broker pid %d, was %d", got, pid)
	}
	if err := nc.FlushTimeout(loadedBrokerWait); err != nil || drops.Load() != 0 {
		t.Errorf("the local client: %v, dropped %d times", err, drops.Load())
	}
	used := messages(ring, events.KindBusHubAddressUsed)
	if len(used) != 1 || !strings.Contains(used[0], "::1") {
		t.Errorf("bus.hub-address.used = %q, want one event naming the address", used)
	}
	if fi, err := os.Stat(filepath.Join(r.dir, hubAddrsName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%s: %v %v, want mode 0600", hubAddrsName, fi, err)
	}
}

// A computer that shows another key, or no key, was not approved by anyone:
// its address is never written into the broker's conf.
func TestAnUnapprovedComputerIsNeverGivenToTheBroker(t *testing.T) {
	for _, kind := range []string{"another key", "nothing listens"} {
		t.Run(kind, func(t *testing.T) {
			r := newHubRig(t)
			other := newSigner(t)
			if kind == "another key" {
				r.serveHostKey(t, other)
			}
			r.remember(t, time.Now())
			s, _, ring := r.daemon(t, loopbackListen(t), r.approved)
			waitFor(t, loadedBrokerWait, "the link to read down", leafIs(s, "down"))
			if kind == "another key" {
				waitFor(t, loadedBrokerWait, "the wrong key to be reported", func() bool { return len(messages(ring, events.KindBusHubAddressWrongKey)) > 0 })
				got := messages(ring, events.KindBusHubAddressWrongKey)[0]
				for _, want := range []string{"::1", r.approved, ssh.FingerprintSHA256(other.PublicKey())} {
					if !strings.Contains(got, want) {
						t.Errorf("the warning %q does not hold %q", got, want)
					}
				}
				waitFor(t, loadedBrokerWait, "the address to be dropped", func() bool { return len(r.remembered(t).Addrs) == 0 })
			}
			time.Sleep(3 * time.Second)
			if strings.Contains(r.conf(t), "[::1]") {
				t.Errorf("an unapproved address is in the conf:\n%s", r.conf(t))
			}
			if n := len(messages(ring, events.KindBusHubAddressUsed)); n != 0 {
				t.Errorf("bus.hub-address.used fired %d times", n)
			}
		})
	}
}

// A daemon that starts while cut off recovers from what it remembered, and the
// next daemon renders the same list, so nothing drops the link it finds up.
func TestADaemonStartedWhileCutOffRecovers(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	r.remember(t, time.Now().Add(-24*time.Hour))
	listen := loopbackListen(t)
	s, _, _ := r.daemon(t, listen, r.approved)
	waitFor(t, loadedBrokerWait, "the link to come up", leafIs(s, "up"))
	// bus status shows each remembered address and when it was proven.
	waitFor(t, loadedBrokerWait, "the address in bus status", func() bool {
		for _, line := range s.Status().HubStatus {
			if strings.Contains(line, "::1") && strings.Contains(line, "proven "+time.Now().UTC().Format("2006-01-02")) {
				return true
			}
		}
		return false
	})
	want := r.conf(t)
	again, err := NewManager(r.dir, "t1", r.bus(t, listen, r.approved), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Render(); err != nil {
		t.Fatal(err)
	}
	if got := r.conf(t); got != want || !strings.Contains(got, r.newAddr()) {
		t.Errorf("the next daemon rendered\n%s\nwant\n%s", got, want)
	}
}

// An address last proven more than 30 days ago is not used.
func TestAnOldRememberedAddressIsNotUsed(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	r.remember(t, time.Now().Add(-31*24*time.Hour))
	s, _, _ := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the link to read down", leafIs(s, "down"))
	time.Sleep(3 * time.Second)
	if strings.Contains(r.conf(t), "[::1]") {
		t.Errorf("a 31 day old address is in the conf:\n%s", r.conf(t))
	}
}

// With hub.host_key unset the conf is byte for byte what it was, whatever a
// file in the state directory says, and no file is written.
func TestWithoutAHostKeyNothingChanges(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	listen := loopbackListen(t)
	s, m, ring := r.daemon(t, listen, "")
	waitFor(t, loadedBrokerWait, "the link to read down", leafIs(s, "down"))
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(filepath.Join(r.dir, hubAddrsName)); !os.IsNotExist(err) {
		t.Errorf("%s exists with no host key: %v", hubAddrsName, err)
	}
	want := r.conf(t)
	// Both renders come from the same code, so also check what it holds: the
	// configured address and no other.
	if n := strings.Count(want, "nats-leaf://"); n != 1 || !strings.Contains(want, r.configured) {
		t.Errorf("%d hub addresses with no host key, want the configured one:\n%s", n, want)
	}
	if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), []byte(`{"addrs":[],"given":["::1"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := NewManager(r.dir, m.Domain(), r.bus(t, listen, ""), &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Render(); err != nil {
		t.Fatal(err)
	}
	if got := r.conf(t); got != want || strings.Contains(got, "[::1]") {
		t.Errorf("conf =\n%s\nwant\n%s", got, want)
	}
	if n := len(messages(ring, events.KindBusHubAddressUsed)); n != 0 {
		t.Errorf("bus.hub-address.used fired %d times", n)
	}
}

// A damaged or cut-off file is read as empty, with a warning, and the daemon
// starts.
func TestADamagedAddressFileIsReadAsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"cut off":        `{"addrs":[{"host":"::1","last_`,
		"not json":       "\x00\x01",
		"not an address": `{"addrs":[],"given":["x\"] } ] } jetstream {"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newHubRig(t)
			if err := os.MkdirAll(r.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var logged bytes.Buffer
			prev := log.Writer()
			log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logged.Write(p) }))
			t.Cleanup(func() { log.SetOutput(prev) })
			r.daemon(t, loopbackListen(t), r.approved)
			if c := r.conf(t); strings.Contains(c, "jetstream {\"") || strings.Contains(c, "[::1]") {
				t.Errorf("the file reached the conf:\n%s", c)
			}
			mu.Lock()
			defer mu.Unlock()
			if !strings.Contains(logged.String(), hubAddrsName) {
				t.Errorf("no warning names %s", hubAddrsName)
			}
		})
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The list is changed only while the link is down: a change drops a link.
func TestTheListIsLeftAloneWhileTheLinkIsUp(t *testing.T) {
	r := newHubRig(t)
	r.serveHostKey(t, r.signer)
	r.forward(t)
	r.remember(t, time.Now())
	s, _, ring := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the link to come up", leafIs(s, "up"))
	want := r.conf(t)
	time.Sleep(3 * time.Second)
	if got := r.conf(t); got != want {
		t.Errorf("the conf changed with the link up:\n%s", got)
	}
	if n := len(messages(ring, events.KindBusHubAddressUsed)); n != 0 {
		t.Errorf("bus.hub-address.used fired %d times", n)
	}
}

// A probe that hangs does not hold up the supervisor's loop: the link is still
// read while it hangs.
func TestAHungProbeDoesNotHoldTheLoop(t *testing.T) {
	r := newHubRig(t)
	l := r.listenSSH(t)
	var dialled atomic.Int32
	go func() {
		var held []net.Conn
		for {
			c, err := l.Accept()
			if err != nil {
				for _, c := range held {
					_ = c.Close()
				}
				return
			}
			held = append(held, c)
			dialled.Add(1)
		}
	}()
	r.remember(t, time.Now())
	s, _, _ := r.daemon(t, loopbackListen(t), r.approved)
	waitFor(t, loadedBrokerWait, "the probe to start", func() bool { return dialled.Load() > 0 })
	r.forward(t)
	// The probe gives up after 10s; the link is read well before that.
	waitFor(t, 8*time.Second, "the link to read up while the probe hangs", leafIs(s, "up"))
}
