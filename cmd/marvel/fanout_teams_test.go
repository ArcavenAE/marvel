package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

// get teams across a cluster set (aae-orc-j58qn, the teams slice). Same shape as
// the schedules slice: a CLUSTER column first, how the cluster's read ended last,
// and a row for a cluster that gave no rows, so a missing cluster shows in the
// table and not only on stderr.

func teamFixture() []api.Team {
	return []api.Team{{
		Workspace: "w", Name: "t",
		Roles: []api.Role{{Name: "builder", Replicas: 2, Runtime: api.Runtime{Name: "claude"}}},
	}}
}

func TestGetFanOutTeamsDeadClusterPrintsOutcomeRow(t *testing.T) {
	fastTimer(t, 400*time.Millisecond)
	a := startFake(t, fakeAnswers, teamFixture())
	clusterConfig(t,
		config.Cluster{Name: "a", Socket: a.sock},
		config.Cluster{Name: "b", Socket: filepath.Join(t.TempDir(), "absent.sock")},
	)
	code, stdout, stderr := runFanGet(t, "get", "teams", "--cluster", "a,b")
	if code != 10 {
		t.Errorf("exit = %d, want 10 (one answered, one did not)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	head := schedTableRows(stdout)[0]
	if len(head) == 0 || head[0] != "CLUSTER" {
		t.Fatalf("the table does not start with a CLUSTER column:\n%s", stdout)
	}
	if last := head[len(head)-1]; last != "READ" {
		t.Errorf("the table's last column = %q, want READ\n%s", last, stdout)
	}
	live := schedClusterRow(stdout, "a")
	if live == nil || !strings.Contains(strings.Join(live, " "), "builder") {
		t.Errorf("the live cluster's team row is missing:\n%s", stdout)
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

func TestGetFanOutTeamsAllDeadPrintsOutcomeRows(t *testing.T) {
	d := t.TempDir()
	clusterConfig(t,
		config.Cluster{Name: "a", Socket: filepath.Join(d, "a.sock")},
		config.Cluster{Name: "b", Socket: filepath.Join(d, "b.sock")},
	)
	code, stdout, stderr := runFanGet(t, "get", "teams", "--cluster", "a,b")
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
}

func TestGetFanOutTeamsAnsweringClusterWithNoTeamsStillHasARow(t *testing.T) {
	a := startFake(t, fakeAnswers, []api.Team{})
	b := startFake(t, fakeAnswers, teamFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	code, stdout, stderr := runFanGet(t, "get", "teams", "--cluster", "a,b")
	if code != 0 {
		t.Errorf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	r := schedClusterRow(stdout, "a")
	if r == nil {
		t.Fatalf("a cluster that answered with no teams has no row:\n%s", stdout)
	}
	if got := r[len(r)-1]; got != "answered" {
		t.Errorf("read cell = %q, want answered", got)
	}
}

// A team with no roles prints no row in a single read, so a cluster whose only
// teams hold no roles reads like an empty one: one row with dashes.
func TestGetFanOutTeamsAClusterWithOnlyRolelessTeamsHasARow(t *testing.T) {
	a := startFake(t, fakeAnswers, []api.Team{{Workspace: "w", Name: "bare"}})
	b := startFake(t, fakeAnswers, teamFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	_, stdout, _ := runFanGet(t, "get", "teams", "--cluster", "a,b")
	if r := schedClusterRow(stdout, "a"); r == nil {
		t.Errorf("a cluster whose teams hold no roles has no row:\n%s", stdout)
	}
}

func TestGetFanOutTeamsAsksForTeams(t *testing.T) {
	a := startFake(t, fakeAnswers, teamFixture())
	b := startFake(t, fakeAnswers, teamFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	if code, _, stderr := runFanGet(t, "get", "teams", "--cluster", "a,b"); code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	for name, f := range map[string]*fakeCluster{"a": a, "b": b} {
		asked := f.params()
		if len(asked) != 1 || !strings.Contains(string(asked[0]), `"resource_type":"teams"`) {
			t.Errorf("cluster %s was asked %v, want one get for teams", name, asked)
		}
	}
}

// The refusals are the ones get schedules gives, raised before any dial.
// --load is refused on a fan-out as it was before this slice, when the whole
// list was refused.
func TestGetFanOutTeamsRefusals(t *testing.T) {
	a := startFake(t, fakeAnswers, teamFixture())
	b := startFake(t, fakeAnswers, teamFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"-o", []string{"get", "teams", "--cluster", "a,b", "-o", "json"}, "-o is not built for get teams across clusters"},
		{"--columns", []string{"get", "teams", "--cluster", "a,b", "--columns", "key"}, "--columns applies to get sessions only"},
		{"--load", []string{"get", "teams", "--cluster", "a,b", "--load"}, "--load is not built for get teams across clusters"},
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

// A team row comes from another daemon, so a cell holding an escape or a bidi
// control is drawn as the placeholder, as get sessions draws a remote name.
func TestGetFanOutTeamsDrawsRemoteText(t *testing.T) {
	rows := teamFixture()
	rows[0].Roles[0].Name = "b\x1b[2Juilder\u202ey"
	a := startFake(t, fakeAnswers, rows)
	b := startFake(t, fakeAnswers, teamFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	code, stdout, stderr := runFanGet(t, "get", "teams", "--cluster", "a,b")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	drawnClean(t, "the teams fan-out table", stdout)
}
