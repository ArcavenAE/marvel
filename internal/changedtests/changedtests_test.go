package changedtests

import (
	"reflect"
	"testing"
)

const base = `package p

import "testing"

func TestKept(t *testing.T) { t.Log("kept") }

func TestEdited(t *testing.T) { t.Log("before") }
`

func TestSelectPicksNewAndEditedTests(t *testing.T) {
	head := `package p

import "testing"

func TestKept(t *testing.T) { t.Log("kept") }

func TestEdited(t *testing.T) { t.Log("after") }

func TestAdded(t *testing.T) {}
`
	got, err := Select([]byte(base), []byte(head))
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if want := []string{"TestAdded", "TestEdited"}; !reflect.DeepEqual(got, want) {
		t.Errorf("new and edited tests: got %q, want %q", got, want)
	}
}

func TestSelectTakesEveryTestOfAnAddedFile(t *testing.T) {
	got, err := Select(nil, []byte(base))
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if want := []string{"TestEdited", "TestKept"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tests of an added file: got %q, want %q", got, want)
	}
}

// Only the edited test is selected, so a selector that returns nothing fails
// here as well as one that counts comments.
func TestSelectIgnoresCommentsHelpersAndNonTests(t *testing.T) {
	head := `package p

import "testing"

// TestKept has a new comment.
func TestKept(t *testing.T) {
	// and one inside
	t.Log("kept")
}

func TestEdited(t *testing.T) { t.Log("after") }

func TestMain(m *testing.M) {}

func Testify() {}

func helper(t *testing.T) {}

func BenchmarkAdded(b *testing.B) {}
`
	got, err := Select([]byte(base), []byte(head))
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if want := []string{"TestEdited"}; !reflect.DeepEqual(got, want) {
		t.Errorf("only real, edited tests: got %q, want %q", got, want)
	}
}

func TestSelectReportsAFileThatDoesNotParse(t *testing.T) {
	if _, err := Select(nil, []byte("package p\nfunc TestBroken(")); err == nil {
		t.Error("a file that does not parse returned no error, so CI would skip its tests")
	}
}

func TestPlanGroupsByPackageAndDropsUnchanged(t *testing.T) {
	added := []byte("package p\nimport \"testing\"\nfunc TestB(t *testing.T) {}\n")
	other := []byte("package p\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n")
	got, _, err := Plan([]File{
		{Path: "internal/x/b_test.go", Head: added},
		{Path: "internal/x/a_test.go", Head: other},
		{Path: "internal/y/same_test.go", Base: added, Head: added},
		{Path: "internal/z/gone_test.go", Base: added},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	want := []Run{{Dir: "internal/x", Tests: []string{"TestA", "TestB"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan: got %+v, want %+v", got, want)
	}
}

func TestRunArgsRepeatOnlyTheNamedTestsUnderRace(t *testing.T) {
	got := Run{Dir: "internal/x", Tests: []string{"TestA", "TestB"}}.Args()
	want := []string{"test", "-race", "-count=20", "-timeout=40m", "-run", "^(TestA|TestB)$", "./internal/x"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("go arguments: got %q, want %q", got, want)
	}
}

// A darwin-only TestX must not select the unchanged linux TestX of the same
// name, and a test the linux job cannot build is listed as skipped.
func TestPlanLeavesOutFilesLinuxDoesNotBuild(t *testing.T) {
	test := []byte("package p\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n")
	tagged := append([]byte("//go:build darwin\n\n"), test...)
	runs, skipped, err := Plan([]File{
		{Path: "internal/x/a_darwin_test.go", Head: test},
		{Path: "internal/x/b_test.go", Head: tagged},
		{Path: "internal/x/c_linux_test.go", Base: test, Head: test},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(runs) != 0 {
		t.Errorf("runs: got %+v, want none", runs)
	}
	want := []Skip{
		{Path: "internal/x/a_darwin_test.go", Test: "TestX", Reason: notBuilt},
		{Path: "internal/x/b_test.go", Test: "TestX", Reason: notBuilt},
		{Path: "internal/x/c_linux_test.go", Reason: unchanged},
	}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped: got %+v, want %+v", skipped, want)
	}
}
