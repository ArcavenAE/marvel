package daemon

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// unixPair is the accepted end of a connection on a real unix socket in a short path (the
// socket path limit is 104 bytes on macOS).
func unixPair(t *testing.T) net.Conn {
	t.Helper()
	dir, err := os.MkdirTemp("", "pu")
	if err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		ch <- res{c, err}
	}()
	client, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	r := <-ch
	if r.err != nil {
		t.Fatalf("accept: %v", r.err)
	}
	t.Cleanup(func() { _ = r.c.Close() })
	return r.c
}

// The kernel's record of who is on the other end of a unix socket is the only
// identity the daemon can trust there: here the peer is this process, so its
// effective uid is this process's.
func TestPeerUIDOfALocalUnixConnectionIsTheCallersUser(t *testing.T) {
	server := unixPair(t)
	uid, ok := peerUID(server)
	if !ok {
		t.Fatal("peerUID could not read the peer of a unix socket connection")
	}
	if want := uint32(os.Geteuid()); uid != want {
		t.Errorf("peerUID = %d, want %d", uid, want)
	}
}

// A connection that is not a unix socket has no peer credential to read.
func TestPeerUIDOfANonUnixConnectionIsUnknown(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	if uid, ok := peerUID(a); ok {
		t.Errorf("peerUID of a pipe = %d, true; want unknown", uid)
	}
}

// The caller the daemon builds for an accepted unix connection carries the peer
// uid, so a handler can ask who is calling. A connection whose peer cannot be
// read gives a local caller with no known uid, never one with uid zero.
func TestLocalCallerForCarriesThePeerUID(t *testing.T) {
	server := unixPair(t)
	c := localCallerFor(server)
	if !c.local || c.scope != ScopeAdmin {
		t.Errorf("caller = %+v, want the local admin caller", c)
	}
	if !c.peerKnown || c.peerUID != uint32(os.Geteuid()) {
		t.Errorf("peerKnown = %v, peerUID = %d, want known and %d", c.peerKnown, c.peerUID, os.Geteuid())
	}
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	if p := localCallerFor(a); p.peerKnown {
		t.Errorf("a connection with no readable peer gave peerKnown with uid %d", p.peerUID)
	}
}

// sameUserLocal admits only a caller that came in on the local unix socket
// from the daemon's own uid. The tunnel, an unknown peer and another user are
// refused; refusing is the default, so an unknown uid is never read as zero.
func TestSameUserLocal(t *testing.T) {
	self := uint32(os.Geteuid())
	for _, c := range []struct {
		name string
		c    caller
		want bool
	}{
		{"the local socket from this user", caller{scope: ScopeAdmin, local: true, peerKnown: true, peerUID: self}, true},
		{"the tunnel, even with an admin key and this uid", caller{scope: ScopeAdmin, local: false, peerKnown: true, peerUID: self}, false},
		{"the local socket with an unknown peer", caller{scope: ScopeAdmin, local: true}, false},
		{"the local socket with an unknown peer whose uid field is this user", caller{scope: ScopeAdmin, local: true, peerUID: self}, false},
		{"the local socket from another user", caller{scope: ScopeAdmin, local: true, peerKnown: true, peerUID: self + 1}, false},
		{"the zero caller", caller{}, false},
	} {
		if got := c.c.sameUserLocal(); got != c.want {
			t.Errorf("%s: sameUserLocal = %v, want %v", c.name, got, c.want)
		}
	}
}

// The live connection is what carries the peer uid: a request served through
// handleConn on a real unix socket reaches its handler with the peer known and
// the daemon's own user recognised. A handleConn that built the caller without
// reading the peer (localCaller) leaves peerKnown false and fails here.
func TestHandleConnCarriesThePeerUIDToTheHandler(t *testing.T) {
	const method = "test.peer-uid-probe"
	got := make(chan caller, 1)
	methodTable[method] = methodSpec{Handle: func(_ *Daemon, _ json.RawMessage, c caller) daemonrpc.Response {
		got <- c
		return respond(map[string]bool{"ok": true})
	}}
	t.Cleanup(func() { delete(methodTable, method) })

	dir, err := os.MkdirTemp("", "pu")
	if err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	d := &Daemon{home: "/h", events: events.NewRing(10)}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		d.handleConn(conn)
	}()

	client, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := json.NewEncoder(client).Encode(daemonrpc.Request{Method: method}); err != nil {
		t.Fatalf("send: %v", err)
	}
	var c caller
	select {
	case c = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler was not reached")
	}
	if !c.peerKnown {
		t.Error("the caller handleConn built has no peer uid: peerKnown is false")
	}
	if !c.sameUserLocal() {
		t.Errorf("sameUserLocal = false for a connection from this process (caller %+v)", c)
	}
}
