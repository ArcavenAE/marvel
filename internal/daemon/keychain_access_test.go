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
	if keychainProbeTimeout != 5*time.Second {
		t.Errorf("keychainProbeTimeout = %v, want the ruled 5s bound (director message 01M9H2FYGV, condition 2)", keychainProbeTimeout)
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
		{killedBySignal(t), "ended by a signal"},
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

// killedBySignal returns the error of a process another party killed.
func killedBySignal(t *testing.T) error {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill sleep: %v", err)
	}
	return cmd.Wait()
}

// A run the timeout killed reads as a timeout, not as the signal that ended it.
// The mapping is the function under test: without it a killed run reads as an
// ended-by-signal failure whatever the context said.
func TestRunOutcomeReadsAKilledRunAgainstItsContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	killed := exec.CommandContext(ctx, "/bin/sleep", "30").Run()
	if killed == nil {
		t.Fatal("the sleep was not killed by the expired context")
	}
	if got := runOutcome(ctx, killed); !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("runOutcome(expired, killed) = %v, want the deadline", got)
	}
	if got := probeKeychain("darwin", func() error { return runOutcome(ctx, killed) }); got.Detail != "timed out" {
		t.Errorf("detail = %q, want timed out", got.Detail)
	}
	// A run that failed with the context still live keeps its own error.
	live, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	own := errors.New("exit status 36")
	if got := runOutcome(live, own); got != own {
		t.Errorf("runOutcome(live, err) = %v, want the run's own error", got)
	}
	if got := runOutcome(ctx, nil); got != nil {
		t.Errorf("runOutcome(expired, nil) = %v, want nil: a run that finished cleanly is readable", got)
	}
}

// keychainWithin bounds the run with a deadline it hands the runner, and reads a
// run the deadline ended as a timeout. The fake blocks until its context is
// done, with a safety stop so a context that never ends fails the test instead
// of hanging it. Mutants this kills: a bare run result, a dropped result, a
// runOutcome handed another context, and a ctx shadowed after WithTimeout.
func TestKeychainWithinBoundsTheRunAndReadsItsContext(t *testing.T) {
	t.Parallel()
	sawDeadline := false
	start := time.Now()
	got := keychainWithin(50*time.Millisecond, func(ctx context.Context) error {
		_, sawDeadline = ctx.Deadline()
		select {
		case <-ctx.Done():
			return errors.New("signal: killed")
		case <-time.After(2 * time.Second):
			return errors.New("the context never ended")
		}
	})
	if !sawDeadline {
		t.Error("the runner's context carried no deadline")
	}
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("keychainWithin = %v, want the deadline: a run the timeout ended reads as a timeout", got)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("keychainWithin took %v with a 50ms bound", took)
	}
	if res := probeKeychain("darwin", func() error { return got }); res.Detail != "timed out" {
		t.Errorf("detail = %q, want timed out", res.Detail)
	}

	// A run that ends on its own keeps its own result, and a clean one is nil.
	own := errors.New("exit status 36")
	if got := keychainWithin(time.Second, func(context.Context) error { return own }); got != own {
		t.Errorf("keychainWithin(own error) = %v, want it unchanged", got)
	}
	if got := keychainWithin(time.Second, func(context.Context) error { return nil }); got != nil {
		t.Errorf("keychainWithin(clean) = %v, want nil", got)
	}
}
