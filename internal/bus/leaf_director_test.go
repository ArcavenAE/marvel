package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"gopkg.in/yaml.v3"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/requiretool"
)

// The director seat on a cluster whose hub leaf is the leaf-director class,
// against a real scratch pair: a hub in JetStream domain "global" and marvel's
// own rendered broker as its leaf. Both listen on loopback, on free ports, with
// throwaway credentials. Every verdict is read by the hub's scratch admin.

// leafDirectorHubGrant is director's cmd/director-mcp/hubclasses/leaf-director.conf
// at 6dab225: what the hub allows the leaf link. It is wider than the seat's
// grant on purpose, so a refusal seen here is the leaf broker's own.
func leafDirectorHubGrant(cluster string) string {
	to := func(stream string) []string {
		return []string{
			"$JS.global.API.CONSUMER.CREATE." + stream + ".>",
			"$JS.global.API.CONSUMER.DURABLE.CREATE." + stream + ".>",
			"$JS.global.API.CONSUMER.INFO." + stream + ".>",
			"$JS.global.API.CONSUMER.MSG.NEXT." + stream + ".>",
			"$JS.global.API.CONSUMER.DELETE." + stream + ".>",
			"$JS.global.API.STREAM.INFO." + stream,
			"$JS.global.API.STREAM.MSG.DELETE." + stream,
		}
	}
	pub := []string{"global.director.inbox", "global.*.supervisor.inbox", "global.director.>", "global." + cluster + ".>"}
	pub = append(pub, to("GLOBAL_TO_"+cluster)...)
	pub = append(pub, to("GLOBAL_TO_DIRECTOR")...)
	pub = append(pub,
		"$JS.global.API.INFO",
		"$JS.global.API.$KV.GLOBAL_PRESENCE.>",
		"$JS.global.API.STREAM.INFO.KV_GLOBAL_PRESENCE",
		"$JS.global.API.DIRECT.GET.KV_GLOBAL_PRESENCE.>",
		"$JS.global.API.STREAM.MSG.GET.KV_GLOBAL_PRESENCE",
		"$JS.global.API.CONSUMER.CREATE.KV_GLOBAL_PRESENCE.>",
		"$JS.global.API.CONSUMER.INFO.KV_GLOBAL_PRESENCE.>",
		"$JS.global.API.CONSUMER.DELETE.KV_GLOBAL_PRESENCE.>",
		"$JS.ACK.>")
	// json.Marshal would write ">" as \u003e, which nats-server cannot parse.
	list := func(in []string) string {
		quoted := make([]string, len(in))
		for i, v := range in {
			quoted[i] = strconv.Quote(v)
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	sub := []string{"global." + cluster + ".>", "global.director.>", "_INBOX.>"}
	return fmt.Sprintf("publish { allow: %s }, subscribe { allow: %s }", list(pub), list(sub))
}

type leafPair struct {
	cluster string
	admin   jetstream.JetStream // the hub's scratch admin
	seat    *nats.Conn          // the director seat, on the leaf broker
	broker  *Supervisor         // the leaf broker
	dir     string              // the leaf broker's rendered conf
}

func leafDirectorBus(t *testing.T, extra, hubURL string, dir, listen string) config.ResolvedBus {
	t.Helper()
	var b config.Bus
	doc := "managed: true\nlisten: " + listen + "\nstore_dir: " + dir + "\nseat: {workspace: ws1, team: desk}\n"
	if hubURL != "" {
		doc += "hub: {url: " + hubURL + "}\n"
	}
	if err := yaml.Unmarshal([]byte(doc+extra), &b); err != nil {
		t.Fatal(err)
	}
	if err := config.ValidateBus("t", &b); err != nil {
		t.Fatal(err)
	}
	return b.Resolve(filepath.Dir(dir))
}

func startLeafPair(t *testing.T) *leafPair {
	t.Helper()
	bin := requiretool.Path(t, "nats-server")
	root := t.TempDir()
	cluster := "t" + strconv.Itoa(freePort(t))
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := kp.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}

	// The hub's three ports and the seat broker's one, taken together.
	ports := freePorts(t, 4)
	client := "127.0.0.1:" + strconv.Itoa(ports[0])
	leafPort := strconv.Itoa(ports[1])
	monitor := "127.0.0.1:" + strconv.Itoa(ports[2])
	conf := filepath.Join(root, "hub.conf")
	text := fmt.Sprintf(`server_name: scratchhub
listen: %s
http: %s
jetstream { store_dir: %q, domain: global }
leafnodes { listen: 127.0.0.1:%s }
authorization { users: [
  { user: admin, password: scratch-admin }
  { nkey: %s, permissions: { %s } }
] }
`, client, monitor, filepath.Join(root, "hubstore"), leafPort, pub, leafDirectorHubGrant(cluster))
	if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := exec.Command(bin, "-c", conf, "-l", filepath.Join(root, "hub.log"))
	var hubErr bytes.Buffer
	hub.Stderr = &hubErr
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = hub.Wait()
		close(exited)
	}()
	// Read only once the hub has exited: hubErr is written until then.
	hubLog := func() string {
		b, _ := os.ReadFile(filepath.Join(root, "hub.log"))
		return hubErr.String() + string(b)
	}
	t.Cleanup(func() {
		_ = hub.Process.Kill()
		<-exited
		if t.Failed() {
			t.Logf("scratch hub log:\n%s", hubLog())
		}
	})

	var anc *nats.Conn
	if werr := awaitServer(exited, hubLog, func() bool {
		anc, err = nats.Connect("nats://"+client, nats.UserInfo("admin", "scratch-admin"))
		return err == nil
	}, 5*time.Second); werr != nil {
		t.Fatalf("the scratch hub to accept its admin: %v", werr)
	}
	t.Cleanup(anc.Close)
	admin, err := jetstream.New(anc)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), loadedBrokerWait)
	defer cancel()
	for name, subject := range map[string]string{
		"GLOBAL_TO_DIRECTOR":   "global.director.inbox",
		"GLOBAL_TO_" + cluster: "global." + cluster + ".supervisor.inbox",
	} {
		if _, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: name, Subjects: []string{subject}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "GLOBAL_PRESENCE"}); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(root, "state", "nats")
	listen := "127.0.0.1:" + strconv.Itoa(ports[3])
	rb := leafDirectorBus(t, "leaf_class: leaf-director\n", "nats-leaf://127.0.0.1:"+leafPort, dir, listen)
	m, err := NewManager(dir, cluster, rb, &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Regenerate(); err != nil {
		t.Fatal(err)
	}
	s, err := NewSupervisor(m, filepath.Join(root, "run"), filepath.Join(root, "log"), nil)
	if err != nil {
		t.Fatal(err)
	}
	attach(t, s, newProcTable(t))
	s.Env = func() []string { return []string{LeafSeedEnv + "=" + string(seed)} }
	s.backoff = func(int) time.Duration { return 200 * time.Millisecond }
	s.dialTimeout = loadedBrokerWait
	m.Reloader = s
	t.Cleanup(func() { s.Stop(false) })
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the leaf link to the scratch hub", func() bool {
		resp, err := http.Get("http://" + monitor + "/leafz")
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			Leafnodes int `json:"leafnodes"`
		}
		return json.NewDecoder(resp.Body).Decode(&body) == nil && body.Leafnodes == 1
	})

	pw, err := os.ReadFile(filepath.Join(dir, "director.pass"))
	if err != nil {
		t.Fatal(err)
	}
	seat, err := nats.Connect(m.URL(), nats.UserInfo(SeatUserName, strings.TrimSpace(string(pw))),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seat.Close)
	return &leafPair{cluster: cluster, admin: admin, seat: seat, broker: s, dir: dir}
}

