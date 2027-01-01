package daemonrpc

// BusHubKeyParams are the params of bus.hubkey.
type BusHubKeyParams struct {
	// Action is "get", "set" or "unset".
	Action      string `json:"action"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// Replace is the value set is allowed to overwrite.
	Replace string `json:"replace,omitempty"`
}

// BusHubKey is the reply of bus.hubkey: the approved fingerprint, empty when
// none is set.
type BusHubKey struct {
	Fingerprint string `json:"fingerprint"`
}
