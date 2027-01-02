package bus

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/requiretool"
	"github.com/nats-io/nkeys"
)

// At most eight addresses are kept, none older than 30 days, and a routed one
// stays even when eight link-local ones are newer.
func TestRememberedAddressesAreBounded(t *testing.T) {
	now := time.Now()
	var addrs []hubAddr
	for i := range 9 {
		addrs = append(addrs, hubAddr{Host: fmt.Sprintf("fe80::%d%%if0", i+1), LastProven: now.Add(-time.Duration(i) * time.Minute)})
	}
	addrs = append(addrs,
		hubAddr{Host: "192.0.2.7", LastProven: now.Add(-48 * time.Hour)},
		hubAddr{Host: "192.0.2.8", LastProven: now.Add(-31 * 24 * time.Hour)})
	got := pruneAddrs(addrs, now)
	has := func(h string) bool { return slices.ContainsFunc(got, func(a hubAddr) bool { return a.Host == h }) }
	if len(got) != 8 || !has("192.0.2.7") || has("192.0.2.8") || !has("fe80::1%if0") {
		t.Errorf("kept %+v", got)
	}
}

// A link-local address is usable only with its interface, and the broker
// accepts the URL written for one.
func TestALinkLocalHubAddressReachesTheConfInAFormTheBrokerReads(t *testing.T) {
	if _, ok := hubHost("fe80::1"); ok {
		t.Error("a link-local address with no interface was taken")
	}
	for _, bad := range []string{`fe80::1%a"]}`, "hub.example", "0.0.0.0", ""} {
		if c, ok := hubHost(bad); ok {
			t.Errorf("%q was taken as %q", bad, c)
		}
	}
	urls := hubURLsWith([]string{"nats-leaf://hub.example:7442"}, []string{"fe80::1%if0", "192.0.2.7"})
	want := []string{"nats-leaf://hub.example:7442", "nats-leaf://[fe80::1%25if0]:7442", "nats-leaf://192.0.2.7:7442"}
	if !slices.Equal(urls, want) {
		t.Fatalf("urls = %q, want %q", urls, want)
	}
	ns := requiretool.Path(t, "nats-server")
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := kp.Seed()
	s := Spec{
		Domain: "t1", Listen: "127.0.0.1:4299", StoreDir: filepath.Join(t.TempDir(), "nats"),
		HubURL: urls[0], HubURLs: urls, LeafSeed: true, LeafAttached: true,
		Admin: User{Name: AdminUser, Password: "made-up-password"},
	}
	conf, err := RenderConf(s)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := RenderAuth(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFiles(s.StoreDir, conf, auth); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ns, "-t", "-c", filepath.Join(s.StoreDir, ConfName))
	cmd.Env = append(os.Environ(), LeafSeedEnv+"="+string(seed))
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(conf, "%25if0") {
		t.Fatalf("nats-server -t: %v\n%s\n%s", err, out, conf)
	}
}