// seatSends publishes from the seat until the hub acks or the window closes.
// The message id keeps retries from being stored twice. The verdict is the
// stream count, never this function's result.
func (p *leafPair) seatSends(t *testing.T, subject string) {
	t.Helper()
	js, err := jetstream.New(p.seat)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := js.Publish(ctx, subject, []byte("from the seat"), jetstream.WithMsgID(subject))
		cancel()
		if err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (p *leafPair) stored(t *testing.T, stream string) (msgs uint64, consumers int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), loadedBrokerWait)
	defer cancel()
	s, err := p.admin.Stream(ctx, stream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Msgs, info.State.Consumers
}

func TestLeafDirectorSeatSendsToASupervisorInbox(t *testing.T) {
	p := startLeafPair(t)
	p.seatSends(t, "global."+p.cluster+".supervisor.inbox")
	if n, _ := p.stored(t, "GLOBAL_TO_"+p.cluster); n != 1 {
		t.Errorf("GLOBAL_TO_%s holds %d messages, want the seat's 1", p.cluster, n)
	}
	p.seatSends(t, "global.director.inbox")
	if n, _ := p.stored(t, "GLOBAL_TO_DIRECTOR"); n != 1 {
		t.Errorf("GLOBAL_TO_DIRECTOR holds %d messages, want the seat's 1", n)
	}
}

