//go:build darwin || linux

package daemon

import (
	"bytes"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// peerDialArg marks the helper's argument list. The socket is passed as an
// argument because the test setup clears the environment.
const peerDialArg = "peer-chain-dial"

// TestPeerChainDialHelper is the caller in TestTracePeerReadsARealCaller. It
// dials the socket named in its arguments and waits for it to close. In an
// ordinary run it does nothing and passes: CI fails a run with a skipped test.
func TestPeerChainDialHelper(t *testing.T) {
	args := flag.Args()
	if len(args) != 2 || args[0] != peerDialArg {
		return
	}
	conn, err := net.Dial("unix", args[1])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, conn)
}

// The reader the daemon ships, against a real socket and a real child process:
// the chain starts at the child, goes through this process, reaches pid 1, and
// the child's MARVEL_SESSION is read as its claim.
func TestTracePeerReadsARealCaller(t *testing.T) {
	dir, err := os.MkdirTemp("", "pc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	child := exec.Command(os.Args[0], "-test.run=^TestPeerChainDialHelper$", "-test.v", "--", peerDialArg, path)
	child.Env = append(os.Environ(), "MARVEL_SESSION=ws/real")
	var out bytes.Buffer
	child.Stdout, child.Stderr = &out, &out
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
		if t.Failed() {
			t.Logf("helper output:\n%s", out.String())
		}
	})

	if err := ln.(*net.UnixListener).SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	// On darwin the peer pid names the socket's last user, so wait for a byte.
	if _, err := conn.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}

	got := tracePeer(conn)

	if len(got.chain) < 3 {
		t.Fatalf("chain = %+v (%s), want the child, this process and on to pid 1", got.chain, got.why)
	}
	self, parent, root := got.chain[0], got.chain[1], got.chain[len(got.chain)-1]
	if self.pid != child.Process.Pid || self.ppid != os.Getpid() {
		t.Errorf("chain[0] = pid %d ppid %d, want %d and %d", self.pid, self.ppid, child.Process.Pid, os.Getpid())
	}
	if parent.pid != os.Getpid() {
		t.Errorf("chain[1] = pid %d, want this process %d", parent.pid, os.Getpid())
	}
	if root.pid != 1 {
		t.Errorf("chain ends at pid %d, want 1", root.pid)
	}
	if self.start.IsZero() || parent.start.IsZero() || self.start.Before(parent.start) {
		t.Errorf("start times: child %v, parent %v", self.start, parent.start)
	}
	if got.claim != "ws/real" {
		t.Errorf("claim = %q, want ws/real", got.claim)
	}
	if got.why != "" {
		t.Errorf("why = %q, want none for a whole chain", got.why)
	}
}
