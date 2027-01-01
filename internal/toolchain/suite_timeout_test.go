package toolchain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// suiteBounds returns, for each command in script that tests ./..., the
// -timeout it passes, or zero. go test's words end at a shell operator, a
// comment or -args. Only a line that begins "go test" is read, so "time go
// test" and "VAR=x go test" are not counted.
func suiteBounds(script string) []time.Duration {
	var found []time.Duration
	for _, line := range strings.Split(strings.ReplaceAll(script, "\\\n", " "), "\n") {
		if i := strings.IndexAny(line, "|;&<>"); i >= 0 {
			line = line[:i]
		}
		words := strings.Fields(line)
		if len(words) < 3 || words[0] != "go" || words[1] != "test" {
			continue
		}
		var whole bool
		var bound time.Duration
		for i := 2; i < len(words) && words[i] != "-args" && !strings.HasPrefix(words[i], "#"); i++ {
			switch {
			case words[i] == "./...":
				whole = true
			case words[i] == "-timeout" && i+1 < len(words):
				bound, _ = time.ParseDuration(words[i+1])
			case strings.HasPrefix(words[i], "-timeout="):
				bound, _ = time.ParseDuration(strings.TrimPrefix(words[i], "-timeout="))
			}
		}
		if whole {
			found = append(found, bound)
		}
	}
	return found
}

// wholeSuiteTimeout returns the -timeout of the one command in script that
// tests ./..., and fails when there is not exactly one such command or it
// passes none.
func wholeSuiteTimeout(t *testing.T, where, script string) time.Duration {
	t.Helper()
	found := suiteBounds(script)
	if len(found) != 1 {
		t.Fatalf("%s: %d commands test ./..., want 1", where, len(found))
	}
	if found[0] <= 0 {
		t.Fatalf("%s: go test ./... has no -timeout, so a package gets Go's 10m default", where)
	}
	return found[0]
}

// TestCIGivesTheSuiteTheHookBound: the Quality Gate test step gives a package
// as long as the pre-push hook does. Go's 10m default ended a package on a
// loaded host with no test failing.
func TestCIGivesTheSuiteTheHookBound(t *testing.T) {
	jobs, err := ciJobs(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, job := range jobs {
		for _, step := range job.Steps {
			if step.Name == "Run tests with race detector" {
				steps = append(steps, step.Run)
			}
		}
	}
	if len(steps) != 1 {
		t.Fatalf("ci.yml: %d steps named for the race run, want 1", len(steps))
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "lefthook.yml"))
	if err != nil {
		t.Fatal(err)
	}
	ci := wholeSuiteTimeout(t, "ci.yml", steps[0])
	hook := wholeSuiteTimeout(t, "lefthook.yml", string(raw))
	if ci != hook {
		t.Errorf("ci.yml gives a package %v and the pre-push hook %v, want the same", ci, hook)
	}
}

// A -timeout that go test never sees must not count.
func TestSuiteBoundsReadOnlyGoTestsWords(t *testing.T) {
	for _, tail := range []string{
		"-args -timeout 20m", "# -timeout 20m", "&& x -timeout 20m",
		"; x -timeout 20m", "|tee -timeout 20m", "| x -timeout 20m",
	} {
		got := suiteBounds("go test ./... " + tail)
		if len(got) != 1 || got[0] != 0 {
			t.Errorf("go test ./... %s: bounds %v, want one of zero", tail, got)
		}
	}
	got := suiteBounds("go test ./... -timeout=20m|tee log")
	if len(got) != 1 || got[0] != 20*time.Minute {
		t.Errorf("a bound before an unspaced pipe: %v, want 20m", got)
	}
}