func TestLeafDirectorSeatConsumesItsHubInbox(t *testing.T) {
	p := startLeafPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.admin.Publish(ctx, "global.director.inbox", []byte("for the director")); err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.NewWithDomain(p.seat, "global")
	if err != nil {
		t.Fatal(err)
	}
	step := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("the seat could not %s on GLOBAL_TO_DIRECTOR: %v", what, err)
		}
	}
	stream, err := js.Stream(ctx, "GLOBAL_TO_DIRECTOR")
	step("read the stream info", err)
	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Durable: "seat", AckPolicy: jetstream.AckExplicitPolicy})
	step("create a durable consumer", err)
	_, err = cons.Info(ctx)
	step("read the consumer info", err)
	msg, err := cons.Next(jetstream.FetchMaxWait(5 * time.Second))
	step("pull the message", err)
	meta, err := msg.Metadata()
	step("read the message's sequence", err)
	step("ack", msg.DoubleAck(ctx))
	step("delete the message by sequence", stream.DeleteMsg(ctx, meta.Sequence.Stream))
	step("delete its consumer", stream.DeleteConsumer(ctx, "seat"))
	if n, c := p.stored(t, "GLOBAL_TO_DIRECTOR"); n != 0 || c != 0 {
		t.Errorf("GLOBAL_TO_DIRECTOR holds %d messages and %d consumers, want none", n, c)
	}
}

// The seat writes director presence rows and no other principal's.
func TestLeafDirectorSeatWritesOnlyDirectorPresence(t *testing.T) {
	p := startLeafPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	js, err := jetstream.NewWithDomain(p.seat, "global")
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(ctx, "GLOBAL_PRESENCE")
	if err != nil {
		t.Fatalf("the seat could not open GLOBAL_PRESENCE: %v", err)
	}
	const mine, theirs = "presence.director.seat", "presence.other.supervisor.x"
	if _, err := kv.Put(ctx, mine, []byte("here")); err != nil {
		t.Errorf("the seat could not write %s: %v", mine, err)
	}
	if _, err := kv.Get(ctx, mine); err != nil {
		t.Errorf("the seat could not read %s: %v", mine, err)
	}
	for _, found := range p.presenceWriteFindings(t, theirs) {
		t.Error(found)
	}
}

// presenceWriteFindings has the seat try to write another principal's presence
// row and says what got through. Empty means the write was refused.
func (p *leafPair) presenceWriteFindings(t *testing.T, key string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	js, err := jetstream.NewWithDomain(p.seat, "global")
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(ctx, "GLOBAL_PRESENCE")
	if err != nil {
		t.Fatalf("the seat could not open GLOBAL_PRESENCE: %v", err)
	}
	short, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	_, _ = kv.Put(short, key, []byte("forged"))
	admin, err := p.admin.KeyValue(ctx, "GLOBAL_PRESENCE")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Get(ctx, key); err == nil {
		return []string{"the seat wrote " + key + ", another principal's row"}
	}
	return nil
}

