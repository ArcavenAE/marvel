package config

import (
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// CompanyRoots reads companies.roots in configuration order, and an unset key
// is no root.
func TestCompanyRootsReadsTheConfigKeyInOrder(t *testing.T) {
	t.Parallel()
	var cfg Config
	if err := yaml.Unmarshal([]byte("companies:\n  roots:\n    - /b\n    - /a\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.CompanyRoots(), []string{"/b", "/a"}; !slices.Equal(got, want) {
		t.Errorf("CompanyRoots = %v, want %v", got, want)
	}
	var none Config
	if got := none.CompanyRoots(); len(got) != 0 {
		t.Errorf("CompanyRoots of an empty config = %v, want none", got)
	}
	var nilCfg *Config
	if got := nilCfg.CompanyRoots(); len(got) != 0 {
		t.Errorf("CompanyRoots of a nil config = %v, want none", got)
	}
}
