package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// runGetBounded runs `marvel get` and fails the test if it has not returned in
// a few seconds, so a refusal that does not come cannot hang the suite.
func runGetBounded(t *testing.T, args ...string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := runGet(t, args...)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("get %v did not return within 5s", args)
		return nil
	}
}

// An unknown kind exits nonzero before any daemon is asked, and its error names
// every kind in the table, so the user sees what is valid.
func TestGetUnknownKindListsKinds(t *testing.T) {
	err := runGetBounded(t, "pods")
	if err == nil {
		t.Fatal("get pods succeeded, want an error for an unknown kind")
	}
	for _, name := range daemonrpc.GetKindNames() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the unknown-kind error %q does not name the kind %q", err, name)
		}
	}
}

// -w on a kind with no watch exits nonzero and names the kinds it can watch.
func TestGetWatchRefusesNonSessionKind(t *testing.T) {
	err := runGetBounded(t, "teams", "-w")
	if err == nil {
		t.Fatal("get teams -w succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "does not support --watch") || !strings.Contains(err.Error(), "sessions") {
		t.Errorf("the refusal is %q, want it to say get teams does not support --watch and name sessions", err)
	}
}

// The help text's one-line list is the table's kinds, no more and no fewer.
func TestGetHelpNamesTableKinds(t *testing.T) {
	want := "List resources (" + strings.Join(daemonrpc.GetKindNames(), ", ") + ")"
	if got := getCmd().Short; got != want {
		t.Errorf("get --help Short = %q, want %q", got, want)
	}
}

// Every kind the table lists as a plain get kind has a printer, so none falls
// through to "no printer" now that the raw JSON fallback is gone. The kinds
// that read another RPC or have their own path (vitals, account-readings,
// account-logins) are covered by their own tests.
func TestGetEveryPlainTableKindHasAPrinter(t *testing.T) {
	bodies := map[string]any{}
	var names []string
	for _, k := range daemonrpc.GetKinds {
		switch {
		case k.Hidden, k.Method != daemonrpc.MethodGet, strings.HasPrefix(k.Name, "account-"), k.Name == "sessions":
			continue
		}
		bodies[k.Name] = []any{}
		names = append(names, k.Name)
	}
	cannedDaemon(t, bodies)
	for _, name := range names {
		if _, err := runGet(t, name); err != nil && strings.Contains(err.Error(), "no printer") {
			t.Errorf("get %s: %v", name, err)
		}
	}
}

// A kind with no fan-out refuses --all-clusters before any dial, and the
// refusal names the kinds that have it.
func TestGetFanOutRefusesNonFanOutKind(t *testing.T) {
	err := runGetBounded(t, "workspaces", "--all-clusters")
	if err == nil {
		t.Fatal("get workspaces --all-clusters succeeded, want a refusal")
	}
	for _, name := range daemonrpc.FanOutKindNames() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal %q does not name %q, a kind that fans out", err, name)
		}
	}
}

// The fan-out column drives clusterSet: a kind whose column is set is let
// through, one whose column is clear is refused, and the refusal names the
// kinds the column holds at that moment. The table is changed for this test
// only, so it fails when clusterSet keeps its own list.
func TestClusterSetReadsTheFanOutColumn(t *testing.T) {
	oldKinds, oldCluster := slices.Clone(daemonrpc.GetKinds), clusterName
	t.Cleanup(func() { daemonrpc.GetKinds, clusterName = oldKinds, oldCluster })
	set := func(name string, fan bool) {
		for i := range daemonrpc.GetKinds {
			if daemonrpc.GetKinds[i].Name == name {
				daemonrpc.GetKinds[i].FanOut = fan
			}
		}
	}
	clusterName = "a,b"

	set("teams", true)
	if _, fan, err := clusterSet("teams", false); err != nil || !fan {
		t.Errorf("teams with its fan-out column set: fan %v, err %v, want it let through", fan, err)
	}
	set("teams", false)
	set("sessions", false)
	_, _, err := clusterSet("sessions", false)
	if err == nil {
		t.Fatal("sessions with its fan-out column clear was let through")
	}
	if strings.Contains(err.Error(), "sessions") {
		t.Errorf("the refusal %q names sessions, whose column is clear", err)
	}
}
