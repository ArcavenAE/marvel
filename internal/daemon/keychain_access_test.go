package daemon

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The probe runs `security show-keychain-info` on the login keychain file and
// nothing else, and reports only whether it exited cleanly.
func TestProbeKeychainRunsOnlyTheSettingsCommand(t *testing.T) {
	t.Parallel()
	var name string
	var args []string
	got := probeKeychain("darwin", "/Users/someone", func(n string, a ...string) error {
		name, args = n, slices.Clone(a)
		return nil
	})
	if want := (api.KeychainAccess{Supported: true, Readable: true}); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}
	if name != "/usr/bin/security" {
		t.Errorf("ran %q, want /usr/bin/security", name)
	}
	wantArgs := []string{"show-keychain-info", "/Users/someone/Library/Keychains/login.keychain-db"}
	if !slices.Equal(args, wantArgs) {
		t.Errorf("args = %v, want %v (no item lookup, no -w, no -g)", args, wantArgs)
	}
}

func TestProbeKeychainReportsAFailedRunAsNotReadable(t *testing.T) {
	t.Parallel()
	got := probeKeychain("darwin", "/Users/someone", func(string, ...string) error {
		return errors.New("exit status 36")
	})
	if want := (api.KeychainAccess{Supported: true, Readable: false}); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}
}

func TestProbeKeychainAsksNothingOffMacOSOrWithNoHome(t *testing.T) {
	t.Parallel()
	called := false
	run := func(string, ...string) error { called = true; return nil }
	if got := probeKeychain("linux", "/home/someone", run); got != (api.KeychainAccess{}) {
		t.Errorf("linux answer = %+v, want Supported false", got)
	}
	got := probeKeychain("darwin", "", run)
	if want := (api.KeychainAccess{Supported: true, Readable: false}); got != want {
		t.Errorf("darwin with no home = %+v, want %+v", got, want)
	}
	if called {
		t.Error("the probe ran a program where it had nothing to ask")
	}
}

// The daemon answers get keychain-access from its own session, through the
// runner it holds, so a doctor run from any client asks the daemon and not
// itself.
func TestHandleGetAnswersKeychainAccess(t *testing.T) {
	d := newHandlerDaemon(t)
	d.keychainGOOS = "darwin"
	d.keychainRun = func(string, ...string) error { return nil }
	resp := d.handleGet(mustMarshal(t, daemonrpc.GetParams{ResourceType: "keychain-access"}))
	if resp.Error != "" {
		t.Fatalf("get keychain-access: %s", resp.Error)
	}
	var got api.KeychainAccess
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if want := (api.KeychainAccess{Supported: true, Readable: true}); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}

	d.keychainRun = func(string, ...string) error { return errors.New("denied") }
	resp = d.handleGet(mustMarshal(t, daemonrpc.GetParams{ResourceType: "keychain-access"}))
	got = api.KeychainAccess{}
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if want := (api.KeychainAccess{Supported: true, Readable: false}); got != want {
		t.Errorf("answer with a failing probe = %+v, want %+v", got, want)
	}
}
