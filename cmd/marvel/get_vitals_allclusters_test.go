package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/hostvitals"
	"github.com/arcavenae/marvel/internal/shorttmp"
)

// `marvel get vitals --all-clusters` reads host.vitals from every cluster in
// the client config, in parallel, each under the fan-out timer. A cluster that
// cannot be read is a gap line that names why, never a row of zeros.

// The one read method a vitals fan-out may call is allowed by the daemon's
// method table.
func TestVitalsFanOutMethodIsAnAllowedRead(t *testing.T) {
	found := false
	for _, m := range fanOutMethods {
		if m == "host.vitals" {
			found = true
		}
	}
	if !found {
		t.Errorf("host.vitals is not in the fan-out read allowlist %v", fanOutMethods)
	}
}

// Every cluster is asked once, with host.vitals and nothing else, and each
// cluster's reading shows under its own name.
func TestGetVitalsAllClustersReadsEveryCluster(t *testing.T) {
	sockA, methodsA := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	quiet := sampledSnapshot()
	quiet.Thresholds = quiet.Thresholds[:2]
	quiet.Top, quiet.Orphans = nil, nil
	sockB, methodsB := vitalsFakeDaemon(t, snapshotResponse(t, quiet))
	clusterConfig(t, config.Cluster{Name: "a", Socket: sockA}, config.Cluster{Name: "b", Socket: sockB})

	code, out, errOut := runFanGet(t, "get", "vitals", "--all-clusters")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
	}
	for _, want := range []string{"a", "b", "swap used"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	// The process rows only cluster a reported appear once, under a.
	if n := strings.Count(out, "Acme Helper"); n == 0 {
		t.Errorf("cluster a's top processes are missing:\n%s", out)
	}
	for name, got := range map[string][]string{"a": methodsA(), "b": methodsB()} {
		if len(got) != 1 || got[0] != "host.vitals" {
			t.Errorf("cluster %s saw methods %v, want exactly [host.vitals]", name, got)
		}
	}
}

// A cluster that does not answer is shown as a gap with its outcome, the
// answering cluster is still shown, and the exit says some did not answer.
func TestGetVitalsAllClustersShowsAnUnreadableClusterAsAGap(t *testing.T) {
	fastTimer(t, 500*time.Millisecond)
	sockA, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	h := startFake(t, fakeHung, nil)
	clusterConfig(t, config.Cluster{Name: "a", Socket: sockA}, config.Cluster{Name: "h", Socket: h.sock})

	code, out, errOut := runFanGet(t, "get", "vitals", "--all-clusters")
	if code != 10 {
		t.Errorf("exit = %d, want 10 (some answered, some did not); stderr %q", code, errOut)
	}
	if !strings.Contains(out, "swap used") {
		t.Errorf("the answering cluster's reading is missing:\n%s", out)
	}
	// The gap is its own line in stdout, begun by the cluster's name and the
	// outcome, and no vitals reading follows it for that cluster.
	const gapPrefix = "cluster h: GAP " + string(outcomeNoAnswer) + ":"
	lines := strings.Split(out, "\n")
	gapAt := -1
	for i, l := range lines {
		if strings.HasPrefix(l, gapPrefix) {
			gapAt = i
		}
	}
	if gapAt < 0 {
		t.Fatalf("no stdout line begins %q:\nstdout:\n%s\nstderr:\n%s", gapPrefix, out, errOut)
	}
	// The gap line is the only line that begins "cluster h:", so no reading
	// sits under a header of its own before it.
	if n := strings.Count("\n"+out, "\ncluster h:"); n != 1 {
		t.Errorf("%d lines begin %q, want exactly 1:\nstdout:\n%s", n, "cluster h:", out)
	}
	for _, l := range lines[gapAt+1:] {
		if strings.HasPrefix(l, "cluster ") {
			break
		}
		if strings.TrimSpace(l) != "" {
			t.Errorf("a reading follows the gap line for cluster h: %q\nstdout:\n%s", l, out)
		}
	}
}

// A cluster whose host_vitals switch is off is not a gap and not zeros: the
// reading says it is off, as the one-cluster command does.
func TestGetVitalsAllClustersShowsAnOffClusterAsOff(t *testing.T) {
	sockA, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	sockB, _ := vitalsFakeDaemon(t, snapshotResponse(t, hostvitals.Snapshot{}))
	clusterConfig(t, config.Cluster{Name: "a", Socket: sockA}, config.Cluster{Name: "b", Socket: sockB})

	code, out, errOut := runFanGet(t, "get", "vitals", "--all-clusters")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, errOut)
	}
	if !strings.Contains(out, "off") {
		t.Errorf("cluster b's off state is not shown:\n%s", out)
	}
}

