package api

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// FreehandRuntime is the runtime.freehand table of a role on the freehand
// adapter. It is read only by that adapter, and an unknown key inside the table
// is refused at apply, as in runtime.goose.
type FreehandRuntime struct {
	// Guard is the absolute path of the executable freehand runs before every
	// shell command (its pre_bash hook). The adapter refuses a launch without
	// one.
	Guard string `toml:"guard,omitempty" yaml:"guard,omitempty"`
	// KeySource says who supplies the Bedrock key: marvel from seat_secrets
	// (absent or FreehandKeySeatSecret) or the role's own command
	// (FreehandKeyCommand).
	KeySource string `toml:"key_source,omitempty" yaml:"key_source,omitempty"`
}

// The values of runtime.freehand.key_source.
const (
	FreehandKeySeatSecret = "seat_secret"
	FreehandKeyCommand    = "command"
)

// freehandKeys are the keys a runtime.freehand table may carry.
var freehandKeys = []string{"guard", "key_source"}

// Validate refuses a value the table does not take. A nil table is valid.
func (f *FreehandRuntime) Validate() error {
	if f == nil {
		return nil
	}
	switch f.KeySource {
	case "", FreehandKeySeatSecret, FreehandKeyCommand:
		return nil
	}
	return fmt.Errorf("runtime.freehand.key_source %q is not valid (valid: %q, %q)",
		f.KeySource, FreehandKeySeatSecret, FreehandKeyCommand)
}

// unknownFreehandKeyError names a key the freehand table does not take, without
// echoing a value.
func unknownFreehandKeyError(key string) error {
	return fmt.Errorf("runtime.freehand: unknown key %q (valid: %s)", key, strings.Join(freehandKeys, ", "))
}

// UnmarshalYAML refuses a key the table does not take. The TOML path reads the
// decoder's undecoded keys instead.
func (f *FreehandRuntime) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if key := n.Content[i].Value; !slices.Contains(freehandKeys, key) {
				return unknownFreehandKeyError(key)
			}
		}
	}
	type plain FreehandRuntime
	return n.Decode((*plain)(f))
}

// clone returns a copy of f.
func (f *FreehandRuntime) clone() *FreehandRuntime {
	if f == nil {
		return nil
	}
	out := *f
	return &out
}

// equal reports whether two tables declare the same thing. A nil table and an
// empty one are equal.
func (f *FreehandRuntime) equal(o *FreehandRuntime) bool {
	var a, b FreehandRuntime
	if f != nil {
		a = *f
	}
	if o != nil {
		b = *o
	}
	return a == b
}
