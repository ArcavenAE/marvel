package daemon

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/events"
)

// Who may revoke a seat's token. The tests replace the package probe, so none
// of them is parallel.

// revokeFrom asks for a revoke as a local caller accepted now.
func revokeFrom(t *testing.T, d *Daemon, key string) daemonrpc.Response {
	t.Helper()
	server, client := net.Pipe()
	defer func() { _ = server.Close(); _ = client.Close() }()
	return d.dispatchAs(daemonrpc.Request{
		Method: daemonrpc.MethodSessionRevoke,
		Params: mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}),
	}, localCallerFor(server))
}

func revokedCount(t *testing.T, d *Daemon, key string) int {
	t.Helper()
	sess, err := d.store.GetSession(key)
	if err != nil {
		t.Fatal(err)
	}
	return len(sess.HeartbeatRevoked)
}

func TestRevokeIsRefusedFromInsideMarvel(t *testing.T) {
	self := os.Getpid()
	reused := proc(100, 1, 10)
	reused.started = "test:another"
	for _, tc := range []struct {
		name  string
		host  fakeHost
		procs []procInfo
		class string
		why   string
		own   bool // the seat asks for its own token
	}{
		{
			name:  "a seat",
			host:  fakeHost{peer: 300},
			procs: []procInfo{proc(100, 1, 10), proc(300, 100, 30)},
			class: "seat",
		},
		{
			name:  "a seat revoking itself",
			host:  fakeHost{peer: 300},
			procs: []procInfo{proc(100, 1, 10), proc(300, 100, 30)},
			class: "seat",
			own:   true,
		},
		{
			name:  "a detached process",
			host:  fakeHost{peer: 300, marker: "ws/squad-coder-g1-0"},
			procs: []procInfo{proc(300, 1, 30)},
			class: "detached",
		},
		{
			name:  "a child of the daemon",
			host:  fakeHost{peer: 300},
			procs: []procInfo{proc(self, 1, 10), proc(300, self, 30)},
			class: "daemon-child",
		},
		{
			name:  "a caller that cannot be read",
			host:  fakeHost{peer: 300, peerErr: errors.New("peer gone")},
			class: "unknown",
			why:   "peer pid unreadable",
		},
		{
			name:  "a pane whose process is not the recorded one",
			host:  fakeHost{peer: 300},
			procs: []procInfo{reused, proc(300, 100, 30)},
			class: "unknown",
			why:   "not the one recorded",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, seat := paneDaemon(t, "%1")
			key, token := registerSession(t, d, "agent-0", true)
			if tc.own {
				key = seat
			}
			h := tc.host
			h.install(t, tc.procs...)
			logged := captureLog(t)

			resp := revokeFrom(t, d, key)

			if resp.Error == "" {
				t.Errorf("revoke from %s was served, want a refusal", tc.name)
			}
			if !strings.Contains(resp.Error, "plain terminal") {
				t.Errorf("refusal = %q, want it to say to run from a plain terminal", resp.Error)
			}
			if !strings.Contains(resp.Error, tc.why) {
				t.Errorf("refusal = %q, want the reason %q", resp.Error, tc.why)
			}
			if !strings.Contains(logged.String(), "revoke refused: class="+tc.class) {
				t.Errorf("log = %q, want a refusal naming class %s", logged.String(), tc.class)
			}
			if n := revokedCount(t, d, key); n != 0 {
				t.Errorf("revoked on the record = %d after a refusal, want 0", n)
			}
			if n := ringKinds(d, events.KindHeartbeatRevokeIssued); n != 0 {
				t.Errorf("revoke issued events = %d after a refusal, want 0", n)
			}
			if !tc.own {
				if resp := beatAs(t, d, key, token); resp.Error != "" {
					t.Errorf("beat after a refused revoke = %q, want the token still good", resp.Error)
				}
			}
			if len(h.lines) != 1 {
				t.Fatalf("caller record lines = %q, want exactly one", h.lines)
			}
			wantField(t, fields(h.lines[0]), "class", tc.class)
		})
	}
}

func TestRevokeIsServedFromOutsideAndOverTheTunnel(t *testing.T) {
	t.Run("outside every pane", func(t *testing.T) {
		d, _ := paneDaemon(t, "%1")
		key, _ := registerSession(t, d, "agent-0", true)
		h := &fakeHost{peer: 300}
		h.install(t, proc(100, 1, 10), proc(300, 1, 30))

		if resp := revokeFrom(t, d, key); resp.Error != "" {
			t.Fatalf("revoke from outside = %q, want it served", resp.Error)
		}
		if n := revokedCount(t, d, key); n != 1 {
			t.Errorf("revoked on the record = %d, want 1", n)
		}
	})
	t.Run("an admin key over the tunnel", func(t *testing.T) {
		d, _ := paneDaemon(t, "%1")
		key, _ := registerSession(t, d, "agent-0", true)

		resp := d.dispatchAs(daemonrpc.Request{
			Method: daemonrpc.MethodSessionRevoke,
			Params: mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}),
		}, caller{scope: ScopeAdmin, fingerprint: "SHA256:abc"})

		if resp.Error != "" {
			t.Fatalf("revoke over the tunnel = %q, want it served", resp.Error)
		}
		if n := revokedCount(t, d, key); n != 1 {
			t.Errorf("revoked on the record = %d, want 1", n)
		}
	})
}

// A call the daemon could not class, or could not write a caller line for, is
// refused.
func TestRevokeIsRefusedWithoutACallerRecord(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(d *Daemon) (caller, func())
	}{
		{
			name:  "a local caller whose process was not read",
			setup: func(*Daemon) (caller, func()) { return localCaller(), func() {} },
		},
		{
			name: "a panic while classing",
			setup: func(d *Daemon) (caller, func()) {
				store := d.store
				d.store = nil
				return localCaller(), func() { d.store = store }
			},
		},
		{
			name: "a panic writing the line of a caller classed outside",
			setup: func(*Daemon) (caller, func()) {
				probe.line = func(string) { panic("line") }
				server, client := net.Pipe()
				c := localCallerFor(server)
				return c, func() { _ = server.Close(); _ = client.Close() }
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := paneDaemon(t, "%1")
			key, _ := registerSession(t, d, "agent-0", true)
			h := &fakeHost{peer: 300}
			h.install(t, proc(100, 1, 10), proc(300, 1, 30))
			c, restore := tc.setup(d)

			resp := d.dispatchAs(daemonrpc.Request{
				Method: daemonrpc.MethodSessionRevoke,
				Params: mustMarshal(t, daemonrpc.SessionRevokeParams{SessionKey: key}),
			}, c)
			restore()

			if !strings.Contains(resp.Error, "session revoke is refused") {
				t.Errorf("answer = %q, want a refusal", resp.Error)
			}
			if n := revokedCount(t, d, key); n != 0 {
				t.Errorf("revoked on the record = %d, want 0", n)
			}
			if n := ringKinds(d, events.KindHeartbeatRevokeIssued); n != 0 {
				t.Errorf("revoke issued events = %d, want 0", n)
			}
		})
	}
}

func TestACallerNeverClassedIsRefused(t *testing.T) {
	if got := revokeRefusal(localCaller()); !strings.Contains(got, "no caller record for this call") {
		t.Errorf("refusal = %q, want it to say there is no caller record", got)
	}
}
