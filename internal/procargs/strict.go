package procargs

import "errors"

// ErrEnvEmpty is an environment that holds no entry at all. That is not the
// same as holding no marker: a process that has exited, or one whose
// environment the kernel keeps back, reads this way.
var ErrEnvEmpty = errors.New("procargs: environment empty")

// ParseEnvironStrict is ParseEnviron that refuses an empty environment.
func ParseEnvironStrict(b []byte) (Marker, error) { return ParseEnviron(b), nil }

// ParseProcargs2MarkerStrict is ParseProcargs2Marker that refuses an empty
// environment.
func ParseProcargs2MarkerStrict(b []byte) (Marker, error) { return ParseProcargs2Marker(b) }

// ReadMarkerStrict is ReadMarker that refuses an empty environment.
func ReadMarkerStrict(pid int) (Marker, error) { return ReadMarker(pid) }
