package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/paths"
)

// hubKeyDaemon is a daemon on a made-up cluster "leaf-b" whose config file is
// in a scratch home, with a managed bus that declares hub when it is not "".
func hubKeyDaemon(t *testing.T, hub string) (*Daemon, func() string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "d.sock")
	body := "clusters:\n- name: leaf-b\n  socket: " + sock + "\n  bus:\n    mode: managed\n    listen: 127.0.0.1:4222\n"
	if hub != "" {
		body += "    hub:\n      url: " + hub + "\n"
	}
	if err := os.MkdirAll(filepath.Dir(layout.Config()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.Config(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newHandlerDaemon(t)
	d.sessMgr.SocketPath = sock
	dir := filepath.Join(t.TempDir(), "nats")
	m, err := bus.NewManager(dir, "leaf-b", config.ResolvedBus{Managed: true, Listen: "127.0.0.1:4222", StoreDir: dir, HubURL: hub}, d.store, func() bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	d.bus = m
	return d, func() string {
		t.Helper()
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cfg.Clusters {
			if c.Name == "leaf-b" && c.Bus != nil && c.Bus.Hub != nil {
				return c.Bus.Hub.HostKey
			}
		}
		return ""
	}
}

func hubKey(t *testing.T, d *Daemon, c caller, p daemonrpc.BusHubKeyParams) (string, string) {
	t.Helper()
	params, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	resp := d.dispatchAs(daemonrpc.Request{Method: daemonrpc.MethodBusHubKey, Params: params}, c)
	if resp.Error != "" {
		return "", resp.Error
	}
	var out daemonrpc.BusHubKey
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatal(err)
	}
	return out.Fingerprint, ""
}

func TestBusHubKeyIsReadSetAndCleared(t *testing.T) {
	d, saved := hubKeyDaemon(t, "nats-leaf://hub.example.test:7442")
	one := "SHA256:" + strings.Repeat("a", 43)
	two := "SHA256:" + strings.Repeat("b", 43)
	// An admin key over --cluster is not a local caller.
	admin := caller{scope: ScopeAdmin, fingerprint: "SHA256:x"}
	step := func(p daemonrpc.BusHubKeyParams, refused, want string) {
		t.Helper()
		got, msg := hubKey(t, d, admin, p)
		switch {
		case refused == "" && msg != "":
			t.Fatalf("%+v: %s", p, msg)
		case refused == "" && p.Action == "get" && got != want:
			t.Errorf("%+v = %q, want %q", p, got, want)
		case refused != "" && !strings.Contains(msg, refused):
			t.Errorf("%+v: error %q does not hold %q", p, msg, refused)
		}
		if have := saved(); have != want {
			t.Errorf("%+v: config holds %q, want %q", p, have, want)
		}
		if have := d.bus.HubKey(); have != want {
			t.Errorf("%+v: the running bus holds %q, want %q", p, have, want)
		}
	}
	get := daemonrpc.BusHubKeyParams{Action: "get"}
	step(get, "", "")
	step(daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: "SHA256:abc"}, "whole SHA256 fingerprint", "")
	step(daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: one}, "", one)
	step(get, "", one)
	step(daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: one}, "", one)
	step(daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: two}, "--replace", one)
	step(daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: two, Replace: two}, "--replace", one)
	step(daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: two, Replace: one}, "", two)
	step(daemonrpc.BusHubKeyParams{Action: "unset"}, "", "")

	// Only an admin may call it, to read as well as to write.
	for _, scope := range []Scope{ScopeCredentialPush, ScopeFile} {
		_, msg := hubKey(t, d, caller{scope: scope, fingerprint: "SHA256:x"}, daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: one})
		if msg == "" || saved() != "" {
			t.Errorf("scope %s set the hub key: %q, config %q", scope, msg, saved())
		}
	}
}

func TestBusHubKeyNeedsAHub(t *testing.T) {
	d, saved := hubKeyDaemon(t, "")
	_, msg := hubKey(t, d, localCaller(), daemonrpc.BusHubKeyParams{Action: "set", Fingerprint: "SHA256:" + strings.Repeat("a", 43)})
	if !strings.Contains(msg, "declares no hub") || saved() != "" {
		t.Errorf("set with no hub: error %q, config %q", msg, saved())
	}
}
