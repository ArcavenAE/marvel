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
	// Entries and no marker is an answer, and a marker read is returned.
	if _, err := ParseEnvironStrict([]byte("A=1\x00")); err != nil {
		t.Errorf("environ with no marker: %v", err)
	}
	if _, err := ParseProcargs2MarkerStrict(markerBuf([]string{"x"}, []string{"A=1"})); err != nil {
		t.Errorf("procargs2 with no marker: %v", err)
	}
	for name, parse := range map[string]func() (Marker, error){
		"environ": func() (Marker, error) { return ParseEnvironStrict([]byte("MARVEL_SESSION=s\x00")) },
		"procargs2": func() (Marker, error) {
			return ParseProcargs2MarkerStrict(markerBuf([]string{"x"}, []string{"MARVEL_SESSION=s"}))
		},
	} {
		if m, err := parse(); err != nil || m.Session != "s" {
			t.Errorf("%s: marker = %+v, err = %v, want session s", name, m, err)
		}
	}
}
