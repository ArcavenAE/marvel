package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The probe runs its one command and reports only whether it exited cleanly.
// The command's name and arguments are pinned by the exec inventory in
// limitwiring_exec_test.go, since the runner takes none.
func TestProbeKeychainReportsACleanRunAsReadable(t *testing.T) {
	t.Parallel()
	calls := 0
	got := probeKeychain("darwin", func() error { calls++; return nil })
	if want := (api.KeychainAccess{Supported: true, Readable: true}); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}
	if calls != 1 {
		t.Errorf("the probe ran its command %d times, want 1", calls)
	}
}

func TestProbeKeychainReportsAFailedRunAsNotReadable(t *testing.T) {
	t.Parallel()
	got := probeKeychain("darwin", func() error { return errors.New("exit status 36") })
	if want := (api.KeychainAccess{Supported: true, Readable: false, Detail: "did not run"}); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}
}

func TestProbeKeychainAsksNothingOffMacOS(t *testing.T) {
	t.Parallel()
	called := false
	got := probeKeychain("linux", func() error { called = true; return nil })
	if got != (api.KeychainAccess{}) {
		t.Errorf("linux answer = %+v, want Supported false", got)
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
	d.keychainRun = func() error { return nil }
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

	d.keychainRun = func() error { return errors.New("denied") }
	resp = d.handleGet(mustMarshal(t, daemonrpc.GetParams{ResourceType: "keychain-access"}))
	got = api.KeychainAccess{}
	if err := json.Unmarshal(resp.Result, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if want := (api.KeychainAccess{Supported: true, Readable: false, Detail: "did not run"}); got != want {
		t.Errorf("answer with a failing probe = %+v, want %+v", got, want)
	}
}

// The program is one absolute path and the timeout is bounded (director message
// 01M9H2FYGVC9738F9C3A1VMQBW, condition 2). The argument is pinned by the exec
// inventory.
func TestKeychainProbeProgramIsOneAbsolutePathWithABoundedTimeout(t *testing.T) {
	t.Parallel()
	if securityProgram != "/usr/bin/security" {
		t.Errorf("securityProgram = %q, want /usr/bin/security", securityProgram)
	}
	if keychainProbeTimeout <= 0 || keychainProbeTimeout > 10*time.Second {
		t.Errorf("keychainProbeTimeout = %v, want a bound of at most 10s", keychainProbeTimeout)
	}
}

// A failed probe reaches the answer as a class and never as the error's text.
func TestProbeKeychainNamesHowItFailed(t *testing.T) {
	t.Parallel()
	exit := exec.Command("/bin/sh", "-c", "exit 36").Run()
	cases := []struct {
		err  error
		want string
	}{
		{exit, "exit status 36"},
		{context.DeadlineExceeded, "timed out"},
		{fmt.Errorf("fork/exec /usr/bin/security: %w", fs.ErrNotExist), "program not found"},
		{errors.New("something with /Users/someone/secret in it"), "did not run"},
	}
	for _, c := range cases {
		got := probeKeychain("darwin", func() error { return c.err })
		if got.Readable || got.Detail != c.want {
			t.Errorf("err %v: answer = %+v, want not readable with detail %q", c.err, got, c.want)
		}
	}
}
