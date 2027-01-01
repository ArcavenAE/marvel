package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/service"
)

// A save by a command that has nothing to do with the bus must not turn a file
// that loads into one that does not, nor change what the bus section means. A
// bus spelled with mode alone has no managed key, and writing `managed: false`
// into it disagrees with mode: managed.
func TestASavedBusSectionStillLoadsAndMeansTheSame(t *testing.T) {
	for name, c := range map[string]struct {
		bus  string
		want service.Mode
	}{
		"mode managed alone":          {"    mode: managed\n    listen: 127.0.0.1:4222\n", service.ModeManaged},
		"managed true alone":          {"    managed: true\n    listen: 127.0.0.1:4222\n", service.ModeManaged},
		"managed false, mode adopted": {"    managed: false\n    mode: adopted\n    url: nats://127.0.0.1:4222\n", service.ModeAdopted},
		"managed false alone":         {"    managed: false\n    url: nats://127.0.0.1:4222\n", service.ModeAdopted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			layout, err := paths.Default()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(layout.Config()), 0o700); err != nil {
				t.Fatal(err)
			}
			body := "clusters:\n- name: leaf-b\n  bus:\n" + c.bus
			if err := os.WriteFile(layout.Config(), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(); err != nil {
				t.Fatalf("before the save: %v", err)
			}
			if err := Update(func(cfg *Config, _ error) error {
				cfg.CurrentCluster = "leaf-b"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load()
			if err != nil {
				saved, _ := os.ReadFile(layout.Config())
				t.Fatalf("after a save of something else: %v\n%s", err, saved)
			}
			if len(cfg.Clusters) != 1 || cfg.Clusters[0].Bus == nil {
				t.Fatalf("the bus section is gone: %+v", cfg.Clusters)
			}
			if mode, err := cfg.Clusters[0].Bus.EffectiveMode(); err != nil || mode != c.want {
				t.Errorf("mode after the save = %q, %v; want %q", mode, err, c.want)
			}
		})
	}
}
