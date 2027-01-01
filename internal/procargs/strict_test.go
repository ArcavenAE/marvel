package procargs

import (
	"errors"
	"testing"
)

// An environment with no entry is not an environment without a marker.
func TestStrictParsersRefuseAnEmptyEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name  string
		parse func() (Marker, error)
	}{
		{"environ", func() (Marker, error) { return ParseEnvironStrict(nil) }},
		{"environ of NULs", func() (Marker, error) { return ParseEnvironStrict([]byte("\x00\x00")) }},
		{"procargs2", func() (Marker, error) { return ParseProcargs2MarkerStrict(markerBuf([]string{"x"}, nil)) }},
	} {
		if _, err := tc.parse(); !errors.Is(err, ErrEnvEmpty) {
			t.Errorf("%s: err = %v, want ErrEnvEmpty", tc.name, err)
		}
	}
	if _, err := ParseEnvironStrict([]byte("A=1\x00")); err != nil {
		t.Errorf("an environment with an entry: %v", err)
	}
}
