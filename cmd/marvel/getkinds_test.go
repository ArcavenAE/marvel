package main

import (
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
