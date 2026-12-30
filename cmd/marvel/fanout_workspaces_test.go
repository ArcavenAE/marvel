package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

// get workspaces across a cluster set (aae-orc-j58qn, the workspaces slice).
// Same shape as the teams slice: a CLUSTER column first, how the cluster's read
// ended last, and a row for a cluster that gave no rows, so a missing cluster
// shows in the table and not only on stderr.

func workspaceFixture() []api.Workspace {
	return []api.Workspace{{Name: "alpha", CreatedAt: time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)}}
}

func TestGetFanOutWorkspacesDeadClusterPrintsOutcomeRow(t *testing.T) {
	fastTimer(t, 400*time.Millisecond)
	a := startFake(t, fakeAnswers, workspaceFixture())
	clusterConfig(t,
		config.Cluster{Name: "a", Socket: a.sock},
		config.Cluster{Name: "b", Socket: filepath.Join(t.TempDir(), "absent.sock")},
	)
	code, stdout, stderr := runFanGet(t, "get", "workspaces", "--cluster", "a,b")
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
	if live == nil || !strings.Contains(strings.Join(live, " "), "alpha") {
		t.Errorf("the live cluster's workspace row is missing:\n%s", stdout)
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

func TestGetFanOutWorkspacesAllDeadPrintsOutcomeRows(t *testing.T) {
	d := t.TempDir()
	clusterConfig(t,
		config.Cluster{Name: "a", Socket: filepath.Join(d, "a.sock")},
		config.Cluster{Name: "b", Socket: filepath.Join(d, "b.sock")},
	)
	code, stdout, stderr := runFanGet(t, "get", "workspaces", "--cluster", "a,b")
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

func TestGetFanOutWorkspacesAnsweringClusterWithNoWorkspacesStillHasARow(t *testing.T) {
	a := startFake(t, fakeAnswers, []api.Workspace{})
	b := startFake(t, fakeAnswers, workspaceFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	code, stdout, stderr := runFanGet(t, "get", "workspaces", "--cluster", "a,b")
	if code != 0 {
		t.Errorf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	r := schedClusterRow(stdout, "a")
	if r == nil {
		t.Fatalf("a cluster that answered with no workspaces has no row:\n%s", stdout)
	}
	if got := r[len(r)-1]; got != "answered" {
		t.Errorf("read cell = %q, want answered", got)
	}
}

func TestGetFanOutWorkspacesAsksForWorkspaces(t *testing.T) {
	a := startFake(t, fakeAnswers, workspaceFixture())
	b := startFake(t, fakeAnswers, workspaceFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	if code, _, stderr := runFanGet(t, "get", "workspaces", "--cluster", "a,b"); code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	for name, f := range map[string]*fakeCluster{"a": a, "b": b} {
		asked := f.params()
		if len(asked) != 1 || !strings.Contains(string(asked[0]), `"resource_type":"workspaces"`) {
			t.Errorf("cluster %s was asked %v, want one get for workspaces", name, asked)
		}
	}
}

// The age cell is the one a single read prints: the creation time to the
// minute, and "unknown" for a workspace that carries none.
func TestGetFanOutWorkspacesAgeCell(t *testing.T) {
	a := startFake(t, fakeAnswers, []api.Workspace{
		{Name: "dated", CreatedAt: time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)},
		{Name: "undated"},
	})
	b := startFake(t, fakeAnswers, workspaceFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	code, stdout, stderr := runFanGet(t, "get", "workspaces", "--cluster", "a,b")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	var dated, undated string
	for _, line := range strings.Split(stdout, "\n") {
		switch {
		case strings.Contains(line, "dated") && !strings.Contains(line, "undated"):
			dated = line
		case strings.Contains(line, "undated"):
			undated = line
		}
	}
	if !strings.Contains(dated, "2026-11-02 09:30") {
		t.Errorf("the dated workspace row = %q, want its creation time 2026-11-02 09:30", dated)
	}
	if !strings.Contains(undated, "unknown") {
		t.Errorf("the undated workspace row = %q, want unknown", undated)
	}
}

// The refusals are the ones get teams gives, raised before any dial.
func TestGetFanOutWorkspacesRefusals(t *testing.T) {
	a := startFake(t, fakeAnswers, workspaceFixture())
	b := startFake(t, fakeAnswers, workspaceFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"-o", []string{"get", "workspaces", "--cluster", "a,b", "-o", "json"}, "-o is not built for get workspaces across clusters"},
		{"--columns", []string{"get", "workspaces", "--cluster", "a,b", "--columns", "key"}, "--columns applies to get sessions only"},
		{"--load", []string{"get", "workspaces", "--cluster", "a,b", "--load"}, "--load applies to get teams only"},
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

// A workspace name comes from another daemon, so one holding an escape or a
// bidi control is drawn as the placeholder, as get sessions draws a remote name.
func TestGetFanOutWorkspacesDrawsRemoteText(t *testing.T) {
	rows := workspaceFixture()
	rows[0].Name = "al\x1b[2Jpha\u202ex"
	a := startFake(t, fakeAnswers, rows)
	b := startFake(t, fakeAnswers, workspaceFixture())
	clusterConfig(t, config.Cluster{Name: "a", Socket: a.sock}, config.Cluster{Name: "b", Socket: b.sock})
	code, stdout, stderr := runFanGet(t, "get", "workspaces", "--cluster", "a,b")
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, stderr)
	}
	drawnClean(t, "the workspaces fan-out table", stdout)
}
