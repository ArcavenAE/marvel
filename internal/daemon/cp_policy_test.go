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

// The TOML library matches a key to a field without regard to case, and then
// counts the key as decoded, so Undecoded() never sees it. The decode refuses
// any key that is not exactly "enabled": a policy that spells it another way is
// an unknown key, and it never turns cp on.
func TestCPPolicyDecodeKeyMustBeExactlyEnabled(t *testing.T) {
	for _, tc := range []struct{ name, doc, key string }{
		{"upper case alone", "ENABLED = true\n", "ENABLED"},
		{"capitalized alone", "Enabled = true\n", "Enabled"},
		{"upper case beside enabled = false", "enabled = false\nENABLED = true\n", "ENABLED"},
		{"upper case first, then enabled = false", "ENABLED = true\nenabled = false\n", "ENABLED"},
		{"upper case with the policy off", "ENABLED = false\n", "ENABLED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A map-order walk in the library can pick either spelling, so run
			// the decode enough times for a wrong pick to show.
			for i := 0; i < 50; i++ {
				p, err := decodeCPPolicy([]byte(tc.doc))
				if err == nil {
					t.Fatalf("decoded %q to %+v, want a refusal", tc.doc, p)
				}
				if !strings.Contains(err.Error(), tc.key) {
					t.Fatalf("error %q does not name the key %q", err, tc.key)
				}
				if p.Enabled {
					t.Fatalf("a refused policy came back enabled: %+v", p)
				}
			}
		})
	}
}

// Each of these is a policy the decoder cannot take as written. All come back
// refused and off, and no message repeats the file's text.
func TestCPPolicyDecodeRefusesWhatItCannotDecode(t *testing.T) {
	for _, tc := range []struct{ name, doc string }{
		{"a wrong-typed enabled (integer)", "enabled = 1\n"},
		{"a wrong-typed enabled (string)", "enabled = \"SECRET-TEXT\"\n"},
		{"a duplicate enabled", "enabled = true\nenabled = true\n"},
		{"a duplicate enabled that disagrees", "enabled = false\nenabled = true\n"},
		{"trailing data", "enabled = true SECRET-TEXT\n"},
		{"a null", "enabled = null\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := decodeCPPolicy([]byte(tc.doc))
			if err == nil {
				t.Fatalf("decoded %q to %+v, want a refusal", tc.doc, p)
			}
			if p.Enabled {
				t.Errorf("a refused policy came back enabled: %+v", p)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error %q repeats the policy's contents", err)
			}
		})
	}
}

// A wrong type is valid TOML, so it does not get the invalid-TOML message.
func TestCPPolicyDecodeNamesAWrongTypeApart(t *testing.T) {
	_, typeErr := decodeCPPolicy([]byte("enabled = \"SECRET-TEXT\"\n"))
	_, syntaxErr := decodeCPPolicy([]byte("enabled = SECRET-TEXT\n"))
	if typeErr == nil || syntaxErr == nil {
		t.Fatalf("want both refused, got %v and %v", typeErr, syntaxErr)
	}
	if strings.Contains(typeErr.Error(), "not valid TOML") {
		t.Errorf("a wrong type reads %q, want a message of its own", typeErr)
	}
	if typeErr.Error() == syntaxErr.Error() {
		t.Errorf("a wrong type and a syntax error share the message %q", typeErr)
	}
	if strings.Contains(typeErr.Error(), "SECRET") {
		t.Errorf("error %q repeats the policy's contents", typeErr)
	}
}
