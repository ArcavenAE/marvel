package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func clusterFrom(t *testing.T, doc string) Cluster {
	t.Helper()
	var c Cluster
	if err := yaml.Unmarshal([]byte(doc), &c); err != nil {
		t.Fatalf("unmarshal %q: %v", doc, err)
	}
	return c
}

// RB4 of docs/design/resume-on-boot.md section 2.5: resume on boot is on unless
// the cluster sets it off.
func TestClusterResumeOnBootIsOnUnlessSetOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		doc  string
		want bool
	}{
		{"unset reads on", "name: local\n", true},
		{"set true reads on", "name: local\nresume_on_boot: true\n", true},
		{"set false reads off", "name: local\nresume_on_boot: false\n", false},
	}
	for _, tc := range cases {
		c := clusterFrom(t, tc.doc)
		if got := c.ResumeOnBootEnabled(); got != tc.want {
			t.Errorf("%s: ResumeOnBootEnabled = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A bad window is refused when the config is validated, not first found when a
// daemon starts: a typo such as "soon" or "0h" fails Validate, and a good or
// unset window passes.
func TestValidateRefusesABadResumeOnBootWindow(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{
		"name: local\nresume_on_boot_within: soon\n",
		"name: local\nresume_on_boot_within: 0h\n",
		"name: local\nresume_on_boot_within: 213504d\n",
		"name: local\nresume_on_boot_within: -106752d\n",
		"name: local\nresume_on_boot_within: 0d\n",
		"name: local\nresume_on_boot_within: -1d\n",
		"name: local\nresume_on_boot_within: 9999999h\n",
	} {
		cfg := &Config{Clusters: []Cluster{clusterFrom(t, doc)}}
		err := cfg.Validate()
		if err == nil {
			t.Errorf("Validate accepted %q, want an error naming resume_on_boot_within", doc)
		} else if !strings.Contains(err.Error(), "resume_on_boot_within") {
			t.Errorf("Validate error %q for %q does not name resume_on_boot_within", err, doc)
		}
	}
	for _, doc := range []string{"name: local\n", "name: local\nresume_on_boot_within: 3d\n"} {
		cfg := &Config{Clusters: []Cluster{clusterFrom(t, doc)}}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate refused %q: %v", doc, err)
		}
	}
}

// The freshness window is 7 days unless the cluster sets it, in days or in the
// units time.ParseDuration knows. A value that is not a positive duration is an
// error, so a typo cannot read as a zero window that disables the setting.
func TestClusterResumeOnBootWindow(t *testing.T) {
	t.Parallel()
	good := []struct {
		name string
		doc  string
		want time.Duration
	}{
		{"unset is 7 days", "name: local\n", 7 * 24 * time.Hour},
		{"days", "name: local\nresume_on_boot_within: 3d\n", 72 * time.Hour},
		{"hours", "name: local\nresume_on_boot_within: 36h\n", 36 * time.Hour},
		{"the largest whole day count", "name: local\nresume_on_boot_within: 106751d\n", 106751 * 24 * time.Hour},
		{"empty reads as unset", "name: local\nresume_on_boot_within: \"\"\n", 7 * 24 * time.Hour},
		{"blank reads as unset", "name: local\nresume_on_boot_within: \"   \"\n", 7 * 24 * time.Hour},
	}
	for _, tc := range good {
		c := clusterFrom(t, tc.doc)
		got, err := c.ResumeOnBootWindow()
		if err != nil || got != tc.want {
			t.Errorf("%s: ResumeOnBootWindow = %v, %v, want %v", tc.name, got, err, tc.want)
		}
	}
	for _, doc := range []string{
		"name: local\nresume_on_boot_within: soon\n",
		"name: local\nresume_on_boot_within: 0h\n",
		"name: local\nresume_on_boot_within: -2d\n",
		// 213504 days wraps a 64-bit nanosecond count to about 25 minutes, a
		// positive value that must still be refused.
		"name: local\nresume_on_boot_within: 213504d\n",
		// -106752 days wraps to about 292 years, a positive value.
		"name: local\nresume_on_boot_within: -106752d\n",
		"name: local\nresume_on_boot_within: 0d\n",
		"name: local\nresume_on_boot_within: -1d\n",
		// Past the largest duration the hours path must refuse, not wrap.
		"name: local\nresume_on_boot_within: 9999999h\n",
	} {
		c := clusterFrom(t, doc)
		if got, err := c.ResumeOnBootWindow(); err == nil {
			t.Errorf("%q: ResumeOnBootWindow = %v, nil, want an error", doc, got)
		}
	}
}
