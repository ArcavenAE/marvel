package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/hostvitals"
)

// vitalsFakeDaemon answers host.vitals with resp and anything else with an
// error, and records the methods it was sent. The socket lives in a short
// directory: a unix socket path is capped near 104 bytes.
func vitalsFakeDaemon(t *testing.T, resp daemonrpc.Response) (socket string, methods func() []string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "gv")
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
				if req.Method == "host.vitals" {
					_ = json.NewEncoder(c).Encode(resp)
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

// snapshotResponse wraps a snapshot as the daemon's answer.
func snapshotResponse(t *testing.T, s hostvitals.Snapshot) daemonrpc.Response {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return daemonrpc.Response{Result: data}
}

// sampledSnapshot is a snapshot with swap over its line, the process vitals, two
// processes in the top list and the two vitals not sampled yet.
// orphanShare is the 30 minute share of the first orphan in the canned snapshot.
var orphanShare = 0.97

func sampledSnapshot() hostvitals.Snapshot {
	at := time.Date(2026, 11, 20, 21, 55, 0, 0, time.UTC)
	return hostvitals.Snapshot{
		Enabled: true,
		Sampled: true,
		At:      &at,
		Reading: hostvitals.Reading{SwapOK: true, SwapUsed: 6 << 30, SwapTotal: 8 << 30},
		Thresholds: []hostvitals.Threshold{
			{Name: "swap used", Line: "over 50% of total", State: "over", Detail: "6.0 GiB of 8.0 GiB (75%)"},
			{Name: "memory pressure", Line: "no line", State: "none", Detail: "level 1, 41% free"},
			{Name: "fseventsd RSS", Line: "over 4 GiB", State: "under", Detail: "0.0 GiB"},
			{Name: "process RSS", Line: "over 20 GiB", State: "over", Detail: "job (pid 41) 21.0 GiB"},
			{Name: "orphan CPU", Line: "over 90% of a core for 30 minutes", State: "over", Detail: "tmux (pid 101) 97% over 30 minutes"},
		},
		Top: []hostvitals.Proc{
			{PID: 41, PPID: 1, RSSBytes: 21 << 30, ElapsedSeconds: 90061, CPUSeconds: 3.5, Name: "job"},
			{PID: 7, PPID: 1, RSSBytes: 2 << 30, ElapsedSeconds: 59, CPUSeconds: 0.25, Name: "Acme Helper"},
		},
		Orphans: []hostvitals.Orphan{
			{PID: 101, Name: "tmux", Reason: hostvitals.ReasonSeatTree, Session: "aae/seat-1", MarkedAt: time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC), CPUSecondsSinceMarked: 7200, Share: &orphanShare},
			{PID: 102, Name: "Acme Helper", Reason: hostvitals.ReasonMarker, ClaimedSession: "other/seat", MarkedAt: time.Date(2026, 11, 20, 21, 50, 0, 0, time.UTC), CPUSecondsSinceMarked: 12.5},
		},
		Gaps: []hostvitals.Gap{
			{Vital: "example vital", Section: "2", Reason: "not sampled yet"},
		},
	}
}

func pointAt(t *testing.T, socket string) {
	t.Helper()
	resolveFixture(t, false)
	t.Setenv(config.SocketEnv, socket)
}

// The text view shows the sample time, each threshold with its state and each
// gap line with its design section.
func TestGetVitalsTextShowsSampleThresholdsAndGaps(t *testing.T) {
	socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	var out bytes.Buffer
	if err := getVitals(&out, ""); err != nil {
		t.Fatalf("getVitals: %v", err)
	}
	text := out.String()
	for _, want := range []string{
		"2026-11-20T21:55:00Z",
		"swap used", "over 50% of total", "over",
		"memory pressure",
		"fseventsd RSS", "process RSS", "job (pid 41) 21.0 GiB",
		"orphan CPU", "over 90% of a core for 30 minutes", "GAP example vital", "section 2",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
}

// -o json prints the daemon's snapshot as a document a script can read.
func TestGetVitalsJSON(t *testing.T) {
	socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	var out bytes.Buffer
	if err := getVitals(&out, "json"); err != nil {
		t.Fatalf("getVitals json: %v", err)
	}
	var got hostvitals.Snapshot
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("output is not a snapshot: %v\n%s", err, out.String())
	}
	if !got.Sampled || len(got.Thresholds) != 5 || len(got.Gaps) != 1 || len(got.Top) != 2 || len(got.Orphans) != 2 {
		t.Errorf("snapshot = %+v, want the daemon's record", got)
	}
}

