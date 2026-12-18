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
		return cpPolicy{}, errors.New("the cp policy is not valid TOML")
	}
	if u := md.Undecoded(); len(u) > 0 {
		return cpPolicy{}, fmt.Errorf("the cp policy has an unknown key %q", u[0].String())
	}
	return p, nil
}
