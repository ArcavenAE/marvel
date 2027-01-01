package procargs

import (
	"bytes"
	"errors"
)

// ErrEnvEmpty is an environment that holds no entry at all. That is not the
// same as holding no marker: a process that has exited, or one whose
// environment the kernel keeps back, reads this way. A process started with an
// empty environment on purpose reads so too.
var ErrEnvEmpty = errors.New("procargs: environment empty")

// ParseEnvironStrict is ParseEnviron that refuses an empty environment.
func ParseEnvironStrict(b []byte) (Marker, error) {
	if !hasEntry(b) {
		return Marker{}, ErrEnvEmpty
	}
	return ParseEnviron(b), nil
}

// ParseProcargs2MarkerStrict is ParseProcargs2Marker that refuses an empty
// environment.
func ParseProcargs2MarkerStrict(b []byte) (Marker, error) {
	env, err := procargs2Env(b)
	if err != nil {
		return Marker{}, err
	}
	return ParseEnvironStrict(env)
}

// hasEntry reports whether the NUL-separated bytes hold a NAME=value entry.
func hasEntry(b []byte) bool {
	for entry := range bytes.SplitSeq(b, []byte{0}) {
		if bytes.IndexByte(entry, '=') > 0 {
			return true
		}
	}
	return false
}
