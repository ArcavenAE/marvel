package api

// KeychainAccess is the daemon's answer to whether its own macOS session can
// reach the default keychain's settings (finding-041: a daemon parented under
// a detached tmux server runs in a session that cannot reach the keychain, so
// every seat that needs it comes up logged out while its pane reads running).
// It carries two booleans and, on a failed probe, a short error class. It
// carries nothing read from the keychain: no item, no name, no command output.
type KeychainAccess struct {
	// Supported is false where there is no macOS login keychain to ask.
	Supported bool `json:"supported"`
	// Readable is true when the probe succeeded from the daemon's session.
	Readable bool `json:"readable"`
	// Detail names how a failed probe failed, as a class and never as output:
	// "exit status N", "ended by a signal", "timed out", "program not found" or "did not run". It is
	// empty when the probe succeeded or was not asked.
	Detail string `json:"detail,omitempty"`
}
