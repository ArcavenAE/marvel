package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// bus.leaf_class takes only known values. A misspelled class is refused when
// the config is read, never treated as unset.
func TestLeafClassAcceptsOnlyKnownValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value   string
		refused bool
	}{
		{"", false},
		{"leaf-director", false},
		{"leaf-directr", true},
		{"Leaf-Director", true},
		{"leaf", true},
	} {
		var b Bus
		doc := "managed: true\nlisten: 127.0.0.1:4222\nhub: {url: \"nats-leaf://127.0.0.1:1\"}\n"
		if tc.value != "" {
			doc += "leaf_class: " + tc.value + "\n"
		}
		if err := yaml.Unmarshal([]byte(doc), &b); err != nil {
			t.Fatal(err)
		}
		err := ValidateBus("kinu", &b)
		switch {
		case tc.refused && (err == nil || !strings.Contains(err.Error(), "leaf_class")):
			t.Errorf("leaf_class %q: err = %v, want a refusal naming leaf_class", tc.value, err)
		case !tc.refused && err != nil:
			t.Errorf("leaf_class %q is refused: %v", tc.value, err)
		}
	}
}
