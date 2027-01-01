package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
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

// shippedLine is the writer the daemon ships, kept before any test replaces it.
var shippedLine = probe.line

// callAs makes the same recorded call as localCall, as caller c.
func callAs(d *Daemon, c caller) {
	d.dispatchAs(daemonrpc.Request{Method: "delete", Params: json.RawMessage(`[]`)}, c)
}

// pipeCaller is a local caller accepted now.
func pipeCaller(t *testing.T) caller {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = client.Close() })
	return localCallerFor(server)
}

// oneMethod serves a single test method through the recorded table.
func oneMethod(t *testing.T, decision recordDecision, handle func(json.RawMessage) daemonrpc.Response) string {
	t.Helper()
	const name = "test.caller-record"
	old := methodTable
	t.Cleanup(func() { methodTable = old })
	methodTable = map[string]methodSpec{name: {
		Handle: func(_ *Daemon, p json.RawMessage, _ caller) daemonrpc.Response { return handle(p) },
		Record: decision,
	}}
	recordMethods()
	return name
}

// The writer the daemon ships puts the line in the daemon's log.
func TestCallerRecordShippedLineReachesTheLog(t *testing.T) {
	d, key := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(300, 100, 30))
	probe.line = shippedLine
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)

	localCall(d)

	if got := strings.Count(out.String(), "session="+key); got != 1 {
		t.Errorf("the log names the session %d times, want once:\n%s", got, out.String())
	}
}

// The line is written before the handler runs, so a call that panics or never
// returns is still recorded.
func TestCallerRecordIsWrittenBeforeTheHandler(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	atHandler := -1
	name := oneMethod(t, recordYes, func(json.RawMessage) daemonrpc.Response {
		atHandler = len(h.lines)
		return daemonrpc.Response{}
	})

	d.dispatchAs(daemonrpc.Request{Method: name}, pipeCaller(t))

	if atHandler != 1 {
		t.Errorf("lines written when the handler started = %d, want 1", atHandler)
	}
}

// A method marked recordNo writes nothing.
func TestCallerRecordSkipsAMethodMarkedNo(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	served := false
	name := oneMethod(t, recordNo, func(json.RawMessage) daemonrpc.Response {
		served = true
		return daemonrpc.Response{}
	})

	d.dispatchAs(daemonrpc.Request{Method: name}, pipeCaller(t))

	if !served {
		t.Error("the method was not served")
	}
	if len(h.lines) != 0 {
		t.Errorf("a recordNo method wrote %q", h.lines)
	}
}

// No argument of the call reaches the line or the log.
func TestCallerRecordHoldsNoArgumentValue(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	name := oneMethod(t, recordYes, func(json.RawMessage) daemonrpc.Response { return daemonrpc.Response{} })

	d.dispatchAs(daemonrpc.Request{
		Method: name,
		Params: json.RawMessage(`{"token":"tok-gate-1","value":"val-gate-2","name":"arg-gate-3"}`),
	}, pipeCaller(t))

	oneLine(t, h)
	written := strings.Join(h.lines, "\n") + out.String()
	for _, leak := range []string{"tok-gate-1", "val-gate-2", "arg-gate-3"} {
		if strings.Contains(written, leak) {
			t.Errorf("the record holds the argument value %q:\n%s", leak, written)
		}
	}
}

// The nearest match in the chain decides the class.
func TestCallerRecordNearestMatchWins(t *testing.T) {
	own := os.Getpid()
	for _, tc := range []struct {
		name, class, session string
		procs                []procInfo
	}{
		{"a seat inside a seat", "seat", "ws/inner", []procInfo{proc(100, 1, 10), proc(200, 100, 20), proc(300, 200, 30)}},
		{"a daemon started inside a seat", "daemon-child", "", []procInfo{proc(100, 1, 10), proc(own, 100, 20), proc(300, own, 30)}},
		{"a pane below the daemon", "seat", "ws/inner", []procInfo{proc(own, 1, 10), proc(200, own, 20), proc(300, 200, 30)}},
		{"a parent with the same start time", "seat", "ws/inner", []procInfo{proc(200, 1, 30), proc(300, 200, 30)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := paneDaemon(t, "%1")
			if err := d.store.CreateSession(&api.Session{
				Name: "inner", Workspace: "ws", Team: "squad", Role: "coder",
				State: api.SessionRunning, PID: 200, PanePIDStart: startedOf(200), PaneID: "%2", CreatedAt: hostEpoch,
			}); err != nil {
				t.Fatal(err)
			}
			h := &fakeHost{peer: 300}
			h.install(t, tc.procs...)

			localCall(d)

			f := oneLine(t, h)
			wantField(t, f, "class", tc.class)
			if tc.session != "" {
				wantField(t, f, "session", tc.session)
			} else if len(f["session"]) != 0 {
				t.Errorf("session = %q, want none", f["session"])
			}
		})
	}
}

