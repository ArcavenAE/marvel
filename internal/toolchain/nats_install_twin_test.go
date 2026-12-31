package toolchain

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

// Every job that installs nats-server from a release must do it with the same
// step, so a checksum or download fix cannot reach one copy only. The
// changed-tests job must compare against the merged main, not the pull
// request's base, which can lag it.
func TestNatsInstallStepsAreIdentical(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []map[string]any `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	var copies []map[string]any
	repeat := ""
	for _, job := range wf.Jobs {
		for _, step := range job.Steps {
			switch step["name"] {
			case "Install nats-server":
				copies = append(copies, step)
			case "Repeat the new and edited tests":
				repeat, _ = step["run"].(string)
			}
		}
	}
	if len(copies) < 2 {
		t.Fatalf("found %d install steps, want at least 2", len(copies))
	}
	for _, step := range copies[1:] {
		if !reflect.DeepEqual(step, copies[0]) {
			t.Errorf("install steps differ:\n%v\n%v", copies[0], step)
		}
	}
	if want := "go run ./internal/changedtests/changed-tests -base HEAD^1"; repeat != want {
		t.Errorf("repeat step runs %q, want %q", repeat, want)
	}
}