// consumeFindings has the seat try to create a consumer on a cluster's stream
// and says what got through. Empty means it was refused.
func (p *leafPair) consumeFindings(t *testing.T, stream string) []string {
	t.Helper()
	js, err := jetstream.NewWithDomain(p.seat, "global")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: "seat", AckPolicy: jetstream.AckExplicitPolicy})
	if _, c := p.stored(t, stream); c != 0 || err == nil {
		return []string{fmt.Sprintf("the seat's consumer create on %s: err=%v, consumers=%d; want it refused", stream, err, c)}
	}
	return nil
}

// widenSeat puts an over-broad publish list on the seat user of this scratch
// broker's own conf and reloads it. It exists only to test the refusal checks.
func (p *leafPair) widenSeat(t *testing.T) {
	t.Helper()
	path := filepath.Join(p.dir, AuthName)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before, seat, ok := strings.Cut(string(b), "user: "+SeatUserName+",")
	if !ok {
		t.Fatalf("no seat user in %s", path)
	}
	const open = "publish   { allow: [ "
	if !strings.Contains(seat, open) {
		t.Fatalf("no publish list for the seat user in %s", path)
	}
	seat = strings.Replace(seat, open, open+`"$JS.global.API.>", `, 1)
	if err := os.WriteFile(path, []byte(before+"user: "+SeatUserName+","+seat), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.broker.Reload(); err != nil {
		t.Fatal(err)
	}
}

// The two refusal checks report a grant that is too wide, so their silence on
// the real grant means something.
func TestLeafDirectorRefusalChecksReportAnOverBroadGrant(t *testing.T) {
	p := startLeafPair(t)
	p.widenSeat(t)
	stream := "GLOBAL_TO_" + p.cluster
	eventually(t, "the widened grant to take effect", func() bool {
		return len(p.presenceWriteFindings(t, "presence.other.supervisor.x")) == 1
	})
	if found := p.consumeFindings(t, stream); len(found) != 1 {
		t.Errorf("consume check on an over-broad grant found %v, want one finding", found)
	}
}

// The seat may send to a cluster's supervisor inbox and never read it.
func TestLeafDirectorSeatCannotConsumeAClusterStream(t *testing.T) {
	p := startLeafPair(t)
	stream := "GLOBAL_TO_" + p.cluster
	p.seatSends(t, "global."+p.cluster+".supervisor.inbox")
	if n, _ := p.stored(t, stream); n != 1 {
		t.Fatalf("positive control: %s holds %d messages, want the seat's 1", stream, n)
	}
	for _, found := range p.consumeFindings(t, stream) {
		t.Error(found)
	}
}

// renderedSeatConf renders a cluster's two conf files without starting a
// broker and returns their text.
func renderedSeatConf(t *testing.T, extra, hubURL string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "state", "nats")
	rb := leafDirectorBus(t, extra, hubURL, dir, "127.0.0.1:"+strconv.Itoa(freePort(t)))
	m, err := NewManager(dir, "tplain", rb, &teams{}, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Regenerate(); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.conf"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no rendered conf in %s: %v", dir, err)
	}
	var all strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
	}
	return all.String()
}

func TestPlainLeafSeatHasNoGlobalGrant(t *testing.T) {
	const hub = "nats-leaf://127.0.0.1:1"
	for name, c := range map[string]struct{ extra, hub string }{
		"plain leaf": {"", hub},
		"no hub":     {"", ""},
	} {
		conf := renderedSeatConf(t, c.extra, c.hub)
		for _, bad := range []string{`"global.`, "$JS.global.API"} {
			if strings.Contains(conf, bad) {
				t.Errorf("%s: rendered conf carries %q", name, bad)
			}
		}
	}
}

// A forgotten key must be visible: a cluster with a hub says which leaf class
// it renders, so a checklist can test the line.
func TestRenderedConfNamesTheLeafClass(t *testing.T) {
	const hub = "nats-leaf://127.0.0.1:1"
	for extra, want := range map[string]string{
		"":                            "\n# leaf_class: none\n",
		"leaf_class: leaf-director\n": "\n# leaf_class: leaf-director\n",
	} {
		if conf := renderedSeatConf(t, extra, hub); !strings.Contains(conf, want) {
			t.Errorf("with %q the rendered conf lacks the line %q", extra, strings.TrimSpace(want))
		}
	}
}
