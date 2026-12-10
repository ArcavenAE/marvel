package daemon

import "github.com/arcavenae/marvel/internal/api"

// keychainRunner runs a program and reports only whether it exited cleanly. The
// probe never keeps a program's output, so nothing a keychain command prints can
// reach an answer, a log line or a test failure.
type keychainRunner func(name string, args ...string) error

// probeKeychain asks whether this process's macOS session can reach the login
// keychain, by running `security show-keychain-info` on the login keychain file
// (docs/admin-guide.md, "Starting the daemon on macOS"). That command reads the
// keychain's settings, not an item.
//
// Red state: declared so the tests compile; it answers the zero value
// until the green commit.
func probeKeychain(goos, home string, run keychainRunner) api.KeychainAccess {
	return api.KeychainAccess{}
}

// keychainProbeState holds what the get keychain-access answer reads, so a test
// can stand in a runner and a platform. Red state: declared so the tests
// compile; nothing reads it until the green commit.
type keychainProbeState struct {
	// keychainRun runs the probe's program; nil means the real exec.
	keychainRun keychainRunner
	// keychainGOOS is the platform name; empty means runtime.GOOS.
	keychainGOOS string
}
