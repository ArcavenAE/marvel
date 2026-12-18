package daemon

import (
	"strings"
	"testing"
)

// The decode of the owner's cp policy is strict (A1): an unknown key anywhere
// refuses the policy and names the key. K1's list is fixed and the owner cannot
// change it (V7), so a key that tries is one more unknown key.
func TestCPPolicyDecodeIsStrict(t *testing.T) {
	for _, tc := range []struct{ name, doc, key string }{
		{"a K1 list at the top", "enabled = true\nk1 = [\"auth.json\"]\n", "k1"},
		{"a K1 list under a workspace", "enabled = true\n[workspaces.w]\nk1_names = [\"x\"]\n", "workspaces"},
		{"a refuse-list override", "enabled = true\ncredential_names = []\n", "credential_names"},
		{"a size cap (R4 rules none)", "enabled = true\nmax_bytes = 1\n", "max_bytes"},
		{"an unknown key with the policy off", "enabled = false\nbogus = 1\n", "bogus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := decodeCPPolicy([]byte(tc.doc))
			if err == nil {
				t.Fatalf("decoded %q to %+v, want an unknown-key refusal", tc.doc, p)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Errorf("error %q does not name the key %q", err, tc.key)
			}
			if p.Enabled {
				t.Errorf("a refused policy came back enabled: %+v", p)
			}
		})
	}
}

func TestCPPolicyDecodeReadsEnabled(t *testing.T) {
	p, err := decodeCPPolicy([]byte("enabled = true\n"))
	if err != nil || !p.Enabled {
		t.Errorf("enabled = true decoded to %+v, %v", p, err)
	}
	for _, doc := range []string{"", "enabled = false\n", "# nothing\n"} {
		p, err := decodeCPPolicy([]byte(doc))
		if err != nil || p.Enabled {
			t.Errorf("%q decoded to %+v, %v, want off and no error", doc, p, err)
		}
	}
}

func TestCPPolicyDecodeRefusesTOMLItCannotRead(t *testing.T) {
	// The TOML parser quotes the token it stopped at, so the secret sits there.
	p, err := decodeCPPolicy([]byte("enabled = SECRET-TEXT\n"))
	if err == nil {
		t.Fatalf("decoded broken TOML to %+v", p)
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("error %q repeats the policy's contents", err)
	}
}