// -o json prints one document: an outcome record per cluster in config order,
// and a snapshot only for a cluster that answered.
func TestGetVitalsAllClustersJSON(t *testing.T) {
	fastTimer(t, 500*time.Millisecond)
	sockA, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	h := startFake(t, fakeHung, nil)
	clusterConfig(t, config.Cluster{Name: "a", Socket: sockA}, config.Cluster{Name: "h", Socket: h.sock})

	code, out, errOut := runFanGet(t, "get", "vitals", "--all-clusters", "-o", "json")
	if code != 10 {
		t.Fatalf("exit = %d, want 10; stderr %q", code, errOut)
	}
	var doc struct {
		Clusters []clusterRecord `json:"clusters"`
		Vitals   []struct {
			Cluster  string              `json:"cluster"`
			Snapshot hostvitals.Snapshot `json:"snapshot"`
		} `json:"vitals"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not the document (%v):\n%s", err, out)
	}
	if len(doc.Clusters) != 2 || doc.Clusters[0].Cluster != "a" || doc.Clusters[0].Outcome != outcomeAnswered ||
		doc.Clusters[1].Cluster != "h" || doc.Clusters[1].Outcome != outcomeNoAnswer {
		t.Errorf("cluster records = %+v, want a answered then h %s", doc.Clusters, outcomeNoAnswer)
	}
	if len(doc.Vitals) != 1 || doc.Vitals[0].Cluster != "a" || !doc.Vitals[0].Snapshot.Sampled {
		t.Errorf("vitals = %+v, want one sampled snapshot for a and none for h", doc.Vitals)
	}
}

// The dials run in parallel: three hung clusters finish under twice the timer.
func TestGetVitalsAllClustersIsParallelAndBounded(t *testing.T) {
	timer := 600 * time.Millisecond
	fastTimer(t, timer)
	var entries []config.Cluster
	for _, n := range []string{"a", "b", "c"} {
		entries = append(entries, config.Cluster{Name: n, Socket: startFake(t, fakeHung, nil).sock})
	}
	clusterConfig(t, entries...)
	start := time.Now()
	code, _, errOut := runFanGet(t, "get", "vitals", "--all-clusters")
	d := time.Since(start)
	if d < timer {
		t.Errorf("returned after %v, before the %v timer: the clusters were not dialled", d, timer)
	}
	if d >= 2*timer {
		t.Errorf("three hung clusters took %v, want under %v", d, 2*timer)
	}
	if want := outcomeExit[outcomeNoAnswer]; code != want {
		t.Errorf("exit = %d, want %d (every cluster gave no answer); stderr %q", code, want, errOut)
	}
}

// Refusals come before any dial: no watch, no format but json, and the flag
// rules the sessions fan-out already has.
func TestGetVitalsAllClustersFlagRules(t *testing.T) {
	// Positive control: the plain form is accepted, so the refusals below are
	// about the flags and not about the verb.
	ok, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	clusterConfig(t, config.Cluster{Name: "ok", Socket: ok})
	if code, _, stderr := runFanGet(t, "get", "vitals", "--all-clusters"); code != 0 {
		t.Fatalf("get vitals --all-clusters: exit = %d, want 0\n%s", code, stderr)
	}
	a := startFake(t, fakeAnswers, nil)
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock})
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"watch", []string{"get", "vitals", "--all-clusters", "--watch"}, "get vitals does not support --watch"},
		{"yaml", []string{"get", "vitals", "--all-clusters", "-o", "yaml"}, "-o yaml is not supported"},
		{"columns", []string{"get", "vitals", "--all-clusters", "--columns", "key"}, "--columns applies to get sessions only"},
		{"cluster with all", []string{"get", "vitals", "--all-clusters", "--cluster", "a"}, "--all-clusters and --cluster cannot be combined"},
		{"socket with all", []string{"get", "vitals", "--all-clusters", "--socket", "/nonexistent"}, "--socket and --identity name one daemon"},
	}
	for _, c := range cases {
		code, _, stderr := runFanGet(t, c.args...)
		if code != 1 {
			t.Errorf("%s: exit = %d, want 1\n%s", c.name, code, stderr)
		}
		if !strings.Contains(stderr, c.want) {
			t.Errorf("%s: stderr lacks the intended refusal %q:\n%s", c.name, c.want, stderr)
		}
	}
	if a.conns() != 0 {
		t.Errorf("%d connections made by refused commands, want 0", a.conns())
	}
}

// Other resources still refuse --all-clusters: the guard widens to vitals
// only. The control is that vitals itself is read in the same config.
func TestAllClustersStillRefusedForOtherReads(t *testing.T) {
	sock, _ := vitalsFakeDaemon(t, snapshotResponse(t, sampledSnapshot()))
	clusterConfig(t, config.Cluster{Name: "a", Socket: sock})
	if code, _, stderr := runFanGet(t, "get", "vitals", "--all-clusters"); code != 0 {
		t.Fatalf("control, get vitals --all-clusters: exit = %d, want 0\n%s", code, stderr)
	}
	for _, res := range []string{"endpoints", "policies", "credentials"} {
		code, _, stderr := runFanGet(t, "get", res, "--all-clusters")
		if code != 1 {
			t.Errorf("get %s --all-clusters: exit = %d, want 1\n%s", res, code, stderr)
		}
		if want := "apply to get sessions, get teams, get workspaces, get schedules and get vitals only"; !strings.Contains(stderr, want) {
			t.Errorf("get %s --all-clusters: stderr lacks the intended refusal %q:\n%s", res, want, stderr)
		}
	}
}

// member is one cluster's daemon in a grouping test. An empty id sends no
// identity, and a negative seats sends no seat figure.
type member struct {
	host     string
	id       any
	pid      int
	started  string
	identity any // replaces the identity built from id, pid and started
	at       time.Time
	seats    int
	without  string // one seat key to leave out of the reply
	edit     func(*hostvitals.Snapshot)
}

var memberAt = time.Date(2026, 11, 20, 21, 55, 0, 0, time.UTC)

func (m member) reply(t *testing.T) daemonrpc.Response {
	t.Helper()
	snap := sampledSnapshot()
	at := memberAt
	if !m.at.IsZero() {
		at = m.at
	}
	snap.At, snap.Gaps = &at, nil
	snap.Reading.MemTotal = 48 << 30
	snap.Thresholds = append(snap.Thresholds,
		hostvitals.Threshold{Name: "seat memory", Line: "no line", State: "none", Detail: "own seat line"},
		hostvitals.Threshold{Name: "login expiry", Line: "no line", State: "none", Detail: "login of " + m.host})
	if m.edit != nil {
		m.edit(&snap)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if m.seats >= 0 && snap.Sampled {
		result["seat_count"], result["seat_rss_bytes"] = m.seats, uint64(m.seats)<<32
		delete(result, m.without)
	}
	switch {
	case m.identity != nil:
		result["identity"] = m.identity
	case m.id != nil:
		started := m.started
		if started == "" {
			started = "2026-11-20T00:00:00Z"
		}
		result["identity"] = map[string]any{"boot_id_hash": m.id, "pid": m.pid, "started_at": started}
	}
	if data, err = json.Marshal(result); err != nil {
		t.Fatal(err)
	}
	return daemonrpc.Response{Result: data, DaemonHost: m.host}
}

// socketOf serves one member and returns its socket.
func socketOf(t *testing.T, m member) string {
	t.Helper()
	sock, _ := vitalsFakeDaemon(t, m.reply(t))
	return sock
}

// readGroups configures the named sockets as clusters and returns the text
// view, the JSON view and the JSON document's computers.
func readGroups(t *testing.T, clusters ...config.Cluster) (text, doc string, computers []map[string]any) {
	t.Helper()
	clusterConfig(t, clusters...)
	code, text, errOut := runFanGet(t, "get", "vitals", "--all-clusters")
	if code != 0 {
		t.Fatalf("exit %d; stderr %q", code, errOut)
	}
	code, doc, errOut = runFanGet(t, "get", "vitals", "--all-clusters", "-o", "json")
	if code != 0 {
		t.Fatalf("json exit %d; stderr %q", code, errOut)
	}
	var got struct {
		Computers []map[string]any `json:"computers"`
	}
	if err := json.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatalf("decode %q: %v", doc, err)
	}
	return text, doc, got.Computers
}

func cluster(name, sock string) config.Cluster { return config.Cluster{Name: name, Socket: sock} }

// linesWith are the lines of text that hold s.
func linesWith(text, s string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, s) {
			out = append(out, l)
		}
	}
	return out
}

func wantIn(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
}

// everything runs get vitals over the set and over its first cluster, in text
// and JSON, and returns all of stdout, stderr and the log.
func everything(t *testing.T, first string) string {
	t.Helper()
	var all, logged bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(old)
	all.WriteString(captureStderr(t, func() {
		for _, args := range [][]string{
			{"get", "vitals", "--all-clusters"},
			{"get", "vitals", "--all-clusters", "-o", "json"},
			{"get", "vitals", "--cluster", first},
			{"get", "vitals", "--cluster", first, "-o", "json"},
		} {
			clusterName = ""
			code, out, errOut := runFanGet(t, args...)
			if code != 0 {
				t.Errorf("%v: exit %d; stderr %q", args, code, errOut)
			}
			all.WriteString(out + errOut)
		}
	}))
	clusterName = ""
	all.Write(logged.Bytes())
	return all.String()
}

// seatsOf is the seats object of the only computers entry.
func seatsOf(t *testing.T, computers []map[string]any) map[string]any {
	t.Helper()
	if len(computers) != 1 {
		t.Fatalf("computers = %v, want one entry", computers)
	}
	seats, _ := computers[0]["seats"].(map[string]any)
	return seats
}

func TestVitalsGroupsClustersOnOneComputer(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 2})
	b := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: 3})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, text, "computer box-one (a, b)")
	if n := len(linesWith(text, "swap used")); n != 1 {
		t.Errorf("swap used appears %d times, want once:\n%s", n, text)
	}
	if got := linesWith(text, "seat memory"); len(got) != 1 || !strings.Contains(got[0], "5 seats, 20.0 GiB of 48.0 GiB (41%)") || !strings.Contains(got[0], "a, b") {
		t.Errorf("seat memory lines = %q", got)
	}
	seats := seatsOf(t, computers)
	if seats["count"] != float64(5) || seats["complete"] != true || seats["rss_bytes"] != float64(5<<32) {
		t.Errorf("seats = %v", seats)
	}
}

func TestVitalsGroupUsesTheNewestSample(t *testing.T) {
	swap := func(detail string) func(*hostvitals.Snapshot) {
		return func(s *hostvitals.Snapshot) { s.Thresholds[0].Detail = detail }
	}
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 1, edit: swap("older swap")})
	b := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: 1, at: memberAt.Add(time.Minute), edit: swap("newer swap")})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, text, "newer swap", "host vitals from b, sampled 2026-11-20T21:56:00Z")
	if strings.Contains(text, "older swap") {
		t.Errorf("rows are mixed across members:\n%s", text)
	}
	if len(computers) != 1 || computers[0]["figures_from"] != "b" {
		t.Errorf("computers = %v, want figures_from b", computers)
	}
}

func TestVitalsGroupMarksAPartialSeatSum(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 2})
	off := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: -1, edit: func(s *hostvitals.Snapshot) { *s = hostvitals.Snapshot{} }})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", off))
	line := strings.Join(linesWith(text, "seat memory"), "\n")
	wantIn(t, line, "at least 2 seats, 8.0 GiB", "no figure from b")
	if strings.Contains(line, "%") {
		t.Errorf("a partial sum carries a percentage: %q", line)
	}
	if seats := seatsOf(t, computers); seats["count"] != float64(2) || seats["complete"] != false {
		t.Errorf("seats = %v, want a count of 2 and complete false", seats)
	}

	zero := socketOf(t, member{host: "box-one", id: "id1", pid: 3, seats: 0})
	text, _, _ = readGroups(t, cluster("a", a), cluster("b", zero))
	if line := strings.Join(linesWith(text, "seat memory"), "\n"); strings.Contains(line, "at least") || !strings.Contains(line, "2 seats") {
		t.Errorf("zero seats read as missing: %q", line)
	}
}

func TestVitalsGroupCountsAProvenDaemonOnce(t *testing.T) {
	sock := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 3})
	text, _, computers := readGroups(t, cluster("a", sock), cluster("b", sock))
	wantIn(t, text, "b is the same daemon as a", "3 seats")
	if strings.Contains(text, "6 seats") {
		t.Errorf("one daemon's seats counted twice:\n%s", text)
	}
	if seats := seatsOf(t, computers); seats["count"] != float64(3) || seats["complete"] != true {
		t.Errorf("seats = %v", seats)
	}
	for _, key := range []string{"process RSS", "login expiry"} {
		if n := len(linesWith(text, key)); n != 1 {
			t.Errorf("%s appears %d times for one daemon, want once:\n%s", key, n, text)
		}
	}
}

func TestVitalsGroupSeatsAreUnknownWhenOneDaemonIsNotProven(t *testing.T) {
	one := member{host: "box-one", id: "id1", pid: 9, seats: 5}
	restarted := one
	restarted.started, restarted.seats = "2026-11-20T01:00:00Z", 2
	for _, tt := range []struct {
		name     string
		clusters func(t *testing.T) []config.Cluster
		reason   string
	}{
		{"equal pid and start time, no shared evidence", func(t *testing.T) []config.Cluster {
			return []config.Cluster{cluster("a", socketOf(t, one)), cluster("b", socketOf(t, one))}
		}, "b may be the same daemon as a"},
		{"equal pid, another start time", func(t *testing.T) []config.Cluster {
			return []config.Cluster{cluster("a", socketOf(t, one)), cluster("b", socketOf(t, restarted))}
		}, "b may be the same daemon as a"},
		{"a proven pair and a third that may be it", func(t *testing.T) []config.Cluster {
			sock := socketOf(t, one)
			return []config.Cluster{cluster("a", sock), cluster("b", sock), cluster("c", socketOf(t, one))}
		}, "c may be the same daemon as a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text, _, computers := readGroups(t, tt.clusters(t)...)
			wantIn(t, text, "seat memory unknown: "+tt.reason)
			seats := seatsOf(t, computers)
			_, count := seats["count"]
			_, size := seats["rss_bytes"]
			if count || size || seats["complete"] != false {
				t.Errorf("seats = %v, want no figures and complete false", seats)
			}
		})
	}
}

func TestVitalsGroupNamesTheFiguresMember(t *testing.T) {
	for _, tt := range []struct {
		bAt                     time.Time
		from, name, other, says string
	}{
		{memberAt.Add(time.Minute), "b", "box-two", "a", "a reports box-one"},
		{memberAt.Add(-time.Minute), "a", "box-one", "b", "b reports box-two"},
	} {
		a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 1})
		b := socketOf(t, member{host: "box-two", id: "id1", pid: 2, seats: 1, at: tt.bAt})
		text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
		wantIn(t, text, "computer "+tt.name+" (a, b), "+tt.says)
		if len(computers) != 1 || computers[0]["hostname"] != tt.name || computers[0]["figures_from"] != tt.from {
			t.Fatalf("computers = %v, want hostname %s from %s", computers, tt.name, tt.from)
		}
		others, _ := json.Marshal(computers[0]["other_hostnames"])
		wantIn(t, string(others), `"cluster":"`+tt.other+`"`)
	}
}

func TestVitalsGroupKeepsProcessRowsPerCluster(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 1, edit: func(s *hostvitals.Snapshot) {
		s.Thresholds[3].State, s.Thresholds[3].Detail = "over", "hog-of-a (pid 5) 30.0 GiB"
		s.Top = []hostvitals.Proc{{PID: 5, Name: "hog-of-a"}}
		s.Thresholds = append(s.Thresholds, hostvitals.Threshold{Name: "new row", Line: "no line", State: "none", Detail: "unknown to the client"})
	}})
	b := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: 1, at: memberAt.Add(time.Minute)})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, text, "a: hog-of-a (pid 5) 30.0 GiB", "a: unknown to the client", "top processes, a (seats known to a only)", "top processes, b (seats known to b only)")
	if n := len(linesWith(text, "process RSS")); n != 2 {
		t.Errorf("process RSS appears %d times, want one per cluster:\n%s", n, text)
	}
	if len(computers) != 1 {
		t.Errorf("computers = %v, want one entry for both", computers)
	}
}

func TestVitalsGroupLabelsWhatOneDaemonCannotKnow(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 1})
	b := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: 1, edit: func(s *hostvitals.Snapshot) {
		s.Thresholds[4].State = "gap"
	}})
	text, _, _ := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, text, "orphans, a:", "a: login of box-one", "b: login of box-one")
	if strings.Contains(text, "orphans, b:") {
		t.Errorf("an orphan list from a member whose orphan rows are a gap:\n%s", text)
	}
	row := linesWith(text, "Acme Helper")
	if len(row) == 0 || !strings.HasSuffix(strings.TrimRight(row[0], " "), "?") {
		t.Errorf("an unmatched seat does not read ?: %q\n%s", row, text)
	}
}

func TestVitalsNeverPrintsTheIdentity(t *testing.T) {
	const id, pid, started = "SENTINEL-ID", 424242, "2031-07-08T09:10:11Z"
	a := socketOf(t, member{host: "box-one", id: id, pid: pid, started: started, seats: 1})
	b := socketOf(t, member{host: "box-one", id: id, pid: pid + 1, started: started, seats: 1})
	_, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	all := everything(t, "a")
	for _, secret := range []string{id, "424242", "424243", "2031-07-08", "identity", "boot_id"} {
		if strings.Contains(all, secret) {
			t.Errorf("%q is printed:\n%s", secret, all)
		}
	}
	if len(computers) != 1 {
		t.Errorf("computers = %v, want one group", computers)
	}
}

func TestVitalsMalformedIdentityIsNoID(t *testing.T) {
	const secret = "SENTINEL-BAD"
	for name, identity := range map[string]any{
		"not an object":   secret,
		"wrong type":      map[string]any{"boot_id_hash": secret, "pid": secret, "started_at": "2026-11-20T00:00:00Z"},
		"no pid":          map[string]any{"boot_id_hash": secret, "started_at": "2026-11-20T00:00:00Z"},
		"zero start time": map[string]any{"boot_id_hash": secret, "pid": 4, "started_at": "0001-01-01T00:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			a := socketOf(t, member{host: "box-one", id: secret, pid: 1, seats: 1})
			b := socketOf(t, member{host: "box-one", identity: identity, seats: 1})
			text, doc, computers := readGroups(t, cluster("a", a), cluster("b", b))
			if all := doc + everything(t, "b"); strings.Contains(all, secret) {
				t.Errorf("the malformed identity is printed:\n%s", all)
			}
			wantIn(t, text, "cluster b:", "swap used")
			if len(computers) != 2 {
				t.Errorf("computers = %v, want one entry for each", computers)
			}
		})
	}
}

// Guard: it passes before grouping exists, and fails a build that groups by
// name.
func TestVitalsSameNameDifferentIDStaysApart(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 1})
	b := socketOf(t, member{host: "box-one", id: "id2", pid: 2, seats: 1})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, text, "cluster a:", "cluster b:")
	if strings.Contains(text, "computer ") || len(computers) != 2 {
		t.Errorf("a name grouped two computers:\n%s\n%v", text, computers)
	}
}

// Guard: two clusters with no id are not equal.
func TestVitalsWithoutAnIDNeverGroups(t *testing.T) {
	a := socketOf(t, member{host: "box-one", seats: 1})
	b := socketOf(t, member{host: "box-one", id: "", pid: 1, seats: 1})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, text, "cluster a:", "cluster b:")
	if strings.Contains(text, "computer ") || len(computers) != 2 {
		t.Errorf("clusters with no id were grouped:\n%s\n%v", text, computers)
	}
}

// socketInTurn serves each reply in turn, over and over, on one socket.
func socketInTurn(t *testing.T, members ...member) string {
	t.Helper()
	replies := make([]daemonrpc.Response, len(members))
	for i, m := range members {
		replies[i] = m.reply(t)
	}
	socket := filepath.Join(shorttmp.Dir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for i := 0; ; i++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var req daemonrpc.Request
			if err := json.NewDecoder(c).Decode(&req); err == nil {
				_ = json.NewEncoder(c).Encode(replies[i%len(replies)])
			}
			_ = c.Close()
		}
	}()
	return socket
}

// One socket under two names that answers with two pids: shared evidence alone
// does not prove one daemon.
func TestVitalsGroupSharedEvidenceWithAnotherPidIsNotProven(t *testing.T) {
	one := member{host: "box-one", id: "id1", pid: 9, seats: 5}
	two := one
	two.pid, two.seats = 10, 2
	sock := socketInTurn(t, one, two)
	text, _, computers := readGroups(t, cluster("a", sock), cluster("b", sock))
	wantIn(t, text, "seat memory unknown: b may be the same daemon as a")
	if _, ok := seatsOf(t, computers)["count"]; ok {
		t.Errorf("computers = %v, want no count", computers)
	}
}

func TestVitalsGroupDoubtBeatsAPartialSum(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 9, seats: 5})
	b := socketOf(t, member{host: "box-one", id: "id1", pid: 9, seats: 5})
	c := socketOf(t, member{host: "box-one", id: "id1", pid: 3, seats: -1})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b), cluster("c", c))
	wantIn(t, text, "seat memory unknown: b may be the same daemon as a")
	if strings.Contains(text, "at least") {
		t.Errorf("a doubtful sum reads at least:\n%s", text)
	}
	if _, ok := seatsOf(t, computers)["count"]; ok {
		t.Errorf("computers = %v, want no count", computers)
	}
}

func TestVitalsGroupWithNoSamplePrintsNoFigures(t *testing.T) {
	off := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: -1, edit: func(s *hostvitals.Snapshot) { *s = hostvitals.Snapshot{} }})
	early := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: -1, edit: func(s *hostvitals.Snapshot) { *s = hostvitals.Snapshot{Enabled: true} }})
	text, _, computers := readGroups(t, cluster("a", off), cluster("b", early))
	wantIn(t, text, "computer box-one (a, b)", "no figures: a: vitals are off; b: no sample yet")
	for _, not := range []string{"swap used", "seat memory", "0 seats"} {
		if strings.Contains(text, not) {
			t.Errorf("a group with no sample prints %q:\n%s", not, text)
		}
	}
	seats := seatsOf(t, computers)
	_, count := seats["count"]
	_, size := seats["rss_bytes"]
	if count || size || seats["complete"] != false {
		t.Errorf("seats = %v, want no figures and complete false", seats)
	}
	if from, ok := computers[0]["figures_from"]; ok {
		t.Errorf("figures_from = %v with no sample", from)
	}
}

func TestVitalsGroupListsSameAndMaybe(t *testing.T) {
	one := member{host: "box-one", id: "id1", pid: 9, seats: 1}
	shared := socketOf(t, one)
	for _, tt := range []struct{ b, same, maybe string }{
		{shared, `[["a","b"]]`, `[]`},
		{socketOf(t, one), `[]`, `[["a","b"]]`},
	} {
		a := shared
		_, _, computers := readGroups(t, cluster("a", a), cluster("b", tt.b))
		if len(computers) != 1 {
			t.Fatalf("computers = %v, want one entry", computers)
		}
		for key, want := range map[string]string{"same_daemon": tt.same, "maybe_same_daemon": tt.maybe} {
			got, _ := json.Marshal(computers[0][key])
			if string(got) != want {
				t.Errorf("%s = %s, want %s", key, got, want)
			}
		}
	}
}

// The ssh form of the evidence is the verified host key with the remote path,
// whatever address reached it.
func TestGroupVitalsSSHEvidence(t *testing.T) {
	started := memberAt.Add(-time.Hour)
	entry := func(name, addr, key string, pid int) vitalsMember {
		return vitalsMember{
			cluster: name, id: "id1", pid: pid, started: started, sampled: memberAt,
			evidence: []string{addr, daemonKey(addr, key)},
		}
	}
	a := entry("a", "ssh://op@one/run/m.sock", "SHA256:k", 9)
	for _, tt := range []struct {
		name           string
		b              vitalsMember
		daemons, maybe int
	}{
		{"same key and path, another address", entry("b", "ssh://op@two/run/m.sock", "SHA256:k", 9), 1, 0},
		{"same key, another path", entry("b", "ssh://op@two/run/other.sock", "SHA256:k", 9), 2, 1},
		{"same key and path, another pid", entry("b", "ssh://op@two/run/m.sock", "SHA256:k", 10), 2, 1},
		{"another key and pid", entry("b", "ssh://op@two/run/m.sock", "SHA256:j", 10), 2, 0},
	} {
		got := groupVitals([]vitalsMember{a, tt.b})
		if len(got) != 1 || len(got[0].daemons) != tt.daemons || len(got[0].maybe) != tt.maybe {
			t.Errorf("%s: groups = %+v, want one group of %d daemons with %d doubts", tt.name, got, tt.daemons, tt.maybe)
		}
	}
}

// A starting cluster answers, so it has figures, and it keeps the next step
// that says they may be incomplete.
func TestGetVitalsAllClustersStartingClusterKeepsItsNextStep(t *testing.T) {
	resp := snapshotResponse(t, sampledSnapshot())
	resp.Starting = true
	sock, _ := vitalsFakeDaemon(t, resp)
	clusterConfig(t, config.Cluster{Name: "a", Socket: sock})

	code, out, errOut := runFanGet(t, "get", "vitals", "--all-clusters", "-o", "json")
	if code != exitPartial {
		t.Fatalf("exit %d, want %d; stderr %q", code, exitPartial, errOut)
	}
	var doc vitalsFanOutDocument
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if len(doc.Clusters) != 1 || doc.Clusters[0].Outcome != outcomeStarting {
		t.Fatalf("clusters = %+v, want one starting", doc.Clusters)
	}
	if got, want := doc.Clusters[0].Next, nextStep(outcomeStarting); got != want {
		t.Errorf("next = %q, want %q", got, want)
	}
}

// noSeats checks that the only computers entry has no seat figures.
func noSeats(t *testing.T, computers []map[string]any) {
	t.Helper()
	seats := seatsOf(t, computers)
	_, count := seats["count"]
	_, size := seats["rss_bytes"]
	if count || size || seats["complete"] != false {
		t.Errorf("seats = %v, want no figures and complete false", seats)
	}
}

// A sample far behind the newest in its group is never added: the total reads
// "at least", and everything printed for that member carries its age.
func TestVitalsGroupLeavesAnOldSampleOutOfTheSum(t *testing.T) {
	old := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 2, at: memberAt.Add(-24 * time.Hour)})
	fresh := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: 3})
	text, _, computers := readGroups(t, cluster("a", old), cluster("b", fresh))
	line := strings.Join(linesWith(text, "seat memory"), "\n")
	wantIn(t, line, "at least 3 seats, 12.0 GiB, from b", "no current figure from a (sample ", " old)")
	if strings.Contains(line, "%") {
		t.Errorf("a partial sum carries a percentage: %q", line)
	}
	seats := seatsOf(t, computers)
	if seats["count"] != float64(3) || seats["rss_bytes"] != float64(3<<32) || seats["complete"] != false {
		t.Errorf("seats = %v, want 3, %d and complete false", seats, uint64(3<<32))
	}
	wantIn(t, text, "top processes, a, sample ", "orphans, a, sample ")
	for _, l := range linesWith(text, "login of box-one") {
		if strings.Contains(l, "a, sample ") == strings.Contains(l, "b: ") {
			t.Errorf("the old member's row carries no age, or the fresh one does: %q", l)
		}
	}
	for _, not := range []string{"top processes, b, sample ", "orphans, b, sample ", "b, sample "} {
		if strings.Contains(text, not) {
			t.Errorf("the fresh member reads as old (%q):\n%s", not, text)
		}
	}
}

// Three minutes behind is still current; more is not.
func TestVitalsGroupOldSampleLine(t *testing.T) {
	for _, tt := range []struct {
		behind   time.Duration
		count    float64
		complete bool
	}{{3 * time.Minute, 5, true}, {3*time.Minute + time.Second, 3, false}} {
		a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 2, at: memberAt.Add(-tt.behind)})
		b := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: 3})
		_, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
		if seats := seatsOf(t, computers); seats["count"] != tt.count || seats["complete"] != tt.complete {
			t.Errorf("%s behind: seats = %v, want %v and complete %v", tt.behind, seats, tt.count, tt.complete)
		}
	}
}

// Doubt comes before age: leaving the old one of a pair out must not turn
// "unknown" into "at least".
func TestVitalsGroupDoubtBeatsAnOldSample(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 9, seats: 5, at: memberAt.Add(-24 * time.Hour)})
	b := socketOf(t, member{host: "box-one", id: "id1", pid: 9, seats: 5})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, text, "seat memory unknown: b may be the same daemon as a")
	if strings.Contains(text, "at least") {
		t.Errorf("a doubtful sum reads at least:\n%s", text)
	}
	noSeats(t, computers)
}

// With no current figure left the sum is unknown, never the old figure.
func TestVitalsGroupWithOnlyAnOldFigureIsUnknown(t *testing.T) {
	a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 2, at: memberAt.Add(-24 * time.Hour)})
	b := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: -1})
	text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
	wantIn(t, strings.Join(linesWith(text, "seat memory"), "\n"), "seat memory unknown: no figure from b", "no current figure from a (sample ")
	noSeats(t, computers)
}

// A member that sends one seat field without the other sends no figure.
func TestVitalsGroupOneSeatFieldAloneIsNoFigure(t *testing.T) {
	for _, without := range []string{"seat_count", "seat_rss_bytes"} {
		a := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 2})
		b := socketOf(t, member{host: "box-one", id: "id1", pid: 2, seats: 3, without: without})
		text, _, computers := readGroups(t, cluster("a", a), cluster("b", b))
		wantIn(t, text, "at least 2 seats, 8.0 GiB, from a; no figure from b")
		if seats := seatsOf(t, computers); seats["count"] != float64(2) || seats["complete"] != false {
			t.Errorf("without %s: seats = %v", without, seats)
		}
	}
}

// Two names of one daemon read different samples: the newer one's figures are
// used, and a newer one without a figure leaves the older unused.
func TestVitalsGroupOneDaemonSpeaksThroughItsNewestSample(t *testing.T) {
	older := member{host: "box-one", id: "id1", pid: 1, seats: 2}
	newer := older
	newer.seats, newer.at = 7, memberAt.Add(time.Minute)
	sock := socketInTurn(t, older, newer)
	text, _, computers := readGroups(t, cluster("a", sock), cluster("b", sock))
	wantIn(t, text, "7 seats", "sampled 2026-11-20T21:56:00Z")
	if seats := seatsOf(t, computers); seats["count"] != float64(7) || seats["complete"] != true {
		t.Errorf("seats = %v, want the newer sample's 7", seats)
	}

	newer.seats = -1
	sock = socketInTurn(t, older, newer)
	text, _, computers = readGroups(t, cluster("a", sock), cluster("b", sock))
	wantIn(t, text, "seat memory unknown: no figure from a, b")
	noSeats(t, computers)
}

// On equal sample times the cluster named first supplies the figures.
func TestVitalsGroupTieGoesToTheFirstNamed(t *testing.T) {
	one := socketOf(t, member{host: "box-one", id: "id1", pid: 1, seats: 1})
	two := socketOf(t, member{host: "box-two", id: "id1", pid: 2, seats: 1})
	for _, tt := range []struct {
		first, second config.Cluster
		name          string
	}{
		{cluster("a", one), cluster("b", two), "box-one"},
		{cluster("a", two), cluster("b", one), "box-two"},
	} {
		_, _, computers := readGroups(t, tt.first, tt.second)
		if len(computers) != 1 || computers[0]["figures_from"] != "a" || computers[0]["hostname"] != tt.name {
			t.Errorf("computers = %v, want %s from a", computers, tt.name)
		}
	}
}

// One daemon reached by its socket and by mrvl:// gives two kinds of evidence,
// so nothing proves it is one and it is not added twice.
func TestGroupVitalsSocketAndMRVLAreNotProvenOne(t *testing.T) {
	sock := socketOf(t, member{host: "box-one", id: "id1", pid: 9, seats: 1})
	entry := func(name, addr string) vitalsMember {
		return vitalsMember{
			cluster: name, id: "id1", pid: 9, started: memberAt.Add(-time.Hour), sampled: memberAt,
			evidence: []string{addr, daemonKey(addr, "SHA256:k")},
		}
	}
	got := groupVitals([]vitalsMember{entry("a", sock), entry("b", "mrvl://op@one:6785")})
	if len(got) != 1 || len(got[0].daemons) != 2 || len(got[0].maybe) != 1 {
		t.Errorf("groups = %+v, want one group of 2 daemons with 1 doubt", got)
	}
}
