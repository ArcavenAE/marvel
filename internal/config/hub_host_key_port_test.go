package config

import "testing"

// A hub with no host_key yet still resolves the port the key will be read
// from, so that a key set on a running daemon is probed at it.
func TestAHubWithoutAHostKeyStillResolvesItsPort(t *testing.T) {
	b := &Bus{Listen: "127.0.0.1:4222", Hub: &Hub{URL: "nats-leaf://hub.example.test:7442"}}
	if got := b.Resolve(t.TempDir()).HubHostKeyPort; got != 6785 {
		t.Errorf("HubHostKeyPort = %d, want 6785", got)
	}
}
