package api

// KeychainAccess is the daemon's answer to whether its own macOS session can
// reach the login keychain (finding-041: a daemon parented under a detached
// tmux server runs in a session that cannot, so every seat that needs the
// keychain comes up logged out while its pane reads running). It carries two
// booleans and nothing read from the keychain: no item, no name, no command
// output.
type KeychainAccess struct {
	// Supported is false where there is no macOS login keychain to ask.
	Supported bool `json:"supported"`
	// Readable is true when the probe succeeded from the daemon's session.
	Readable bool `json:"readable"`
}
