package daemon

import (
	"errors"
	"fmt"

	"github.com/BurntSushi/toml"
)

// cpPolicy is the part of the owner's cp policy that exists so far: whether cp
// is on. The rest of the schema (A3) arrives with the policy read. K1's list is
// not a policy field and never will be: it is fixed (V7), so a key that names
// it is an unknown key like any other.
type cpPolicy struct {
	Enabled bool `toml:"enabled"`
}

// decodeCPPolicy reads a policy strictly (A1): an unknown key anywhere refuses
// it and names the key, and a refused policy comes back off. A parse error
// names neither the text nor its position, since the file's contents stay out
// of every message.
func decodeCPPolicy(data []byte) (cpPolicy, error) {
	var p cpPolicy
	md, err := toml.Decode(string(data), &p)
	if err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) {
			return cpPolicy{}, errors.New("the cp policy is not valid TOML")
		}
		// Valid TOML whose value does not fit its field, a string for
		// "enabled" for one. The library's text quotes the key and the types,
		// and none of it is repeated here.
		return cpPolicy{}, errors.New("the cp policy has a value of the wrong type")
	}
	if u := md.Undecoded(); len(u) > 0 {
		return cpPolicy{}, fmt.Errorf("the cp policy has an unknown key %q", u[0].String())
	}
	// The library matches a key to a field without regard to case and counts it
	// decoded, so Undecoded() cannot see "ENABLED". Two spellings of one key
	// also land on one field in map order. Only the exact name is the key.
	for _, k := range md.Keys() {
		if k.String() != "enabled" {
			return cpPolicy{}, fmt.Errorf("the cp policy has an unknown key %q", k.String())
		}
	}
	return p, nil
}
