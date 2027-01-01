package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	njs "github.com/nats-io/nats.go/jetstream"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/register"
	"github.com/arcavenae/marvel/internal/testport"
)

const (
	brokerSeatSubject = "agent.regws.squad.squad-plain-g1-0.inbox"
	brokerRoleSubject = "agent.regws.squad.role.plain.inbox"
	brokerDurable     = "mcp_squad-plain-g1-0_01000000000000000000000011"
	brokerPresenceKey = "presence.squad.squad-plain-g1-0.01000000000000000000000011"
)

// mailBroker is the admin's view of the daemon's scratch broker.
type mailBroker struct {
	t  *testing.T
	js njs.JetStream
}

func newMailBroker(t *testing.T, d *Daemon) *mailBroker {
	t.Helper()
	admin := d.bus.Admin()
	nc, err := nats.Connect(d.bus.URL(), nats.UserInfo(admin.Name, admin.Password))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := njs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	return &mailBroker{t: t, js: js}
}

func (b *mailBroker) publish(subject string) {
	b.t.Helper()
	if _, err := b.js.Publish(context.Background(), subject, []byte("m")); err != nil {
		b.t.Fatal(err)
	}
}

func (b *mailBroker) durable() njs.Consumer {
	b.t.Helper()
	c, err := b.js.CreateOrUpdateConsumer(context.Background(), "AGENT_INBOX", njs.ConsumerConfig{
		Durable: brokerDurable, AckPolicy: njs.AckExplicitPolicy,
		FilterSubjects: []string{brokerSeatSubject, brokerRoleSubject},
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return c
}

func (b *mailBroker) presence(put bool) {
	b.t.Helper()
	kv, err := b.js.KeyValue(context.Background(), "AGENT_STATE")
	if err != nil {
		b.t.Fatal(err)
	}
	if put {
		_, err = kv.Put(context.Background(), brokerPresenceKey, []byte("{}"))
	} else {
		err = kv.Delete(context.Background(), brokerPresenceKey)
	}
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *mailBroker) ackOne(c njs.Consumer) {
	b.t.Helper()
	batch, err := c.Fetch(1, njs.FetchMaxWait(2*time.Second))
	if err != nil {
		b.t.Fatal(err)
	}
	for m := range batch.Messages() {
		if err := m.DoubleAck(context.Background()); err != nil {
			b.t.Fatal(err)
		}
	}
}

// mailBrokerDaemon is a handler daemon with a managed scratch bus, the register
// fixture and the real dial path, as only the admin identity uses it.
func mailBrokerDaemon(t *testing.T) (*Daemon, *api.Session, *[]string) {
	t.Helper()
	d := newHandlerDaemon(t)
	seats := registerFixture(t, d)
	startTestLeafBroker(t, d, "", false)
	old := watcherModeFn
	watcherModeFn = func() string { return WatcherModeReport }
	t.Cleanup(func() { watcherModeFn = old })
	var users []string
	d.openJS = func(ctx context.Context, url, user, password string) (bus.JetStream, func(), error) {
		users = append(users, user)
		return bus.OpenJetStream(ctx, url, user, password)
	}
	if !d.buildWatcher() {
		t.Fatal("the watcher was not built over a managed bus")
	}
	return d, plainSeat(seats), &users
}

func ageSeconds(t *testing.T, d *Daemon, s *api.Session) (int, register.Row) {
	t.Helper()
	d.watch.Pass(context.Background())
	row := d.registerRowFor(*s)
	got := cellText(row.MailOldestAge, time.Now())
	var n int
	if _, err := fmt.Sscanf(got, "%d", &n); err != nil {
		t.Fatalf("mail.oldest_age = %q (source %q), want whole seconds", got, row.MailOldestAge.Source)
	}
	return n, row
}

// Test 11: the loopback broker, step by step, as the admin identity only.
func TestTheWatcherReadsAScratchBrokerAsTheAdminOnly(t *testing.T) {
	d, seat, users := mailBrokerDaemon(t)
	b := newMailBroker(t, d)
	c := b.durable()
	b.presence(true)
	b.publish(brokerSeatSubject)
	time.Sleep(1200 * time.Millisecond)
	b.publish(brokerSeatSubject)
	time.Sleep(1200 * time.Millisecond)

	first, _ := ageSeconds(t, d, seat)
	if first < 2 {
		t.Fatalf("first pass age %d s, want a positive age of at least 2 s", first)
	}
	time.Sleep(1200 * time.Millisecond)
	later, _ := ageSeconds(t, d, seat)
	if later <= first {
		t.Errorf("later pass age %d s, want more than %d s", later, first)
	}

	b.ackOne(c)
	afterAck, _ := ageSeconds(t, d, seat)
	if afterAck >= later {
		t.Errorf("after the first ack the age is %d s, want the second message's, below %d s", afterAck, later)
	}

	b.presence(false)
	_, row := ageSeconds(t, d, seat)
	if got := cellText(row.MailSource, time.Now()); !strings.Contains(got, "local: no live durable") {
		t.Errorf("with the presence key gone mail.source = %q, want local: no live durable", got)
	}

	// Another seat keeps a durable, so the broker stamps its answers and the
	// reading runs on the broker's clock, as on a fleet cluster.
	if _, err := b.js.CreateOrUpdateConsumer(context.Background(), "AGENT_INBOX", njs.ConsumerConfig{
		Durable: "mcp_other-seat_01000000000000000000000099", AckPolicy: njs.AckExplicitPolicy, FilterSubject: "agent.regws.squad.other-seat.inbox",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.watchStream(t).DeleteConsumer(context.Background(), brokerDurable); err != nil {
		t.Fatal(err)
	}
	whole, row := ageSeconds(t, d, seat)
	if got := cellText(row.MailSource, time.Now()); got != "seatmail; local: no durable" {
		t.Errorf("with no durable mail.source = %q, want %q", got, "seatmail; local: no durable")
	}
	if whole < later {
		t.Errorf("with no durable the age is %d s, want the oldest retained message's, at least %d s", whole, later)
	}

	admin := d.bus.Admin().Name
	for _, u := range *users {
		if u != admin {
			t.Errorf("dialed as %q, want only the admin identity %q", u, admin)
		}
	}
	if len(*users) == 0 {
		t.Error("no dial recorded: the watcher did not read the broker")
	}
}

// watchStream is the inbox stream, for the test's own housekeeping.
func (d *Daemon) watchStream(t *testing.T) njs.Stream {
	t.Helper()
	b := newMailBroker(t, d)
	st, err := b.js.Stream(context.Background(), "AGENT_INBOX")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Test 7a: a failed dial gives every seat "-" with mail-unknown and no value
// from before the failure in between; a later redial succeeds and readings
// return.
func TestAFailedDialReadsUnknownAndALaterRedialRecovers(t *testing.T) {
	d, seat, _ := mailBrokerDaemon(t)
	b := newMailBroker(t, d)
	b.durable()
	b.presence(true)
	b.publish(brokerSeatSubject)
	time.Sleep(1200 * time.Millisecond)

	if n, _ := ageSeconds(t, d, seat); n < 1 {
		t.Fatalf("setup: age %d s before the failure", n)
	}
	real := d.openJS
	fail := true
	d.openJS = func(ctx context.Context, url, user, password string) (bus.JetStream, func(), error) {
		if fail {
			return nil, nil, errors.New("planted dial failure")
		}
		return real(ctx, url, user, password)
	}
	// Close the long-lived connection so the next pass must redial.
	d.dropWatcherConn()
	d.watch.Pass(context.Background())
	row := d.registerRowFor(*seat)
	if got := cellText(row.MailOldestAge, time.Now()); got != "- "+register.ReasonMailUnknown {
		t.Errorf("after a failed dial mail.oldest_age = %q source %q, want - with mail-unknown", got, row.MailOldestAge.Source)
	}
	fail = false
	// A pass is a minute apart; within the redial window a failed dial stands.
	time.Sleep(redialWindow + 100*time.Millisecond)
	if n, _ := ageSeconds(t, d, seat); n < 1 {
		t.Errorf("after the redial succeeded the age is %d s, want a reading", n)
	}
}

// scratchHub starts a loopback hub: JetStream in domain global, a leafnode
// listener, and the monitoring port.
func scratchHub(t *testing.T) (leafURL, monitor string) {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not on PATH")
	}
	// One server, three ports, none derived from another: taken together.
	ports, err := testport.Take(testport.Loopback, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	client, leaf, mon := ports[0], ports[1], ports[2]
	conf := filepath.Join(t.TempDir(), "hub.conf")
	body := fmt.Sprintf("host: 127.0.0.1\nport: %d\nhttp: 127.0.0.1:%d\njetstream {\n  store_dir: %q\n  domain: global\n}\nleafnodes {\n  host: 127.0.0.1\n  port: %d\n}\n", client, mon, t.TempDir(), leaf)
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-c", conf)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	monitor = fmt.Sprintf("http://127.0.0.1:%d", mon)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := hubGet(monitor + "/healthz"); err == nil {
			return fmt.Sprintf("nats-leaf://127.0.0.1:%d", leaf), monitor
		}
	}
	t.Fatal("the scratch hub did not come up")
	return "", ""
}

func hubGet(url string) (map[string]any, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Test 10a: with Global: nil the wiring never dials the hub. On a scratch hub
// and leaf pair, the hub's client connection count and its JetStream API
// request count stay where they were across three passes, with a supervisor
// seat present.
func TestThreePassesNeverDialTheHubOrAskItsGlobalAPI(t *testing.T) {
	leafURL, monitor := scratchHub(t)
	d := newHandlerDaemon(t)
	registerFixture(t, d)
	team := &api.Team{Name: "ops", Workspace: "regws", Roles: []api.Role{{Name: "supervisor", Replicas: 1}}}
	if err := d.store.CreateTeam(team); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateSession(&api.Session{Name: "ops-supervisor-g1-0", Workspace: "regws", Team: "ops", Role: "supervisor", Generation: 1, State: api.SessionRunning}); err != nil {
		t.Fatal(err)
	}
	startTestLeafBroker(t, d, leafURL, true)
	old := watcherModeFn
	watcherModeFn = func() string { return WatcherModeReport }
	t.Cleanup(func() { watcherModeFn = old })
	if !d.buildWatcher() {
		t.Fatal("the watcher was not built over a managed bus")
	}
	leafUp := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if lz, err := hubGet(monitor + "/leafz"); err == nil && lz["leafnodes"] != nil && lz["leafnodes"].(float64) >= 1 {
			leafUp = true
			break
		}
	}
	if !leafUp {
		t.Fatal("control: the leaf never connected to the scratch hub, so the check would read nothing")
	}
	counts := func() (conns, api float64) {
		cz, err := hubGet(monitor + "/connz")
		if err != nil {
			t.Fatal(err)
		}
		jz, err := hubGet(monitor + "/jsz")
		if err != nil {
			t.Fatal(err)
		}
		conns = cz["num_connections"].(float64)
		if a, ok := jz["api"].(map[string]any); ok {
			api, _ = a["total"].(float64)
		}
		return
	}
	c0, a0 := counts()
	for range 3 {
		d.watch.Pass(context.Background())
	}
	c1, a1 := counts()
	if c1 != c0 || a1 != a0 {
		t.Errorf("hub connections %v to %v, JetStream API requests %v to %v: the passes reached the hub", c0, c1, a0, a1)
	}
}

// A broker that accepts a connection and never answers must not hold a seat's
// read past the seat bound: the pass ends near 2 s, not at the connect timeout.
func TestAHungBrokerHoldsAPassNoLongerThanTheSeatBound(t *testing.T) {
	d, seat, _ := mailBrokerDaemon(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	url := "nats://" + l.Addr().String()
	d.openJS = func(ctx context.Context, _, user, password string) (bus.JetStream, func(), error) {
		return bus.OpenJetStream(ctx, url, user, password)
	}
	start := time.Now()
	d.watch.Pass(context.Background())
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the pass took %v against a broker that never answers, want about the 2 s seat bound", took)
	}
	row := d.registerRowFor(*seat)
	if got := cellText(row.MailOldestAge, time.Now()); got != "- "+register.ReasonMailUnknown {
		t.Errorf("mail.oldest_age = %q, want - mail-unknown", got)
	}
}
