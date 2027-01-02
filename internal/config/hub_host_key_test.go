package config

import (
	"errors"
	"testing"
)

// hub.host_key decides which computer may be reached at a new address, so a
// value that is not a whole SHA256 fingerprint is refused at load.
func TestHubHostKeyIsAWholeFingerprint(t *testing.T) {
	whole := "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"
	for name, tc := range map[string]struct {
		key  string
		port int
		ok   bool
	}{
		"unset":          {ok: true},
		"whole":          {key: whole, ok: true},
		"whole and port": {key: whole, port: 7000, ok: true},
		"cut short":      {key: whole[:20]},
		"no prefix":      {key: whole[7:]},
		"md5 form":       {key: "MD5:aa:bb:cc"},
		"port too high":  {key: whole, port: 70000},
		"negative port":  {key: whole, port: -1},
	} {
		t.Run(name, func(t *testing.T) {
			b := &Bus{
				Listen: "127.0.0.1:4299",
				Hub:    &Hub{URL: "nats-leaf://hub.example:7442", HostKey: tc.key, HostKeyPort: tc.port},
			}
			err := ValidateBus("t1", b)
			if tc.ok && err != nil {
				t.Errorf("refused: %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalidBus) {
				t.Errorf("err = %v, want ErrInvalidBus", err)
			}
		})
	}
	r := (&Bus{Hub: &Hub{URL: "nats-leaf://hub.example:7442", HostKey: whole}}).Resolve("/s")
	if r.HubHostKey != whole || r.HubHostKeyPort != 6785 {
		t.Errorf("resolved %q port %d, want the key and 6785", r.HubHostKey, r.HubHostKeyPort)
	}
}
