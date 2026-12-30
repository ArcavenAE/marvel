package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemon"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// describeFakeDaemon answers daemon.status with the given record, anything
// else with an error, and records the methods it was sent. The socket lives
// in a short directory: a unix socket path is capped near 104 bytes.
func describeFakeDaemon(t *testing.T, st daemon.DaemonStatus) (socket string, methods func() []string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "dd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket = filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var (
		mu  sync.Mutex
		got []string
	)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var req daemonrpc.Request
			if err := json.NewDecoder(c).Decode(&req); err == nil {
				mu.Lock()
				got = append(got, req.Method)
				mu.Unlock()
				if req.Method == "daemon.status" {
					data, _ := json.Marshal(st)
					_ = json.NewEncoder(c).Encode(daemonrpc.Response{Result: data})
				} else {
					_ = json.NewEncoder(c).Encode(daemonrpc.Response{Error: "unexpected method " + req.Method})
				}
			}
			_ = c.Close()
		}
	}()
	return socket, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

func cannedStatus() daemon.DaemonStatus {
	return daemon.DaemonStatus{
		Home:    "/scratch/home",
		Cluster: "alpha",
		MRVL:    daemon.MRVLStatus{State: daemon.MRVLNetwork, Addr: "[::]:6785"},
		Bus:     &bus.Status{Managed: true, Leaf: "up", LeafFor: "2h9m"},
	}
}

// describe daemon carries the bind and the rung together: the rung is the
// client's own fact (which step chose the address), the bind is the
// daemon's, and one record shows both, so a wrong-daemon read is visible
// as one.
func TestDescribeDaemonCarriesBindAndRung(t *testing.T) {
	resolveFixture(t, false)
	socket, _ := describeFakeDaemon(t, cannedStatus())
	t.Setenv(config.SocketEnv, socket)

	var out bytes.Buffer
	if err := describeDaemon(&out); err != nil {
		t.Fatalf("describeDaemon: %v", err)
	}
	var got struct {
		Address string `json:"address"`
		Rung    string `json:"rung"`
		Cluster string `json:"cluster"`
		MRVL    struct {
			State string `json:"state"`
			Addr  string `json:"addr"`
		} `json:"mrvl"`
		Bus struct {
			Leaf    string `json:"leaf"`
			LeafFor string `json:"leaf_for"`
		} `json:"bus"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out.String())
	}
	if got.Address != socket || got.Rung != string(rungEnv) {
		t.Errorf("address=%q rung=%q, want %q on rung %q", got.Address, got.Rung, socket, rungEnv)
	}
	if got.MRVL.State != "network" || got.MRVL.Addr != "[::]:6785" {
		t.Errorf("mrvl = %+v, want network [::]:6785", got.MRVL)
	}
	if got.Cluster != "alpha" || got.Bus.Leaf != "up" || got.Bus.LeafFor != "2h9m" {
		t.Errorf("cluster=%q bus=%+v, want the daemon's own record", got.Cluster, got.Bus)
	}
}

// The record comes from one daemon.status call, not a daemon.status call
// plus a separate bus.status, so the header and describe agree.
func TestDescribeDaemonMakesOneStatusCall(t *testing.T) {
	resolveFixture(t, false)
	socket, methods := describeFakeDaemon(t, cannedStatus())
	t.Setenv(config.SocketEnv, socket)

	if err := describeDaemon(&bytes.Buffer{}); err != nil {
		t.Fatalf("describeDaemon: %v", err)
	}
	if got := methods(); len(got) != 1 || got[0] != "daemon.status" {
		t.Errorf("methods = %v, want exactly [daemon.status]", got)
	}
}

// The rung is the one that chose the address, not a constant: a --socket
// flag reads as the flag rung.
func TestDescribeDaemonNamesTheFlagRung(t *testing.T) {
	resolveFixture(t, false)
	socket, _ := describeFakeDaemon(t, cannedStatus())
	socketPath = socket

	var out bytes.Buffer
	if err := describeDaemon(&out); err != nil {
		t.Fatalf("describeDaemon: %v", err)
	}
	var got struct {
		Rung string `json:"rung"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Rung != string(rungFlag) {
		t.Errorf("rung = %q (err %v), want %q", got.Rung, err, rungFlag)
	}
}

// describe daemon takes no name, and every other resource still takes one.
func TestDescribeDaemonTakesNoName(t *testing.T) {
	cmd := describeCmd()
	if err := cmd.Args(cmd, []string{"daemon"}); err != nil {
		t.Errorf("describe daemon: %v, want it accepted", err)
	}
	if err := cmd.Args(cmd, []string{"daemon", "x"}); err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Errorf("describe daemon x: err = %v, want a refusal that names daemon", err)
	}
	if err := cmd.Args(cmd, []string{"session"}); err == nil {
		t.Error("describe session with no name was accepted")
	}
	if err := cmd.Args(cmd, []string{"session", "ws/agent-0"}); err != nil {
		t.Errorf("describe session ws/agent-0: %v, want it accepted", err)
	}
}

