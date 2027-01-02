package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What the file remembers was proven under one host key. A daemon that starts
// with another key approved, as after an edit of the config, or that finds a
// file naming no key, gives none of it to the broker.
func TestAddressesProvenUnderAnotherKeyAreNotGivenToTheBroker(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	addrs := `"addrs":[{"host":"::1","last_proven":"` + now + `"}],"given":["::1"]`
	for name, body := range map[string]string{
		"another key": `{"key":"SHA256:` + strings.Repeat("A", 43) + `",` + addrs + `}`,
		"no key":      `{` + addrs + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newHubRig(t)
			if err := os.MkdirAll(r.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.dir, hubAddrsName), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(r.dir, "t1", r.bus(t, loopbackListen(t), r.approved), &teams{}, func() bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Render(); err != nil {
				t.Fatal(err)
			}
			if got := r.conf(t); strings.Contains(got, "[::1]") {
				t.Errorf("an address not proven under the approved key is in the conf:\n%s", got)
			}
		})
	}
}