// Only json is a document format here; anything else is refused by name and
// the daemon is not asked.
func TestGetVitalsRefusesOtherFormats(t *testing.T) {
	socket, methods := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	err := getVitals(&bytes.Buffer{}, "yaml")
	if err == nil || !strings.Contains(err.Error(), "json") {
		t.Errorf("err = %v, want a refusal that names json", err)
	}
	if got := methods(); len(got) != 0 {
		t.Errorf("methods = %v, want none for a refused format", got)
	}
}

// A daemon whose cluster left host vitals off is told apart from one that
// has not sampled yet, and each says how to proceed.
func TestGetVitalsOffAndNotYetSampled(t *testing.T) {
	for _, tc := range []struct {
		name string
		snap hostvitals.Snapshot
		want string
	}{
		{"off", hostvitals.Snapshot{}, "host_vitals"},
		{"no sample yet", hostvitals.Snapshot{Enabled: true, Gaps: sampledSnapshot().Gaps}, "no sample yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, tc.snap))
			pointAt(t, socket)
			var out bytes.Buffer
			if err := getVitals(&out, ""); err != nil {
				t.Fatalf("getVitals: %v", err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("output lacks %q:\n%s", tc.want, out.String())
			}
		})
	}
}

// A daemon error is passed on, not swallowed into an empty table.
func TestGetVitalsPassesADaemonErrorOn(t *testing.T) {
	socket, _ := vitalsFakeDaemon(t, daemonrpc.Response{Error: "refused for a test"})
	pointAt(t, socket)

	err := getVitals(&bytes.Buffer{}, "")
	if err == nil || !strings.Contains(err.Error(), "refused for a test") {
		t.Errorf("err = %v, want the daemon's error", err)
	}
}

// The verb makes one host.vitals call, and nothing that writes.
func TestGetVitalsMakesOneCall(t *testing.T) {
	socket, methods := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	if err := getVitals(&bytes.Buffer{}, ""); err != nil {
		t.Fatalf("getVitals: %v", err)
	}
	if got := methods(); len(got) != 1 || got[0] != "host.vitals" {
		t.Errorf("methods = %v, want exactly [host.vitals]", got)
	}
}

// `marvel get vitals` is wired to the verb: the command reaches host.vitals
// and not the generic get.
func TestGetVitalsIsWiredIntoGet(t *testing.T) {
	socket, methods := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	code, out, errOut := runFanGet(t, "get", "vitals")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "swap used") {
		t.Errorf("stdout lacks the swap row:\n%s", out)
	}
	if got := methods(); len(got) != 1 || got[0] != "host.vitals" {
		t.Errorf("methods = %v, want exactly [host.vitals]", got)
	}

	code, out, errOut = runFanGet(t, "get", "vitals", "-o", "json")
	if code != 0 {
		t.Fatalf("-o json: exit %d, stderr %q", code, errOut)
	}
	var snap hostvitals.Snapshot
	if err := json.Unmarshal([]byte(out), &snap); err != nil || !snap.Sampled {
		t.Errorf("-o json output is not the snapshot (err %v):\n%s", err, out)
	}
}

// The top list shows each process's pid, parent, RSS, elapsed time, CPU time
// and command name, with the name only and nothing after it.
func TestGetVitalsShowsTheTopProcesses(t *testing.T) {
	socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	var out bytes.Buffer
	if err := getVitals(&out, ""); err != nil {
		t.Fatalf("getVitals: %v", err)
	}
	text := out.String()
	for _, want := range []string{"top processes by RSS", "PID", "PPID", "RSS", "ELAPSED", "CPU", "NAME", "41", "21.0 GiB", "1d1h1m1s", "3.5s", "job", "Acme Helper", "59s"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Index(text, "job") > strings.Index(text, "Acme Helper") {
		t.Errorf("the larger process is not listed first:\n%s", text)
	}
}

// The vitals the build now samples are not gap lines in the table.
func TestGetVitalsHasNoGapLineForASampledVital(t *testing.T) {
	socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	var out bytes.Buffer
	if err := getVitals(&out, ""); err != nil {
		t.Fatalf("getVitals: %v", err)
	}
	if !strings.Contains(out.String(), "top processes by RSS") {
		t.Errorf("output lacks the top list that replaces them:\n%s", out.String())
	}
	for _, bad := range []string{"GAP fseventsd RSS", "GAP process RSS", "GAP orphan CPU"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("output has %q:\n%s", bad, out.String())
		}
	}
}

