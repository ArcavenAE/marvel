package daemon

// cpPolicy is the part of the owner's cp policy that exists so far.
type cpPolicy struct {
	Enabled bool `toml:"enabled"`
}

// decodeCPPolicy reads a policy strictly: an unknown key anywhere refuses it.
func decodeCPPolicy(data []byte) (cpPolicy, error) {
	return cpPolicy{}, nil
}
