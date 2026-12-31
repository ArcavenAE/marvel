package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// pipeRWC feeds handleRWC a fixed request and captures what it writes.
type pipeRWC struct {
	in  *bytes.Reader
	out bytes.Buffer
}

func newPipeRWC(request string) *pipeRWC {
	return &pipeRWC{in: bytes.NewReader([]byte(request))}
}

func (p *pipeRWC) Read(b []byte) (int, error)  { return p.in.Read(b) }
func (p *pipeRWC) Write(b []byte) (int, error) { return p.out.Write(b) }
func (p *pipeRWC) Close() error                { return nil }

var _ io.ReadWriteCloser = (*pipeRWC)(nil)

// serve runs one request through the daemon's write path and decodes the
// reply the way a client would. A bare &Daemon is enough: the methods
// exercised here answer before touching the store or the tmux driver, so
// the test does not need a real daemon or a tmux binary.
func serve(t *testing.T, home, request string) daemonrpc.Response {
	t.Helper()
	rwc := newPipeRWC(request)
	d := &Daemon{home: home}
	d.handleRWC(rwc)

	var resp daemonrpc.Response
	if err := json.Unmarshal(rwc.out.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rwc.out.String(), err)
	}
	return resp
}

// The field has to reach the client on the wire, not merely exist on the
// struct: it is stamped on the write path, so any method gets it.
func TestResponseCarriesDaemonHome(t *testing.T) {
	t.Parallel()

	const home = "/Users/op/.marvel"

	tests := []struct {
		name    string
		request string
	}{
		{
			name:    "dispatched method",
			request: `{"method":"nosuchmethod"}`,
		},
		{
			// The decode-error reply is written before dispatch, and it
			// is worth attributing too: a malformed request answered by
			// the wrong daemon is the same diagnostic problem.
			name:    "undecodable request",
			request: `{not json`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resp := serve(t, home, tt.request)
			if resp.Error == "" {
				t.Fatal("expected an error reply from this fixture")
			}
			if resp.DaemonHome != home {
				t.Errorf("daemon_home: want %q, got %q", home, resp.DaemonHome)
			}
		})
	}
}

// A daemon that cannot resolve its home omits the field rather than
// reporting an empty string, which is what keeps an old client's parse
// identical and gives a new client something unambiguous to skip.
func TestUnresolvedHomeOmitsField(t *testing.T) {
	t.Parallel()

	rwc := newPipeRWC(`{"method":"nosuchmethod"}`)
	d := &Daemon{}
	d.handleRWC(rwc)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rwc.out.Bytes(), &raw); err != nil {
		t.Fatalf("decode response %q: %v", rwc.out.String(), err)
	}
	if _, ok := raw["daemon_home"]; ok {
		t.Errorf("expected daemon_home to be omitted, got %s", rwc.out.String())
	}
}

// Wire compatibility, both directions. No version field and no handshake
// ship with this change, so the envelope has to stay readable by clients
// and daemons that predate the field.
func TestEnvelopeWireCompatibility(t *testing.T) {
	t.Parallel()

	t.Run("old client ignores the new field", func(t *testing.T) {
		t.Parallel()
		// The envelope as it was before this change.
		type oldResponse struct {
			Result json.RawMessage `json:"result,omitempty"`
			Error  string          `json:"error,omitempty"`
		}
		wire, err := json.Marshal(daemonrpc.Response{
			Result:     json.RawMessage(`{"status":"ok"}`),
			DaemonHome: "/Users/op/.marvel",
		})
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		var old oldResponse
		if err := json.Unmarshal(wire, &old); err != nil {
			t.Fatalf("old client failed to parse %s: %v", wire, err)
		}
		if string(old.Result) != `{"status":"ok"}` {
			t.Errorf("result: got %s", old.Result)
		}
	})

	t.Run("new client tolerates a daemon without the field", func(t *testing.T) {
		t.Parallel()
		var resp daemonrpc.Response
		if err := json.Unmarshal([]byte(`{"result":{"status":"ok"}}`), &resp); err != nil {
			t.Fatalf("parse old daemon reply: %v", err)
		}
		if resp.DaemonHome != "" {
			t.Errorf("daemon_home: want empty, got %q", resp.DaemonHome)
		}
	})
}

// serveRaw runs one request through d's write path and decodes the reply as
// bare JSON, so a test can tell an absent key from an empty one.
func serveRaw(t *testing.T, d *Daemon, request string) map[string]any {
	t.Helper()
	rwc := newPipeRWC(request)
	d.handleRWC(rwc)
	var reply map[string]any
	if err := json.Unmarshal(rwc.out.Bytes(), &reply); err != nil {
		t.Fatalf("decode response %q: %v", rwc.out.String(), err)
	}
	return reply
}

// The name is read on each reply, so a renamed computer is not reported under
// its old name, and it is cut short before it leaves the daemon.
func TestResponseCarriesLiveDaemonHost(t *testing.T) {
	t.Parallel()
	names := []string{"One.example", "two"}
	d := &Daemon{home: "/h"}
	d.readHostName = func() (string, error) {
		name := names[0]
		names = names[1:]
		return name, nil
	}
	for _, want := range []string{"one", "two"} {
		reply := serveRaw(t, d, `{"method":"version"}`)
		if got := reply["daemon_host"]; got != want {
			t.Errorf("daemon_host = %v, want %q", got, want)
		}
	}
}

// A failed read sends no name and does not fail the request.
func TestResponseOmitsHostWhenTheReadFails(t *testing.T) {
	t.Parallel()
	d := &Daemon{home: "/h"}
	d.readHostName = func() (string, error) { return "box-one", nil }
	if got := serveRaw(t, d, `{"method":"version"}`)["daemon_host"]; got != "box-one" {
		t.Fatalf("control: daemon_host = %v, want %q", got, "box-one")
	}
	d.readHostName = func() (string, error) { return "stale", errors.New("no name") }
	reply := serveRaw(t, d, `{"method":"version"}`)
	if got, ok := reply["daemon_host"]; ok {
		t.Errorf("daemon_host = %v after a failed read, want no key", got)
	}
	if got, ok := reply["error"]; ok {
		t.Errorf("error = %v after a failed read, want none", got)
	}
}

// The other two tests inject the reader, so this one holds that a daemon built
// for use has one.
func TestNewReadsTheHostName(t *testing.T) {
	skipIfNoTmux(t)
	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	if d.readHostName == nil {
		t.Error("New built a daemon with no host name reader")
	}
	if d.readBootID == nil {
		t.Error("New built a daemon with no boot id reader")
	}
}

// host.vitals carries the identity the client groups by: the hashed boot id
// with the pid and start time version reports. A failed read sends none, and
// is tried again on the next request.
func TestHostVitalsReplyCarriesIdentity(t *testing.T) {
	t.Parallel()
	reads := []string{"", "cafe", "later"}
	d := &Daemon{home: "/h", startedAt: sampleTime}
	d.readBootID = func() string {
		id := reads[0]
		reads = reads[1:]
		return id
	}
	identity := func() any {
		result, _ := serveRaw(t, d, `{"method":"host.vitals"}`)["result"].(map[string]any)
		return result["identity"]
	}
	if got := identity(); got != nil {
		t.Errorf("identity = %v after a failed read, want none", got)
	}
	for range 2 {
		got, _ := identity().(map[string]any)
		if got["boot_id_hash"] != "cafe" || got["pid"] != float64(os.Getpid()) || got["started_at"] != "2026-01-02T03:04:05Z" {
			t.Errorf("identity = %v, want the first good read, this pid and the start time", got)
		}
	}
}
