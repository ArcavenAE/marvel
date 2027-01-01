package daemon

import (
	"errors"
	"os"
	"testing"

	"github.com/arcavenae/marvel/internal/procargs"
)

// A pane or daemon reached by checked links settles the class. What is wrong
// above it does not matter; what is wrong below it does.
func TestCallerRecordStopsAtTheFirstAnswer(t *testing.T) {
	own := os.Getpid()
	for _, tc := range []struct {
		name, class string
		procs       []procInfo
	}{
		{"a break above the pane", "seat", []procInfo{proc(100, 50, 20), proc(50, 1, 40), proc(300, 100, 30)}},
		{"a failed read above the pane", "seat", []procInfo{proc(100, 50, 20), proc(300, 100, 30)}},
		{"a break above the daemon", "daemon-child", []procInfo{proc(own, 50, 20), proc(50, 1, 40), proc(300, own, 30)}},
		{"a pane newer than its child", "unknown", []procInfo{proc(100, 1, 40), proc(300, 100, 30)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, key := paneDaemon(t, "%1")
			h := &fakeHost{peer: 300}
			h.install(t, tc.procs...)

			localCall(d)

			f := oneLine(t, h)
			wantField(t, f, "class", tc.class)
			if tc.class == "seat" {
				wantField(t, f, "session", key)
			} else if len(f["session"]) != 0 {
				t.Errorf("session = %q, want none", f["session"])
			}
		})
	}
}

// A marker that could not be read is not an absent marker.
func TestCallerRecordUnreadMarkerIsUnknown(t *testing.T) {
	d, _ := paneDaemon(t, "%1")
	h := &fakeHost{peer: 300}
	h.install(t, proc(300, 1, 30))
	probe.marker = func(int) (procargs.Marker, error) { return procargs.Marker{}, errors.New("refused") }

	localCall(d)

	f := oneLine(t, h)
	wantField(t, f, "class", "unknown")
	if len(f["reason"]) == 0 {
		t.Fatalf("unknown record gives no reason: %q", h.lines[0])
	}
}

// broker.token returns a secret, so issuing one is recorded.
func TestCallerRecordCoversBrokerToken(t *testing.T) {
	if methodTable["broker.token"].Record != recordYes {
		t.Error("broker.token returns a secret and is not recorded")
	}
}