// A chain that does not reach pid 1 is unknown with a reason, never outside.
func TestCallerRecordBrokenChainIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		procs []procInfo
	}{
		{"a parent that cannot be read", []procInfo{proc(300, 200, 30)}},
		{"parents that form a loop", []procInfo{proc(300, 200, 30), proc(200, 300, 30)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := paneDaemon(t, "%1")
			h := &fakeHost{peer: 300}
			h.install(t, tc.procs...)
			read, reads := probe.proc, 0
			probe.proc = func(pid int) (procInfo, error) {
				if reads++; reads > 10000 {
					t.Error("the walk did not stop")
					return procInfo{}, errors.New("stopped by the test")
				}
				return read(pid)
			}

			localCall(d)

			f := oneLine(t, h)
			wantField(t, f, "class", "unknown")
			if len(f["reason"]) == 0 {
				t.Errorf("unknown record gives no reason: %q", h.lines[0])
			}
		})
	}
	t.Run("a local caller that was never read", func(t *testing.T) {
		d, _ := paneDaemon(t, "%1")
		h := &fakeHost{}
		h.install(t)
		callAs(d, localCaller())
		wantField(t, oneLine(t, h), "class", "unknown")
	})
}

// The chain is the one read at accept, not one read again when the line is
// written, when the caller may have gone and its pid been used again.
func TestCallerRecordUsesTheChainReadAtAccept(t *testing.T) {
	d, key := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(300, 100, 30))
	c := pipeCaller(t)
	h.procs[300] = proc(300, 1, 90)

	callAs(d, c)

	f := oneLine(t, h)
	wantField(t, f, "class", "seat")
	wantField(t, f, "session", key)
}

// The line shows the caller's start time and the pane's: a different start
// gives a different line. No format is pinned.
func TestCallerRecordShowsStartTimes(t *testing.T) {
	line := func(pane, self int) string {
		d, _ := paneDaemon(t, "%1")
		h := &fakeHost{peer: 300}
		h.install(t, proc(100, 1, pane), proc(300, 100, self))
		localCall(d)
		oneLine(t, h)
		return h.lines[0]
	}
	base := line(10, 300)
	if line(10, 300) != base {
		t.Fatal("the same caller gives two different lines")
	}
	if line(10, 400) == base {
		t.Errorf("the caller's start time is not in the line: %q", base)
	}
	if line(70, 300) == base {
		t.Errorf("the pane's start time is not in the line: %q", base)
	}
}

// Every class of local caller gets the same answer from a recorded method, not
// only the same permission check.
func TestCallerRecordAnswersEveryClassTheSame(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	own := os.Getpid()
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	want := localCall(d)
	for _, tc := range []struct {
		class, marker string
		procs         []procInfo
	}{
		{"seat", "", []procInfo{proc(100, 1, 10), proc(300, 100, 30)}},
		{"daemon-child", "", []procInfo{proc(own, 1, 10), proc(300, own, 30)}},
		{"detached", "ws/gone", []procInfo{proc(300, 1, 30)}},
	} {
		h := &fakeHost{peer: 300, marker: tc.marker}
		h.install(t, tc.procs...)
		got := localCall(d)
		wantField(t, oneLine(t, h), "class", tc.class)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("response for a %s caller = %+v, want %+v", tc.class, got, want)
		}
	}
}

// A panic in any part of the reader is held, not only one in the process read.
func TestCallerRecordHoldsAPanicInEachRead(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	for name, breakIt := range map[string]func(){
		"peer pid": func() { probe.pid = func(net.Conn) (int, error) { panic("pid") } },
		"marker":   func() { probe.marker = func(int) (procargs.Marker, error) { panic("marker") } },
	} {
		t.Run(name, func(t *testing.T) {
			h := &fakeHost{peer: 300}
			h.install(t, proc(300, 1, 30))
			want := localCall(d)
			breakIt()
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("the reader's panic reached the caller: %v", r)
				}
			}()
			h.lines = nil
			if got := localCall(d); !reflect.DeepEqual(got, want) {
				t.Errorf("response = %+v, want %+v", got, want)
			}
			wantField(t, oneLine(t, h), "class", "unknown")
		})
	}
}

// The decisions the first table test leaves open: every other method that
// changes state is recorded, and the three periodic reports are not.
func TestEveryMethodDecidesForEachStateChange(t *testing.T) {
	for want, names := range map[recordDecision][]string{
		recordYes: {
			"converge", "reexec", "reset-health", "exposure.add", "exposure.end",
			"handoff.put", "run.sandboxed", "file.put", "bus.leaf.connect", "bus.leaf.disconnect",
			"team.hibernate", "team.wake", "failover.hold", "failover.release", "failover.clear",
		},
		recordNo: {"heartbeat", "bus.beat", "account.limits", "events.watch"},
	} {
		for _, name := range names {
			spec, ok := methodTable[name]
			if !ok {
				t.Errorf("%s is not in the method table", name)
			}
			if spec.Record != want {
				t.Errorf("%s: Record = %d, want %d", name, spec.Record, want)
			}
		}
	}
}

// The shipped reader's start time is the process's real one.
func TestTracePeerStartTimeIsReal(t *testing.T) {
	got := tracePeer(unixPair(t))
	if len(got.chain) == 0 {
		t.Fatalf("no chain read: %s", got.why)
	}
	if age := time.Since(got.chain[0].start); age < -5*time.Second || age > time.Hour {
		t.Errorf("this process started %v ago by the reader, want under an hour", age)
	}
}
