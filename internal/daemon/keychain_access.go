package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"runtime"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// securityProgram is the macOS keychain tool, by absolute path so a PATH entry
// cannot stand in for it.
const securityProgram = "/usr/bin/security"

// keychainProbeTimeout bounds the probe, so a session that blocks on the
// keychain cannot hold a doctor run.
const keychainProbeTimeout = 5 * time.Second

// keychainRunner runs the probe's one command and reports whether it exited
// cleanly, and how it did not. It takes no argument, so nothing a caller
// supplies reaches the command line, and it never keeps output, so nothing the
// command prints can reach an answer, a log line or a test failure.
type keychainRunner func() error

// probeKeychain asks whether this process's macOS session can reach its default
// keychain, by running `security show-keychain-info` with no keychain named
// (docs/admin-guide.md, "Starting the daemon on macOS"). That command reads the
// keychain's settings, not an item. Off macOS there is nothing to ask.
//
// Authority: director message 01M9H2FYGVC9738F9C3A1VMQBW, amending ruling
// 01M88CD904. One file, one path, one argument, no stdin, no shell, a bounded
// timeout, and a status in place of the output.
func probeKeychain(goos string, run keychainRunner) api.KeychainAccess {
	if goos != "darwin" {
		return api.KeychainAccess{}
	}
	err := run()
	if err == nil {
		return api.KeychainAccess{Supported: true, Readable: true}
	}
	return api.KeychainAccess{Supported: true, Detail: keychainFailure(err)}
}

// keychainFailure reduces a failed run to a class. It never reads the error's
// text, which can carry a path, so only the class reaches an answer.
func keychainFailure(err error) string {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.As(err, &exit) && exit.ExitCode() < 0:
		return "ended by a signal"
	case errors.As(err, &exit):
		return fmt.Sprintf("exit status %d", exit.ExitCode())
	case errors.Is(err, fs.ErrNotExist):
		return "program not found"
	default:
		return "did not run"
	}
}

// keychainProbeState holds what the get keychain-access answer reads, so a test
// can stand in a runner and a platform.
type keychainProbeState struct {
	// keychainRun runs the probe's program; nil means the real exec.
	keychainRun keychainRunner
	// keychainGOOS is the platform name; empty means runtime.GOOS.
	keychainGOOS string
}

// execKeychainRun runs the program with its output discarded, under the probe
// timeout.
func execKeychainRun() error {
	return keychainWithin(keychainProbeTimeout, func(ctx context.Context) error {
		return exec.CommandContext(ctx, securityProgram, "show-keychain-info").Run()
	})
}

// keychainWithin runs one probe under a timeout and reads its result against
// the timeout's context. It is the seam the tests use: it takes the runner
// function only, never the program or its arguments, which stay in
// execKeychainRun where the exec guards pin them.
func keychainWithin(timeout time.Duration, run func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return runOutcome(ctx, run(ctx))
}

// runOutcome reads a finished run against its context. A run the timeout killed
// ends with a signal, which would read as a failed exit; the expired context is
// the cause, so it is what the caller sees.
func runOutcome(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// keychainAccess answers get keychain-access from the daemon's own session.
func (d *Daemon) keychainAccess() api.KeychainAccess {
	goos := d.keychainGOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	run := d.keychainRun
	if run == nil {
		run = execKeychainRun
	}
	return probeKeychain(goos, run)
}
