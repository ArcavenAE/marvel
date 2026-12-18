package toolchain

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// earlyReturnTests returns the Test functions in the *_test.go files of dir
// whose environment-conditioned if-block (runtime.GOOS, exec.LookPath,
// os.Getenv, testing.Short, os.Geteuid) returns without calling t.Error,
// t.Errorf, t.Fatal, t.Fatalf, t.Skip, t.Skipf or t.SkipNow. Each is named
// "<file>:<TestName>". go test -json shows such a test as passed, so
// scripts/no-skips.sh cannot see it.
func earlyReturnTests(dir string) ([]string, error) {
	return nil, nil
}

func TestEarlyReturnLintFlagsAnEnvironmentConditionedReturn(t *testing.T) {
	t.Parallel()
	got, err := earlyReturnTests(filepath.Join("testdata", "earlyreturn"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"fixture_test.go:TestEarlyGOOS",
		"fixture_test.go:TestEarlyGeteuid",
		"fixture_test.go:TestEarlyGetenv",
		"fixture_test.go:TestEarlyInSubtest",
		"fixture_test.go:TestEarlyLookPath",
		"fixture_test.go:TestEarlyShort",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("flagged %v, want exactly %v; a test that returns on a missing tool, a host or a variable reads as passed, and no-skips.sh cannot see it. A test that calls t.Skip, one that reports with t.Errorf, one that returns on a non-environment condition and a helper that is not a Test func must not be flagged", got, want)
	}
}

// The no-skips.sh header says what the script counts, so a reader does not
// take "every test ran" for more than skip events in go test -json, and it
// names the check that covers the early return.
func TestNoSkipsHeaderSaysWhatItCounts(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "no-skips.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var header []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, "#") {
			break
		}
		header = append(header, l)
	}
	text := strings.Join(header, "\n")
	for _, want := range []string{"skip events", "early return", "TestEarlyReturnLint"} {
		if !strings.Contains(text, want) {
			t.Errorf("the no-skips.sh header does not say %q; it counts skip events only, and a test that returns early is covered elsewhere", want)
		}
	}
}
