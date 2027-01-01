package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/procargs"
)

// The caller record: for a local call that changes state, one log line says
// which process tree it came from. Nothing here refuses a call. The tests
// replace the package probe, so none of them is parallel.

// fakeHost is a process table the probe reads instead of the host's.
type fakeHost struct {
	peer    int
	peerErr error
	procs   map[int]procInfo
	marker  string
	lines   []string
}

var hostEpoch = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

// proc is a process that started age seconds after hostEpoch.
func proc(pid, ppid, age int) procInfo {
	return procInfo{
		pid: pid, ppid: ppid, start: hostEpoch.Add(time.Duration(age) * time.Second),
		started: startedOf(pid), mark: time.Duration(age) * time.Second,
	}
}

// startedOf is the start a session records for the first process at pid.
func startedOf(pid int) string { return fmt.Sprintf("test:%d", pid) }

func (h *fakeHost) install(t *testing.T, procs ...procInfo) {
	t.Helper()
	h.procs = map[int]procInfo{1: proc(1, 0, 0)}
	for _, p := range procs {
		h.procs[p.pid] = p
	}
	old := probe
	t.Cleanup(func() { probe = old })
	probe = peerProbe{
		pid: func(net.Conn) (int, error) { return h.peer, h.peerErr },
		proc: func(pid int) (procInfo, error) {
			p, ok := h.procs[pid]
			if !ok {
				return procInfo{}, errors.New("no such process")
			}
			return p, nil
		},
		marker: func(int) (procargs.Marker, error) { return procargs.Marker{Session: h.marker}, nil },
		line:   func(s string) { h.lines = append(h.lines, s) },
		now:    func() time.Duration { return time.Hour },
	}
}

// localCall makes one call as a local caller accepted now.
// The call is a delete with unreadable params: a recorded method that changes
// nothing and always answers the same.
func localCall(d *Daemon) daemonrpc.Response {
	server, client := net.Pipe()
	defer func() { _ = server.Close(); _ = client.Close() }()
	return d.dispatchAs(daemonrpc.Request{Method: "delete", Params: json.RawMessage(`[]`)}, localCallerFor(server))
}

// paneDaemon holds one running session whose pane process is pid 100.
func paneDaemon(t *testing.T, paneID string) (*Daemon, string) {
	t.Helper()
	d := newHandlerDaemon(t)
	sess := &api.Session{
		Name: "squad-coder-g1-0", Workspace: "ws", Team: "squad", Role: "coder",
		State: api.SessionRunning, PID: 100, PanePIDStart: startedOf(100), PaneID: paneID, CreatedAt: hostEpoch,
	}
	if err := d.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	return d, sess.Key()
}

// fields splits a record line into its name=value fields. A name that appears
// twice keeps both values, so a forged field is seen.
func fields(line string) map[string][]string {
	out := map[string][]string{}
	for _, f := range strings.Fields(line) {
		if name, value, ok := strings.Cut(f, "="); ok {
			out[name] = append(out[name], strings.Trim(value, `"`))
		}
	}
	return out
}

// oneLine is the single record line a call wrote.
func oneLine(t *testing.T, h *fakeHost) map[string][]string {
	t.Helper()
	if len(h.lines) != 1 {
		t.Fatalf("caller record lines = %q, want exactly one", h.lines)
	}
	return fields(h.lines[0])
}

func wantField(t *testing.T, f map[string][]string, name, value string) {
	t.Helper()
	if got := f[name]; len(got) != 1 || got[0] != value {
		t.Errorf("record field %s = %q, want %q", name, got, value)
	}
}

// 1. A grandchild of a pane process is recorded as that seat.
func TestCallerRecordNamesTheSeatOfAPaneGrandchild(t *testing.T) {
	d, key := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	caller := proc(300, 200, 30)
	caller.tty = "ttys003"
	h.install(t, proc(100, 1, 10), proc(200, 100, 20), caller)

	localCall(d)

	f := oneLine(t, h)
	wantField(t, f, "method", "delete")
	wantField(t, f, "class", "seat")
	wantField(t, f, "session", key)
	wantField(t, f, "pid", "300")
	wantField(t, f, "tty", "ttys003")
}

// 2. A parent that started after its child is a reused pid: the chain is not
// trusted, and no seat is named.
func TestCallerRecordDoesNotTrustAYoungerParent(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(200, 100, 40), proc(300, 200, 30))

	localCall(d)

	f := oneLine(t, h)
	wantField(t, f, "class", "unknown")
	if len(f["session"]) != 0 {
		t.Errorf("unknown caller named a session: %q", f["session"])
	}
}

// 3. A session that no longer holds a pane matches nothing, even though its
// recorded pid is still in the chain.
func TestCallerRecordSkipsASessionWithNoPane(t *testing.T) {
	d, _ := paneDaemon(t, "")
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(300, 100, 30))

	localCall(d)

	f := oneLine(t, h)
	wantField(t, f, "class", "outside")
	if len(f["session"]) != 0 {
		t.Errorf("a session with no pane was named: %q", f["session"])
	}
}

