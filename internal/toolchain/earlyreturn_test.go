package toolchain

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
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
//
// The check reads one idiom, an if whose condition calls one of those five
// functions and whose block returns with no reporting call. It does not see an
// early return behind any other condition, so a clean result is not a claim
// that every test runs to its end.
func earlyReturnTests(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	var flagged []string
	fset := token.NewFileSet()
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", f, err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			if hasEnvReturn(fn.Body) {
				flagged = append(flagged, filepath.Base(f)+":"+fn.Name.Name)
			}
		}
	}
	slices.Sort(flagged)
	return flagged, nil
}

// envCalls are the calls that make an if-condition environmental.
var envCalls = map[string]bool{
	"runtime.GOOS":  true,
	"exec.LookPath": true,
	"os.Getenv":     true,
	"testing.Short": true,
	"os.Geteuid":    true,
}

// reportCalls are the methods that make an early return a reported one.
var reportCalls = map[string]bool{
	"Error": true, "Errorf": true, "Fatal": true, "Fatalf": true,
	"Skip": true, "Skipf": true, "SkipNow": true,
}

func hasEnvReturn(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok || found {
			return !found
		}
		env := false
		check := func(x ast.Node) {
			ast.Inspect(x, func(m ast.Node) bool {
				if sel, ok := m.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && envCalls[id.Name+"."+sel.Sel.Name] {
						env = true
					}
				}
				return true
			})
		}
		check(ifs.Cond)
		if ifs.Init != nil {
			check(ifs.Init)
		}
		if !env {
			return true
		}
		returns, reports := false, false
		ast.Inspect(ifs.Body, func(m ast.Node) bool {
			switch v := m.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				returns = true
			case *ast.CallExpr:
				if sel, ok := v.Fun.(*ast.SelectorExpr); ok && reportCalls[sel.Sel.Name] {
					reports = true
				}
			}
			return true
		})
		if returns && !reports {
			found = true
		}
		return true
	})
	return found
}

// earlyReturnAllowed reads scripts/no-early-returns.allow: one
// "<package dir> <TestName>" per line, "#" comments and blank lines skipped.
func earlyReturnAllowed(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "no-early-returns.allow"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.Join(strings.Fields(l), " ")
		if l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// gatedPackageDirs returns the package directories ci.yml hands to
// scripts/no-skips.sh, as paths from the repository root.
func gatedPackageDirs(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(regexp.QuoteMeta(modulePath) + `/(internal/[A-Za-z0-9_/-]+)`)
	var dirs []string
	in := false
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "scripts/no-skips.sh") {
			in = true
		}
		if in {
			for _, m := range re.FindAllStringSubmatch(l, -1) {
				if !slices.Contains(dirs, m[1]) {
					dirs = append(dirs, m[1])
				}
			}
			if !strings.HasSuffix(strings.TrimSpace(l), "\\") {
				in = false
			}
		}
	}
	return dirs
}

// A test in a package the no-skips gate covers that returns on a missing tool,
// a host or a variable reads as passed. This pins today's tree clean, so a new
// one has to be fixed or named in scripts/no-early-returns.allow.
func TestEarlyReturnLintGatedPackagesAreClean(t *testing.T) {
	t.Parallel()
	dirs := gatedPackageDirs(t)
	if len(dirs) < 10 {
		t.Fatalf("read %d gated packages from ci.yml (%v), want the whole no-skips list", len(dirs), dirs)
	}
	allowed := earlyReturnAllowed(t)
	used := map[string]bool{}
	for _, d := range dirs {
		got, err := earlyReturnTests(filepath.Join("..", "..", d))
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range got {
			name := g[strings.Index(g, ":")+1:]
			key := d + " " + name
			if slices.Contains(allowed, key) {
				used[key] = true
				continue
			}
			t.Errorf("%s: %s returns on an environment condition without t.Skip, t.Error or t.Fatal, so it reads as passed; skip it with t.Skip, report with t.Errorf, or name it in scripts/no-early-returns.allow as %q", d, g, key)
		}
	}
	for _, a := range allowed {
		if !used[a] {
			t.Errorf("scripts/no-early-returns.allow names %q, which is not flagged, so the entry is stale", a)
		}
	}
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

func assertEarlyReturnFlagged(t *testing.T, dir string, want []string, hint string) {
	t.Helper()
	got, err := earlyReturnTests(filepath.Join("testdata", dir))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("flagged %v, want exactly %v; %s", got, want, hint)
	}
}

func TestEarlyReturnLintReadsGoTestNames(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_names", []string{
		"fixture_test.go:Test",
		"fixture_test.go:Test0",
		"fixture_test.go:Test_Snake",
	}, "go test runs Test, Test0 and Test_Snake, so they are linted; it does not run Testhelper, whose lowercase letter after Test makes it a helper, so it must not be flagged")
}

func TestEarlyReturnLintCountsOnlyAReportOnATestingParam(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_receivers", []string{
		"fixture_test.go:TestEarlyErrStringIsNotAReport",
		"fixture_test.go:TestEarlyOtherReceiverError",
		"fixture_test.go:TestEarlyOtherReceiverSkip",
	}, "an Error, Fatal or Skip call on a logger or on err.Error() does not report the test, so its bare return must be flagged; a report on a *testing.T or testing.TB parameter under any name, including a subtest's, must not be")
}

func TestEarlyReturnLintFollowsAResultCheckedOnTheNextLine(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_nextline", []string{
		"fixture_test.go:TestEarlyGetenvNextLine",
		"fixture_test.go:TestEarlyLookPathNextLine",
	}, "a result taken from exec.LookPath or os.Getenv on one line and tested by an if on the next is the same idiom, so its bare return must be flagged; one that reports first, or tests a variable no environment call set, must not be")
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
