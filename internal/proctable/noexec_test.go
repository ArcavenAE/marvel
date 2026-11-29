package proctable

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// psExec matches a call that starts ps by name.
var psExec = regexp.MustCompile(`exec\.Command(Context)?\([^)]*"ps"`)

// The sites this change moved off ps stay off it. internal/procstat/read_darwin.go
// is the one source that keeps ps, because the darwin kernel table has no CPU or
// RSS; every other source file under cmd and internal, and the test files that
// used ps to read the table, must not start it.
func TestNoPsExecInSourceOrInTheMovedTests(t *testing.T) {
	root := filepath.Join("..", "..")
	keep := filepath.Join("internal", "procstat", "read_darwin.go")
	movedTests := map[string]bool{
		filepath.Join("internal", "tmux", "absence_plant_test.go"):             true,
		filepath.Join("internal", "tmux", "tmuxtest", "sweep_test.go"):         true,
		filepath.Join("internal", "tmux", "tmuxtest", "sweep_stopped_test.go"): true,
		filepath.Join("internal", "team", "controller_test.go"):                true,
	}
	var hits []string
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if rel == keep || (strings.HasSuffix(rel, "_test.go") && !movedTests[rel]) {
				return nil
			}
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			if psExec.Match(b) {
				hits = append(hits, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(hits) > 0 {
		t.Errorf("these files still start ps: %v", hits)
	}
}

func TestTeamTestsDoNotProbePs(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "team", "test_hygiene_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "psProblem") {
		t.Error("internal/team still carries the psProblem skip guard")
	}
}