// 4. A caller with no pane above it is detached when it carries the marker and
// outside when it does not. Neither is ever called the operator.
func TestCallerRecordSeparatesDetachedFromOutside(t *testing.T) {
	for _, tc := range []struct{ name, marker, class string }{
		{"marker", "ws/squad-coder-g1-0", "detached"},
		{"no marker", "", "outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := paneDaemon(t, "%1")
			h := &fakeHost{peer: 300, marker: tc.marker}
			h.install(t, proc(100, 1, 10), proc(300, 1, 30))

			localCall(d)

			f := oneLine(t, h)
			wantField(t, f, "class", tc.class)
			wantField(t, f, "tty", "none")
			if tc.marker != "" {
				wantField(t, f, "claim", tc.marker)
			}
			if strings.Contains(h.lines[0], "operator") {
				t.Errorf("record calls a caller the operator: %q", h.lines[0])
			}
		})
	}
}

// 5. A peer pid that cannot be read is recorded as unknown, and the answer is
// the one the call gets when it can be read.
func TestCallerRecordUnreadPeerIsUnknownAndAnswersTheSame(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	read := localCall(d)

	h.lines, h.peerErr = nil, errors.New("peer gone")
	unread := localCall(d)

	if !reflect.DeepEqual(read, unread) {
		t.Errorf("response with an unread peer = %+v, want %+v", unread, read)
	}
	f := oneLine(t, h)
	wantField(t, f, "class", "unknown")
	if len(f["reason"]) == 0 {
		t.Errorf("unknown record gives no reason: %q", h.lines[0])
	}
}

// 6. A panic in the reader or in the recorder does not change the answer.
func TestCallerRecordPanicStillServesTheRequest(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	want := localCall(d)

	t.Run("reader", func(t *testing.T) {
		h.lines = nil
		read := probe.proc
		defer func() { probe.proc = read }()
		probe.proc = func(int) (procInfo, error) { panic("reader") }

		var got daemonrpc.Response
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("the reader's panic reached the caller: %v", r)
				}
			}()
			got = localCall(d)
		}()

		if !reflect.DeepEqual(got, want) {
			t.Errorf("response = %+v, want %+v", got, want)
		}
		wantField(t, oneLine(t, h), "class", "unknown")
	})
	t.Run("recorder", func(t *testing.T) {
		write := probe.line
		defer func() { probe.line = write }()
		called := false
		probe.line = func(string) { called = true; panic("recorder") }

		got := localCall(d)

		if !called {
			t.Error("the recorder was never reached")
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("response = %+v, want %+v", got, want)
		}
	})
}

// 7. Every method, as every class of local caller, gets the permission answer
// it gets today: the record refuses nothing.
func TestCallerRecordChangesNoPermission(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	own := os.Getpid()
	for _, tc := range []struct {
		class  string
		procs  []procInfo
		marker string
		err    error
	}{
		{class: "seat", procs: []procInfo{proc(100, 1, 10), proc(300, 100, 30)}},
		{class: "daemon-child", procs: []procInfo{proc(own, 1, 10), proc(300, own, 30)}},
		{class: "detached", procs: []procInfo{proc(300, 1, 30)}, marker: "ws/gone"},
		{class: "outside", procs: []procInfo{proc(300, 1, 30)}},
		{class: "unknown", err: errors.New("peer gone")},
	} {
		t.Run(tc.class, func(t *testing.T) {
			h := &fakeHost{peer: 300, marker: tc.marker, peerErr: tc.err}
			h.install(t, tc.procs...)
			localCall(d)
			wantField(t, oneLine(t, h), "class", tc.class)

			server, client := net.Pipe()
			defer func() { _ = server.Close(); _ = client.Close() }()
			c := localCallerFor(server)
			for method := range methodTable {
				resp, refused := d.scopeRefusal(daemonrpc.Request{Method: method}, c)
				if refused {
					t.Errorf("%s refused for a %s caller: %s", method, tc.class, resp.Error)
				}
			}
		})
	}
	t.Run("tunnel", func(t *testing.T) {
		h := &fakeHost{}
		h.install(t)
		d.dispatchAs(daemonrpc.Request{Method: "delete", Params: json.RawMessage(`[]`)},
			caller{scope: ScopeAdmin, fingerprint: "SHA256:abc"})
		f := oneLine(t, h)
		wantField(t, f, "class", "tunnel")
		wantField(t, f, "key", "SHA256:abc")
	})
}

// 8. Every method states whether it is recorded, so a new one cannot be added
// without deciding.
func TestEveryMethodDecidesWhetherItIsRecorded(t *testing.T) {
	for name, spec := range methodTable {
		if spec.Record != recordYes && spec.Record != recordNo {
			t.Errorf("%s states no decision on Record", name)
		}
	}
	for _, name := range []string{
		"apply", "delete", "scale", "run", "reap", "shift", "stop", "inject",
		"suspend", "resume", "exposure.void", "credential.put", "credential.delete",
		"credential.reveal", "bus.audit",
	} {
		if methodTable[name].Record != recordYes {
			t.Errorf("%s changes state or reveals, and is not recorded", name)
		}
	}
	for _, name := range []string{"get", "describe", "version", "events", "daemon.status"} {
		if spec, ok := methodTable[name]; ok && spec.Record != recordNo {
			t.Errorf("%s only reads, and is not marked recordNo", name)
		}
	}
}

// 9. A marker that looks like record fields cannot add one.
func TestCallerRecordMarkerCannotForgeAField(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300, marker: `x" session=ws/forged class=seat method=get`}
	h.install(t, proc(300, 1, 30))

	localCall(d)

	f := oneLine(t, h)
	wantField(t, f, "class", "detached")
	wantField(t, f, "method", "delete")
	if len(f["session"]) != 0 {
		t.Errorf("the marker added a session field: %q", h.lines[0])
	}
}
