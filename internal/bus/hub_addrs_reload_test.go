package bus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/requiretool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// The recovery of a lost hub link rests on one thing nats-server does: a
// SIGHUP with a changed remote list takes the new addresses in, without a
// restart and without dropping a local client, even when the configured name
// no longer resolves.
func TestABrokerTakesAChangedHubListOnReload(t *testing.T) {
	ns := requiretool.Path(t, "nats-server")
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := kp.PublicKey()
	seed, _ := kp.Seed()
	ports := freePorts(t, 3)
	hubClient, hubLeaf, dead := ports[0], ports[1], freePort(t)

	hubDir := t.TempDir()
	hubConf := filepath.Join(hubDir, "hub.conf")
	if err := os.WriteFile(hubConf, []byte(fmt.Sprintf("listen: \"127.0.0.1:%d\"\nleafnodes { listen: \"127.0.0.1:%d\" }\nauthorization { users: [ { nkey: %s } ] }\n", hubClient, hubLeaf, pub)), 0o600); err != nil {
		t.Fatal(err)
	}
	startNats(t, ns, hubConf, nil)

	spec := Spec{
		Domain: "t1", Listen: "127.0.0.1:" + strconv.Itoa(ports[2]), StoreDir: filepath.Join(t.TempDir(), "nats"),
		HubURL:   "nats-leaf://hub.invalid:7442",
		LeafSeed: true, LeafAttached: true,
		Admin: User{Name: AdminUser, Password: "made-up-password"},
	}
	write := func(urls ...string) {
		t.Helper()
		spec.HubURLs = urls
		conf, err := RenderConf(spec)
		if err != nil {
			t.Fatal(err)
		}
		auth, err := RenderAuth(spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := WriteFiles(spec.StoreDir, conf, auth); err != nil {
			t.Fatal(err)
		}
	}
	gone := "nats-leaf://hub.invalid:7442"
	write(gone)
	leaf, log := startNats(t, ns, filepath.Join(spec.StoreDir, ConfName), []string{LeafSeedEnv + "=" + string(seed)})
	mon, err := MonitorAddr(spec.Listen)
	if err != nil {
		t.Fatal(err)
	}

	var drops atomic.Int32
	var nc *nats.Conn
	for end := time.Now().Add(loadedBrokerWait); ; time.Sleep(100 * time.Millisecond) {
		nc, err = nats.Connect("nats://"+spec.Listen, nats.UserInfo(spec.Admin.Name, spec.Admin.Password),
			nats.DisconnectErrHandler(func(*nats.Conn, error) { drops.Add(1) }))
		if err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("connect: %v\n%s", err, log())
		}
	}
	defer nc.Close()
	if n := leafCount(mon); n != 0 {
		t.Fatalf("leafnodes = %d before any address works, want 0", n)
	}

	// A remote list that gains a working address, then one that changes
	// again with the link up: the second drops the link, which is why marvel
	// may only do it while the link is down.
	for _, urls := range [][]string{
		{gone, "nats-leaf://127.0.0.1:" + strconv.Itoa(dead), "nats-leaf://127.0.0.1:" + strconv.Itoa(hubLeaf)},
		{gone, "nats-leaf://127.0.0.1:" + strconv.Itoa(hubLeaf)},
	} {
		write(urls...)
		if err := leaf.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		waitFor(t, loadedBrokerWait, "the link to come up", func() bool { return leafCount(mon) == 1 })
		if err := nc.FlushTimeout(loadedBrokerWait); err != nil {
			t.Fatalf("the local client after the reload: %v", err)
		}
	}
	if n := drops.Load(); n != 0 || !nc.IsConnected() {
		t.Errorf("the local client was dropped %d times", n)
	}
	if leaf.ProcessState != nil || leaf.Process.Signal(syscall.Signal(0)) != nil {
		t.Errorf("the broker did not stay up:\n%s", log())
	}
	t.Log(log())
}

// waitFor polls until ok or the bound passes.
func waitFor(t *testing.T, bound time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(bound); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// startNats runs a nats-server until the test ends, and returns its log.
func startNats(t *testing.T, ns, conf string, env []string) (*exec.Cmd, func() string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "nats.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	cmd := exec.Command(ns, "-c", conf)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd, func() string {
		b, _ := os.ReadFile(logPath)
		return string(bytes.TrimSpace(b))
	}
}

// leafCount is the monitor's leafnode count, or -1 when it cannot be read.
func leafCount(mon string) int {
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + mon + "/leafz")
	if err != nil {
		return -1
	}
	defer func() { _ = resp.Body.Close() }()
	var v struct {
		Leafnodes int `json:"leafnodes"`
	}
	if json.NewDecoder(resp.Body).Decode(&v) != nil {
		return -1
	}
	return v.Leafnodes
}
