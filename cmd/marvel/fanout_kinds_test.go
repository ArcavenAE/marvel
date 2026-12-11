package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

// get schedules across a cluster set (aae-orc-j58qn, the schedules slice).
// An outcome row per cluster is a row of the table on stdout, with the
// cluster's name first and how its read ended last; the stderr status line
// stays as get sessions prints it.

func scheduleFixture() []api.ScheduleRow {
	return []api.ScheduleRow{{
		Workspace: "w", Team: "t", Role: "nightly", Cron: "0 3 * * *", Timezone: "UTC",
		State: "waiting", NextFireAt: time.Now().Add(2 * time.Hour),
	}}
}

// schedTableRows splits a printed table into the fields of each line.
func schedTableRows(out string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		rows = append(rows, strings.Fields(line))
	}
	return rows
}

// schedClusterRow is the first row whose first cell is the cluster's name.
func schedClusterRow(out, cluster string) []string {
	for _, r := range schedTableRows(out)[1:] {
		if len(r) > 0 && r[0] == cluster {
			return r
		}
	}
	return nil
}

func TestGetFanOutDeadClusterPrintsOutcomeRow(t *testing.T) {
	fastTimer(t, 400*time.Millisecond)
	a := startFake(t, fakeAnswers, scheduleFixture())
	clusterConfig(t,
		config.Cluster{Name: "a", Socket: a.sock},
		config.Cluster{Name: "b", Socket: filepath.Join(t.TempDir(), "absent.sock")},
	)
	code, stdout, stderr := runFanGet(t, "get", "schedules", "--cluster", "a,b")
	if code != 10 {
		t.Errorf("exit = %d, want 10 (one answered, one did not)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	head := schedTableRows(stdout)[0]
	if len(head) == 0 || head[0] != "CLUSTER" {
		t.Fatalf("the table does not start with a CLUSTER column:\n%s", stdout)
	}
	if last := head[len(head)-1]; last != "READ" {
		t.Errorf("the table's last column = %q, want READ (OUTCOME is the last run of a role)\n%s", last, stdout)
	}
	live := schedClusterRow(stdout, "a")
	if live == nil || !strings.Contains(strings.Join(live, " "), "nightly") {
		t.Errorf("the live cluster's schedule row is missing:\n%s", stdout)
	}
	dead := schedClusterRow(stdout, "b")
	if dead == nil {
		t.Fatalf("no row for the dead cluster:\n%s", stdout)
	}
	if got := dead[len(dead)-1]; got != "unreachable" {
		t.Errorf("the dead cluster's read cell = %q, want unreachable\n%s", got, stdout)
	}
	if !strings.Contains(stderr, "marvel: cluster b: unreachable") {
		t.Errorf("the status line for the dead cluster is missing from stderr:\n%s", stderr)
	}
}

func TestGetFanOutAllDeadPrintsOutcomeRows(t *testing.T) {
	d := t.TempDir()
	clusterConfig(t,
		config.Cluster{Name: "a", Socket: filepath.Join(d, "a.sock")},
		config.Cluster{Name: "b", Socket: filepath.Join(d, "b.sock")},
	)
	code, stdout, stderr := runFanGet(t, "get", "schedules", "--cluster", "a,b")
	if code != 6 {
		t.Errorf("exit = %d, want 6 (every cluster unreachable)\nstderr:\n%s", code, stderr)
	}
	for _, name := range []string{"a", "b"} {
		r := schedClusterRow(stdout, name)
		if r == nil {
			t.Errorf("no outcome row for cluster %s:\n%s", name, stdout)
			continue
		}
		if got := r[len(r)-1]; got != "unreachable" {
			t.Errorf("cluster %s read cell = %q, want unreachable", name, got)
		}
	}
	if strings.Contains(stdout, "no scheduled roles") {
		t.Errorf("an all-dead set printed the empty-table sentence:\n%s", stdout)
	}
}

func TestGetFanOutAnsweringClusterWithNoSchedulesStillHasARow(t *testing.T) {
	a := startFake(t, fakeAnswers, []api.ScheduleRow{})
	b := startFake(t, fakeAnswers, scheduleFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	code, stdout, stderr := runFanGet(t, "get", "schedules", "--cluster", "a,b")
	if code != 0 {
		t.Errorf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	r := schedClusterRow(stdout, "a")
	if r == nil {
		t.Fatalf("a cluster that answered with no scheduled roles has no row:\n%s", stdout)
	}
	if got := r[len(r)-1]; got != "answered" {
		t.Errorf("read cell = %q, want answered", got)
	}
}

func TestGetFanOutSchedulesAsksForSchedules(t *testing.T) {
	a := startFake(t, fakeAnswers, scheduleFixture())
	b := startFake(t, fakeAnswers, scheduleFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	if code, _, stderr := runFanGet(t, "get", "schedules", "--cluster", "a,b"); code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	for name, f := range map[string]*fakeCluster{"a": a, "b": b} {
		asked := f.params()
		if len(asked) != 1 || !strings.Contains(string(asked[0]), `"resource_type":"schedules"`) {
			t.Errorf("cluster %s was asked %v, want one get for schedules", name, asked)
		}
	}
}

func TestGetFanOutSchedulesRefusals(t *testing.T) {
	a := startFake(t, fakeAnswers, scheduleFixture())
	b := startFake(t, fakeAnswers, scheduleFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"-o", []string{"get", "schedules", "--cluster", "a,b", "-o", "json"}, `not "schedules"`},
		{"--columns", []string{"get", "schedules", "--cluster", "a,b", "--columns", "key"}, "--columns applies to get sessions only"},
		{"--load", []string{"get", "schedules", "--cluster", "a,b", "--load"}, "--load applies to get teams only"},
	}
	for _, c := range cases {
		code, _, stderr := runFanGet(t, c.args...)
		if code != 1 || !strings.Contains(stderr, c.want) {
			t.Errorf("%s: exit = %d, stderr %q, want exit 1 naming %q", c.name, code, stderr, c.want)
		}
	}
	if n := a.conns() + b.conns(); n != 0 {
		t.Errorf("%d connections made by refused commands, want 0", n)
	}
}

// A schedule row comes from another daemon, so a cell holding an escape or a
// bidi control is drawn as the placeholder, as get sessions draws a remote
// name.
func TestGetFanOutSchedulesDrawsRemoteText(t *testing.T) {
	rows := scheduleFixture()
	rows[0].Role = "n\x1b[2Jight\u202ely"
	a := startFake(t, fakeAnswers, rows)
	b := startFake(t, fakeAnswers, scheduleFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	code, stdout, stderr := runFanGet(t, "get", "schedules", "--cluster", "a,b")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	drawnClean(t, "the schedules fan-out table", stdout)
}
