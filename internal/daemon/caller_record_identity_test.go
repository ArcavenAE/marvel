package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/childproof"
	"github.com/arcavenae/marvel/internal/procargs"
)

// A seat is named only where the process is shown to be the one recorded, and a
// caller is called detached or outside only where that can be told.

// wantUnknown checks for an unknown line that gives the reason and names no
// session.
func wantUnknown(t *testing.T, h *fakeHost, reason string) {
	t.Helper()
	f := oneLine(t, h)
	wantField(t, f, "class", "unknown")
	if !strings.Contains(h.lines[0], `reason="`+reason+`"`) {
		t.Errorf("line = %q, want the reason %q", h.lines[0], reason)
	}
	if len(f["session"]) != 0 {
		t.Errorf("an unknown caller named a session: %q", f["session"])
	}
}

// The pane's pid now belongs to a process that started at another time.
func TestCallerRecordDoesNotNameASeatForAReusedPanePID(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	pane := proc(100, 1, 20)
	pane.started = "test:later"
	h.install(t, pane, proc(300, 100, 30))

	localCall(d)

	wantUnknown(t, h, "a pane's process is not the one recorded")
}

// A row stored before the start was recorded matches nothing by pid alone.
func TestCallerRecordNeedsARecordedPaneStart(t *testing.T) {
	d, key := paneDaemon(t, "%1")
	if err := d.store.UpdateSession(key, func(s *api.Session) error {
		s.PanePIDStart = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(300, 100, 30))

	localCall(d)

	wantUnknown(t, h, "a pane's process is not the one recorded")
}

// A stale row that holds the same pid does not hide the row that matches.
func TestCallerRecordPicksTheRowWhoseStartMatches(t *testing.T) {
	d, key := paneDaemon(t, "%1")
	for _, name := range []string{"stale-a", "stale-b", "stale-c", "stale-d"} {
		if err := d.store.CreateSession(&api.Session{
			Name: name, Workspace: "ws", Team: "squad", Role: "coder",
			State: api.SessionRunning, PID: 100, PanePIDStart: "test:old", PaneID: "%9", CreatedAt: hostEpoch,
		}); err != nil {
			t.Fatal(err)
		}
	}
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(300, 100, 30))

	for range 20 {
		h.lines = nil
		localCall(d)
		wantField(t, oneLine(t, h), "session", key)
	}
}

// A session whose pane pid is not saved yet, or could not be read, cannot be
// matched, so its own seat is not called detached.
func TestCallerRecordUnknownWhileTheClaimedSessionHasNoPID(t *testing.T) {
	for _, tc := range []struct{ name, paneID string }{
		{"before the pid is saved", ""},
		{"after a failed pid read", "%1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, key := paneDaemon(t, tc.paneID)
			if err := d.store.UpdateSession(key, func(s *api.Session) error {
				s.PID, s.PanePIDStart = 0, ""
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			h := &fakeHost{peer: 300, marker: "squad-coder-g1-0"}
			h.install(t, proc(100, 1, 10), proc(300, 100, 30))

			localCall(d)

			wantUnknown(t, h, "a session's pane pid is not recorded")
			wantField(t, oneLine(t, h), "claim", "squad-coder-g1-0")

			for claim, class := range map[string]string{"": "outside", "another-seat": "detached"} {
				h.lines, h.marker = nil, claim
				localCall(d)
				wantField(t, oneLine(t, h), "class", class)
			}
		})
	}
}

// A claim that was read stays on an unknown line.
func TestCallerRecordUnknownKeepsTheClaim(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300, marker: "some-seat"}
	h.install(t, proc(100, 1, 40), proc(300, 100, 30))

	localCall(d)

	f := oneLine(t, h)
	wantField(t, f, "class", "unknown")
	wantField(t, f, "claim", "some-seat")
}

// A first process that started after the connection was accepted is a pid used
// again.
func TestCallerRecordDoesNotTrustAProcessYoungerThanItsConnection(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(300, 100, 7200))

	localCall(d)

	wantUnknown(t, h, "caller started after the connection")

	// The accept is read before any process, or a pid used again during the
	// walk would pass.
	var order []string
	now, read := probe.now, probe.proc
	probe.now = func() time.Duration { order = append(order, "now"); return now() }
	probe.proc = func(pid int) (procInfo, error) { order = append(order, "proc"); return read(pid) }
	localCall(d)
	if len(order) == 0 || order[0] != "now" {
		t.Errorf("reads = %q, want the accept moment first", order)
	}
}

// An environment that came back empty is not one without a marker.
func TestCallerRecordEmptyEnvironmentIsUnknown(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	probe.marker = func(int) (procargs.Marker, error) { return procargs.Marker{}, procargs.ErrEnvEmpty }

	localCall(d)

	wantUnknown(t, h, "environment empty")

	// A pane above the caller still answers.
	h.lines = nil
	h.install(t, proc(100, 1, 10), proc(300, 100, 30))
	probe.marker = func(int) (procargs.Marker, error) { return procargs.Marker{}, procargs.ErrEnvEmpty }
	localCall(d)
	wantField(t, oneLine(t, h), "class", "seat")
}

// The reads that return a pane's output, the daemon's log or a file's bytes
// are recorded.
func TestCallerRecordCoversReadsThatReturnContent(t *testing.T) {
	for _, name := range []string{"capture", "logs", "file.get"} {
		if methodTable[name].Record != recordYes {
			t.Errorf("%s returns content and is not recorded", name)
		}
	}
}

// The shipped chain reader gives the start in the form a session records, on
// the clock the accept is read on.
func TestTracePeerRecordsTheKernelStart(t *testing.T) {
	want, err := childproof.New().Identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	got := tracePeer(unixPair(t))
	if len(got.chain) == 0 {
		t.Fatalf("no chain read: %s", got.why)
	}
	if got.chain[0].started != want.Start {
		t.Errorf("started = %q, want %q", got.chain[0].started, want.Start)
	}
	if probe.now == nil {
		t.Fatal("the shipped probe reads no accept moment")
	}
	if mark, now := got.chain[0].mark, probe.now(); mark <= 0 || mark > now {
		t.Errorf("mark = %v, now = %v, want a start before now on one clock", mark, now)
	}
}

// Two sessions that record the same pid and start cannot be told apart.
func TestCallerRecordNamesNoSeatWhenMoreThanOneSessionMatches(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	if err := d.store.CreateSession(&api.Session{
		Name: "second", Workspace: "ws", Team: "squad", Role: "coder",
		State: api.SessionRunning, PID: 100, PanePIDStart: startedOf(100), PaneID: "%2", CreatedAt: hostEpoch,
	}); err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{peer: 300}
	h.install(t, proc(100, 1, 10), proc(300, 100, 30))

	localCall(d)

	wantUnknown(t, h, "more than one session matches")
}
