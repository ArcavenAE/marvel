package daemon

import (
	"context"
	"os/exec"
	"path/filepath"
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

// keychainRunner runs a program and reports only whether it exited cleanly. The
// probe never keeps a program's output, so nothing a keychain command prints can
// reach an answer, a log line or a test failure.
type keychainRunner func(name string, args ...string) error

// probeKeychain asks whether this process's macOS session can reach the login
// keychain, by running `security show-keychain-info` on the login keychain file
// (docs/admin-guide.md, "Starting the daemon on macOS"). That command reads the
// keychain's settings, not an item. Off macOS there is nothing to ask. With no
// home the file cannot be named, so the answer is not readable and nothing runs.
func probeKeychain(goos, home string, run keychainRunner) api.KeychainAccess {
	if goos != "darwin" {
		return api.KeychainAccess{}
	}
	if home == "" {
		return api.KeychainAccess{Supported: true}
	}
	login := filepath.Join(home, "Library", "Keychains", "login.keychain-db")
	err := run(securityProgram, "show-keychain-info", login)
	return api.KeychainAccess{Supported: true, Readable: err == nil}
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
func execKeychainRun(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), keychainProbeTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Run()
}

// keychainAccess answers get keychain-access from the daemon's own session. The
// home is the daemon's own HOME, the one its seats inherit.
func (d *Daemon) keychainAccess(home string) api.KeychainAccess {
	goos := d.keychainGOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	run := d.keychainRun
	if run == nil {
		run = execKeychainRun
	}
	return probeKeychain(goos, home, run)
}