// The orphans are listed with their pid, command name, reason, session, CPU
// since marking and the 30 minute share; a share not yet watched long enough
// prints as a dash, not as zero.
func TestGetVitalsShowsTheOrphans(t *testing.T) {
	socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	var out bytes.Buffer
	if err := getVitals(&out, ""); err != nil {
		t.Fatalf("getVitals: %v", err)
	}
	text := out.String()
	for _, want := range []string{"orphans:", "PID", "NAME", "REASON", "SESSION", "MARKED", "CPU", "SHARE", "101", "tmux", "seat tree", "aae/seat-1", "97%", "2h0m0s", "102", "Acme Helper", "marker", "other/seat (claimed)", "12.5s"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	var line string
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "Acme Helper") && strings.Contains(l, "marker") {
			line = l
		}
	}
	if line == "" || !strings.HasSuffix(strings.TrimSpace(line), "-") {
		t.Errorf("the unwatched orphan's share does not end in a dash: %q", line)
	}
}

// The JSON labels a session the process only claims as claimed_session, and
// keeps session for the seat the daemon itself found the orphan under.
func TestGetVitalsJSONLabelsAClaimedSession(t *testing.T) {
	socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	pointAt(t, socket)

	var out bytes.Buffer
	if err := getVitals(&out, "json"); err != nil {
		t.Fatalf("getVitals json: %v", err)
	}
	var doc struct {
		Orphans []map[string]any `json:"orphans"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Orphans) != 2 {
		t.Fatalf("orphans = %v, %v, want two", doc.Orphans, err)
	}
	seat, marker := doc.Orphans[0], doc.Orphans[1]
	if seat["session"] != "aae/seat-1" || seat["claimed_session"] != nil {
		t.Errorf("seat tree row = %v, want session aae/seat-1 and no claimed_session", seat)
	}
	if marker["claimed_session"] != "other/seat" || marker["session"] != nil {
		t.Errorf("marker row = %v, want claimed_session other/seat and no session", marker)
	}
}

// A snapshot with no gap reports nothing about gaps: no GAP line and no SSD
// wear line, since weekly SSD wear is out of scope.
func TestGetVitalsPrintsNoGapLineWhenThereIsNone(t *testing.T) {
	snap := sampledSnapshot()
	snap.Gaps = nil
	socket, _ := vitalsFakeDaemon(t, snapshotResponse(t, snap))
	pointAt(t, socket)

	var out bytes.Buffer
	if err := getVitals(&out, ""); err != nil {
		t.Fatalf("getVitals: %v", err)
	}
	for _, bad := range []string{"GAP", "SSD wear"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("output has %q:\n%s", bad, out.String())
		}
	}
}

// An unattributed orphan gets a second short line under its row with its
// arguments (already redacted by the sampler), its working directory and its
// age. The columns still line up under the widest reason, and the rows of the
// other reasons print no second line.
func TestGetVitalsShowsTheUnattributedOrphansArgsCwdAndAge(t *testing.T) {
	share := 0.97
	orphans := []hostvitals.Orphan{
		{
			PID: 4242, Name: "zsh", Reason: hostvitals.ReasonUnattributed, MarkedAt: time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC), CPUSecondsSinceMarked: 7200, Share: &share,
			Args: "/bin/zsh -c loop --token <redacted>", Cwd: "/srv/job", AgeSeconds: 129600,
		},
		{PID: 101, Name: "tmux", Reason: hostvitals.ReasonSeatTree, Session: "aae/seat-1", MarkedAt: time.Date(2026, 11, 20, 20, 0, 0, 0, time.UTC), CPUSecondsSinceMarked: 10, Share: &share},
	}
	var out bytes.Buffer
	if err := printOrphans(&out, "orphans:", orphans); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("%d lines, want the title, the header, the unattributed row, its detail line and the seat tree row:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[2], "unattributed") || !strings.Contains(lines[2], "4242") {
		t.Errorf("row = %q, want pid 4242 and the reason", lines[2])
	}
	for _, want := range []string{"args: /bin/zsh -c loop --token <redacted>", "cwd: /srv/job", "age: 1d12h0m0s"} {
		if !strings.Contains(lines[3], want) {
			t.Errorf("detail line = %q, want %q", lines[3], want)
		}
	}
	hdr, seat := lines[1], lines[4]
	if strings.Index(hdr, "SESSION") != strings.Index(seat, "aae/seat-1") {
		t.Errorf("the SESSION column does not line up with the seat tree row:\n%s\n%s", hdr, seat)
	}
}

// The JSON of an unattributed orphan carries args, cwd and age_seconds; the
// other reasons leave the three keys out.
func TestUnattributedOrphanJSONCarriesArgsCwdAndAge(t *testing.T) {
	b, err := json.Marshal(hostvitals.Orphan{PID: 1, Reason: hostvitals.ReasonUnattributed, Args: "zsh", Cwd: "/srv/job", AgeSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"args":"zsh"`, `"cwd":"/srv/job"`, `"age_seconds":60`, `"reason":"unattributed"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("json %s lacks %s", b, want)
		}
	}
	b, _ = json.Marshal(hostvitals.Orphan{PID: 2, Reason: hostvitals.ReasonMarker})
	for _, bad := range []string{"args", "cwd", "age_seconds"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("marker orphan json %s carries %s", b, bad)
		}
	}
}

// get vitals names the computer in the text and the JSON, with vitals off too,
// and across a cluster set, in the one call it already makes.
func TestGetVitalsNamesTheHost(t *testing.T) {
	off := hostvitals.Snapshot{}
	for _, tt := range []struct {
		name, host, output string
		snap               hostvitals.Snapshot
		want               string
	}{
		{"sampled", "box-one", "", sampledSnapshot(), "host vitals on box-one, sampled 2026-11-20T21:55:00Z"},
		{"sampled, no name", "", "", sampledSnapshot(), "host vitals (host not reported), sampled 2026-11-20T21:55:00Z"},
		{"off", "box-one", "", off, "host vitals on box-one is off"},
		{"no sample yet", "box-one", "", hostvitals.Snapshot{Enabled: true}, "host vitals on box-one is on and has taken no sample yet"},
		{"off, no name", "", "", off, "host vitals (host not reported) is off"},
		{"no sample yet, no name", "", "", hostvitals.Snapshot{Enabled: true}, "host vitals (host not reported) is on and has taken no sample yet"},
		{"json", "box-one", "json", sampledSnapshot(), `"hostname": "box-one"`},
		{"json, off", "box-one", "json", off, `"hostname": "box-one"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			socket, methods := hostReplySocket(t, "host.vitals", tt.snap, tt.host)
			pointAt(t, socket)
			var out bytes.Buffer
			if err := getVitals(&out, tt.output); err != nil {
				t.Fatalf("getVitals: %v", err)
			}
			if !strings.Contains(out.String(), tt.want) {
				t.Errorf("output lacks %q:\n%s", tt.want, out.String())
			}
			if got := methods(); len(got) != 1 {
				t.Errorf("methods = %v, want one call", got)
			}
		})
	}
	t.Run("json, no name", func(t *testing.T) {
		socket, _ := hostReplySocket(t, "host.vitals", sampledSnapshot(), "")
		pointAt(t, socket)
		var out bytes.Buffer
		if err := getVitals(&out, "json"); err != nil {
			t.Fatalf("getVitals: %v", err)
		}
		if strings.Contains(out.String(), `"hostname"`) {
			t.Errorf("output has a hostname key with no name sent:\n%s", out.String())
		}
	})
	t.Run("all clusters", func(t *testing.T) {
		sockA, _ := hostReplySocket(t, "host.vitals", sampledSnapshot(), "box-one")
		sockB, _ := hostReplySocket(t, "host.vitals", sampledSnapshot(), "box-two")
		clusterConfig(t, config.Cluster{Name: "a", Socket: sockA}, config.Cluster{Name: "b", Socket: sockB})
		for _, tt := range []struct {
			args  []string
			wants []string
		}{
			{[]string{"get", "vitals", "--all-clusters"}, []string{"cluster a:\nhost vitals on box-one,", "cluster b:\nhost vitals on box-two,"}},
			{[]string{"get", "vitals", "--all-clusters", "-o", "json"}, nil},
		} {
			code, out, errOut := runFanGet(t, tt.args...)
			if code != 0 {
				t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
			}
			for _, want := range tt.wants {
				if !strings.Contains(out, want) {
					t.Errorf("%v lacks %q:\n%s", tt.args, want, out)
				}
			}
			if tt.wants != nil {
				continue
			}
			var doc vitalsFanOutDocument
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("decode %v: %v\n%s", tt.args, err, out)
			}
			got := map[string]string{}
			for _, v := range doc.Vitals {
				got[v.Cluster] = v.Snapshot.Hostname
			}
			if want := map[string]string{"a": "box-one", "b": "box-two"}; !maps.Equal(got, want) {
				t.Errorf("%v names by cluster = %v, want %v", tt.args, got, want)
			}
		}
	})
}
