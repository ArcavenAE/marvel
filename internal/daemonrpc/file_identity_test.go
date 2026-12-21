package daemonrpc

import (
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/arcavenae/marvel/internal/shorttmp"
)

// countingListener counts connections and closes each one.
func countingListener(t *testing.T, network, addr string) (net.Listener, *atomic.Int32) {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			_ = c.Close()
		}
	}()
	return l, &n
}

// A7: a file call rides only on a key the caller named. With no identity it
// is refused before any connection, to the daemon or to the SSH agent.
func TestFileCallWithNoExplicitIdentityIsRefusedBeforeTheDial(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	agentSock := filepath.Join(shorttmp.Dir(t), "agent.sock")
	_, agentConns := countingListener(t, "unix", agentSock)
	t.Setenv("SSH_AUTH_SOCK", agentSock)
	daemon, daemonConns := countingListener(t, "tcp", "127.0.0.1:0")

	for _, method := range []string{MethodFilePut, MethodFileGet} {
		for _, addr := range []string{
			"mrvl://" + daemon.Addr().String(),
			"ssh://" + daemon.Addr().String() + "/tmp/marvel.sock",
		} {
			_, err := SendRequestWith(addr, Request{Method: method, Params: json.RawMessage(`{}`)},
				DialOptions{StrictHostKey: true})
			if err == nil || !strings.Contains(err.Error(), "explicit identity") {
				t.Errorf("%s to %s with no identity: err = %v, want a refusal that asks for an explicit identity", method, addr, err)
			}
		}
	}
	if d, a := daemonConns.Load(), agentConns.Load(); d != 0 || a != 0 {
		t.Errorf("a refused file call connected: daemon %d, ssh agent %d, want none", d, a)
	}
}