// A daemon that answers with an error is an error, not an empty record.
func TestDescribeDaemonReportsADaemonError(t *testing.T) {
	resolveFixture(t, false)
	dir, err := os.MkdirTemp("", "dd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var req daemonrpc.Request
			_ = json.NewDecoder(c).Decode(&req)
			_ = json.NewEncoder(c).Encode(daemonrpc.Response{Error: "boom"})
			_ = c.Close()
		}
	}()
	t.Setenv(config.SocketEnv, socket)

	var out bytes.Buffer
	if err := describeDaemon(&out); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v, want the daemon's error", err)
	}
}

// The command itself routes `describe daemon` to the record, through the
// command's own output stream.
func TestDescribeCmdRoutesDaemon(t *testing.T) {
	resolveFixture(t, false)
	socket, methods := describeFakeDaemon(t, cannedStatus())
	t.Setenv(config.SocketEnv, socket)

	cmd := describeCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"daemon"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("describe daemon: %v", err)
	}
	if !strings.Contains(out.String(), `"rung": "env"`) {
		t.Errorf("describe daemon printed %q, want the record with its rung", out.String())
	}
	if got := methods(); len(got) != 1 || got[0] != "daemon.status" {
		t.Errorf("methods = %v, want exactly [daemon.status]", got)
	}
}

// describe daemon prints the client's address and rung beside the daemon's
// own record, flattened into one object. encoding/json keeps the shallowest
// field of a name, so a daemon status key named "address" or "rung" would not
// win: the client's value would print and the daemon's would be dropped
// without a word. Guard the status type, embedded structs included, against
// ever growing one.
func TestDaemonStatusKeysNeverShadowTheClientsFacts(t *testing.T) {
	for _, name := range jsonKeys(reflect.TypeOf(daemon.DaemonStatus{})) {
		if name == "address" || name == "rung" {
			t.Errorf("DaemonStatus marshals a key %q, which describe daemon's own key would shadow and drop", name)
		}
	}
}

// jsonKeys is every key a struct marshals with its fields flattened the way
// encoding/json does it: an embedded struct with no json name contributes its
// fields as if they were the outer type's own.
func jsonKeys(typ reflect.Type) []string {
	var keys []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		// encoding/json flattens an embedded pointer to a struct the same way
		// it flattens the struct, so look through the pointer first.
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			keys = append(keys, jsonKeys(ft)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		keys = append(keys, name)
	}
	return keys
}

// The guard sees through an embedded struct, where a promoted field would
// marshal as the outer type's own.
func TestJSONKeysWalksEmbeddedStructs(t *testing.T) {
	type inner struct {
		Rung string `json:"rung"`
	}
	type viaPointer struct {
		Address string `json:"address"`
	}
	type outer struct {
		inner
		*viaPointer
		Plain  string
		Tagged string `json:"tagged,omitempty"`
		Hidden string `json:"-"`
	}
	got := jsonKeys(reflect.TypeOf(outer{}))
	want := []string{"rung", "address", "Plain", "tagged"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("jsonKeys = %v, want %v", got, want)
	}
}

// A status the client cannot decode is an error, not an empty record printed
// with exit 0.
func TestDescribeDaemonRefusesAStatusItCannotDecode(t *testing.T) {
	resolveFixture(t, false)
	socket := fakeSocket(t, func(daemonrpc.Request) daemonrpc.Response {
		return daemonrpc.Response{Result: json.RawMessage(`[1,2,3]`)}
	})
	t.Setenv(config.SocketEnv, socket)

	var out bytes.Buffer
	err := describeDaemon(&out)
	if err == nil || !strings.Contains(err.Error(), "decode daemon status") {
		t.Errorf("err = %v, want a decode error", err)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q before failing, want nothing", out.String())
	}
}

// hostname is the client's copy of the envelope's name, and is left out when
// the daemon sent none.
func TestDescribeDaemonCarriesHostname(t *testing.T) {
	for _, host := range []string{"box-one", ""} {
		resolveFixture(t, false)
		socket, _ := hostReplySocket(t, "daemon.status", cannedStatus(), host)
		t.Setenv(config.SocketEnv, socket)

		var out bytes.Buffer
		if err := describeDaemon(&out); err != nil {
			t.Fatalf("describeDaemon: %v", err)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("decode %q: %v", out.String(), err)
		}
		name, ok := got["hostname"]
		if host == "" {
			if ok {
				t.Errorf("hostname = %v with no name sent, want no key", name)
			}
			continue
		}
		if name != host {
			t.Errorf("hostname = %v, want %q", name, host)
		}
	}
}
