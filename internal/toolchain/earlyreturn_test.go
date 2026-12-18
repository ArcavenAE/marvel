package toolchain

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// earlyReturnTests returns the Test functions in the *_test.go files of dir
// whose environment-conditioned if-block (runtime.GOOS, exec.LookPath,
// os.Getenv, testing.Short, os.Geteuid) returns without calling t.Error,
// t.Errorf, t.Fatal, t.Fatalf, t.Skip, t.Skipf or t.SkipNow. Each is named
// "<file>:<TestName>". go test -json shows such a test as passed, so
// scripts/no-skips.sh cannot see it.
//
// The check reads one idiom, an if whose condition calls one of those five
// functions, or tests a variable set from one of them earlier in the function,
// and whose block returns with no reporting call. A reporting call counts only
// when it is made on the *testing.T or testing.TB parameter variable the
// function or one of its test-body closures declares; a variable of the same
// name that shadows it does not count. A variable carries the environment
// result until an unconditional reassignment, in the block that set the mark,
// replaces it; a reassignment inside an if, a loop or a case may not run, so it
// does not end the mark. A return inside a closure
// that takes no testing parameter leaves only the closure and is not read. The
// files are type-checked without their imports, so the variables resolve and
// the imported names do not (a var declaration, local or at package level in
// any file, marks its variable like an assignment, and a function literal
// value does not; a testing parameter is told by the import path its
// qualifier resolves to, under any alias; a dot import of testing is an
// error); a receiver that does not resolve is an error, not
// a pass. It does not see an early return behind any other condition, so a
// clean result is not a claim that every test runs to its end. A package-level variable set from the
// environment has no block that set it in the test, so a reassignment of it
// inside a test never ends its mark and a later return on it is flagged: the
// lint over-reports there, it does not miss.
func earlyReturnTests(dir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	byPkg := map[string][]*ast.File{}
	names := map[*ast.File]string{}
	for _, f := range paths {
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", f, err)
		}
		for _, imp := range file.Imports {
			if imp.Name != nil && imp.Name.Name == "." && imp.Path.Value == `"testing"` {
				return nil, fmt.Errorf("%s dot-imports testing, so *T cannot be told from any other type; import it by name", f)
			}
		}
		byPkg[file.Name.Name] = append(byPkg[file.Name.Name], file)
		names[file] = filepath.Base(f)
	}
	var flagged []string
	for pkg, files := range byPkg {
		info := checkTolerantly(fset, pkg, files)
		pkgEnv := packageEnvVars(files, info)
		for _, file := range files {
			for _, d := range file.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || fn.Body == nil || !isTestName(fn.Name.Name) {
					continue
				}
				hit, err := hasEnvReturn(fn, info, fset, pkgEnv)
				if err != nil {
					return nil, err
				}
				if hit {
					flagged = append(flagged, names[file]+":"+fn.Name.Name)
				}
			}
		}
	}
	slices.Sort(flagged)
	return flagged, nil
}

// emptyImporter gives every import an empty package, so a file type-checks
// without the module's dependencies. Selectors into an import stay unresolved
// (their errors are dropped); the variables, parameters and closures the lint
// reads are the file's own and resolve.
type emptyImporter struct{}

func (emptyImporter) Import(path string) (*types.Package, error) {
	pkg := types.NewPackage(path, path[strings.LastIndex(path, "/")+1:])
	pkg.MarkComplete()
	return pkg, nil
}

// checkTolerantly type-checks the files of one package and returns what it
// resolved. Errors are expected and dropped; an identifier the checker could
// not resolve is absent from Uses, and the lint reports that instead of
// passing the test.
func checkTolerantly(fset *token.FileSet, pkg string, files []*ast.File) *types.Info {
	info := &types.Info{
		Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{},
	}
	conf := types.Config{Importer: emptyImporter{}, Error: func(error) {}}
	_, _ = conf.Check(pkg, fset, files, info)
	return info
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

// isTestName is Go's rule for a test function: "Test", then the end of the
// name or a character that is not a lowercase letter. Testhelper is a helper
// that go test never runs.
func isTestName(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLower(r)
}

// isTestingParam reports whether a parameter type is *testing.T or testing.TB,
// by the package the qualifier names: a selector whose X resolves to an import
// of "testing" under any alias. The empty importer gives that import no T, but
// the checker still records the qualifier as a *types.PkgName.
func isTestingParam(e ast.Expr, info *types.Info) bool {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || (sel.Sel.Name != "T" && sel.Sel.Name != "TB") {
		return false
	}
	pn, ok := info.Uses[id].(*types.PkgName)
	return ok && pn.Imported().Path() == "testing"
}

// hasTestingParamType reports whether ft takes a *testing.T or testing.TB,
// named or not: a function of that shape is a test body.
func hasTestingParamType(ft *ast.FuncType, info *types.Info) bool {
	if ft.Params == nil {
		return false
	}
	for _, f := range ft.Params.List {
		if isTestingParam(f.Type, info) {
			return true
		}
	}
	return false
}

// testingParamObjs collects the variables that are the *testing.T or
// testing.TB parameters of fn and of every function literal inside it, by the
// object the checker bound each name to.
func testingParamObjs(fn *ast.FuncDecl, info *types.Info) map[types.Object]bool {
	objs := map[types.Object]bool{}
	add := func(ft *ast.FuncType) {
		if ft.Params == nil {
			return
		}
		for _, f := range ft.Params.List {
			if !isTestingParam(f.Type, info) {
				continue
			}
			for _, n := range f.Names {
				if o := info.Defs[n]; o != nil {
					objs[o] = true
				}
			}
		}
	}
	add(fn.Type)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			add(lit.Type)
		}
		return true
	})
	return objs
}

// hasEnvCall reports whether x holds one of the environment calls.
func hasEnvCall(x ast.Node) bool {
	env := false
	ast.Inspect(x, func(m ast.Node) bool {
		if sel, ok := m.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && envCalls[id.Name+"."+sel.Sel.Name] {
				env = true
			}
		}
		return true
	})
	return env
}

// usesAny reports whether x names a variable in set, by object.
func usesAny(x ast.Node, info *types.Info, set map[types.Object]bool) bool {
	used := false
	ast.Inspect(x, func(m ast.Node) bool {
		if id, ok := m.(*ast.Ident); ok && set[info.Uses[id]] {
			used = true
		}
		return true
	})
	return used
}

// blockOwners maps each assignment and var spec in body to the block, case clause or comm
// clause that holds it, so an assignment can be told from one nested deeper.
func blockOwners(body *ast.BlockStmt) map[ast.Node]ast.Node {
	owners := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		switch n.(type) {
		case *ast.AssignStmt, *ast.ValueSpec:
			for i := len(stack) - 1; i >= 0; i-- {
				switch stack[i].(type) {
				case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
					owners[n] = stack[i]
				default:
					continue
				}
				break
			}
		}
		stack = append(stack, n)
		return true
	})
	return owners
}

// envValue reports whether a value expression carries an environment result:
// it calls one of the five functions or names a variable already marked. A
// function literal does not, since its body runs when it is called.
func envValue(x ast.Expr, info *types.Info, set map[types.Object]bool) bool {
	if _, ok := x.(*ast.FuncLit); ok {
		return false
	}
	return hasEnvCall(x) || usesAny(x, info, set)
}

// specEnv reports, for the i-th name of a var spec, whether its value carries
// an environment result. A spec with one call for several names marks them all.
func specEnv(vs *ast.ValueSpec, i int, info *types.Info, set map[types.Object]bool) bool {
	vals := vs.Values
	if len(vs.Names) == len(vs.Values) {
		vals = vs.Values[i : i+1]
	}
	for _, v := range vals {
		if envValue(v, info, set) {
			return true
		}
	}
	return false
}

// packageEnvVars returns the package-level variables, in any file of the
// package, whose declaration takes an environment result, directly or from
// another such variable.
func packageEnvVars(files []*ast.File, info *types.Info) map[types.Object]bool {
	set := map[types.Object]bool{}
	for changed := true; changed; {
		changed = false
		for _, f := range files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, sp := range gd.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if o := info.Defs[n]; o != nil && !set[o] && specEnv(vs, i, info, set) {
							set[o] = true
							changed = true
						}
					}
				}
			}
		}
	}
	return set
}

// hasEnvReturn reports whether fn has an environment-conditioned if whose
// block returns with no report. It returns an error when a receiver of a
// reporting call is an identifier the checker could not resolve, since the
// lint cannot then tell whether the call reports the test.
func hasEnvReturn(fn *ast.FuncDecl, info *types.Info, fset *token.FileSet, pkgEnv map[types.Object]bool) (bool, error) {
	tobjs := testingParamObjs(fn, info)
	envVars := map[types.Object]bool{}
	for o := range pkgEnv {
		envVars[o] = true
	}
	envBlock := map[types.Object]ast.Node{}
	owners := blockOwners(fn.Body)
	found := false
	var rerr error
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found || rerr != nil {
			return false
		}
		// A return inside a closure that is not a test body leaves only the
		// closure.
		if lit, ok := n.(*ast.FuncLit); ok && !hasTestingParamType(lit.Type, info) {
			return false
		}
		if vs, ok := n.(*ast.ValueSpec); ok {
			for i, name := range vs.Names {
				if o := info.Defs[name]; o != nil && specEnv(vs, i, info, envVars) {
					envVars[o] = true
					envBlock[o] = owners[vs]
				}
			}
			return true
		}
		if as, ok := n.(*ast.AssignStmt); ok {
			for i, l := range as.Lhs {
				id, ok := l.(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				o := info.Defs[id]
				if o == nil {
					o = info.Uses[id]
				}
				if o == nil {
					continue
				}
				rhs := as.Rhs
				if len(as.Lhs) == len(as.Rhs) {
					rhs = as.Rhs[i : i+1]
				}
				env := false
				for _, r := range rhs {
					if hasEnvCall(r) || usesAny(r, info, envVars) {
						env = true
					}
				}
				if env {
					if !envVars[o] {
						envBlock[o] = owners[as]
					}
					envVars[o] = true
				} else if envVars[o] && envBlock[o] == owners[as] {
					// Unconditional: the same block that set the mark.
					delete(envVars, o)
					delete(envBlock, o)
				}
			}
			return true
		}
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		env := hasEnvCall(ifs.Cond) || usesAny(ifs.Cond, info, envVars)
		if ifs.Init != nil && hasEnvCall(ifs.Init) {
			env = true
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
				sel, ok := v.Fun.(*ast.SelectorExpr)
				if !ok || !reportCalls[sel.Sel.Name] {
					break
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok {
					break
				}
				o := info.Uses[id]
				if o == nil {
					rerr = fmt.Errorf("%s: cannot resolve %s, so the lint cannot tell whether %s.%s reports the test", fset.Position(id.Pos()), id.Name, id.Name, sel.Sel.Name)
					return false
				}
				if tobjs[o] {
					reports = true
				}
			}
			return true
		})
		if returns && !reports && rerr == nil {
			found = true
		}
		return true
	})
	return found, rerr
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

func TestEarlyReturnLintBindsAReportToItsTestingParameter(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_scopes", []string{
		"fixture_test.go:TestEarlyShadowedT",
		"fixture_test.go:TestEarlyClosureParamNameReusedOutside",
		"fixture_test.go:TestEarlyShadowedTInASubtestBody",
	}, "a report counts only on the *testing.T or testing.TB parameter it names; an inner t that is a logger, or a closure's parameter name reused for a logger outside that closure, does not report the test, so its bare return must be flagged; a parameter that shadows the name and is itself a *testing.T must not be")
}

func TestEarlyReturnLintSaysWhenItCannotResolveAReceiver(t *testing.T) {
	t.Parallel()
	got, err := earlyReturnTests(filepath.Join("testdata", "earlyreturn_unresolved"))
	if err == nil {
		t.Fatalf("flagged %v with no error, but the receiver u is declared nowhere, so the lint could not tell whether it is a testing parameter and must say so, not pass or flag the test silently", got)
	}
	if !strings.Contains(err.Error(), "cannot resolve") || !strings.Contains(err.Error(), "u") {
		t.Errorf("the error does not say the lint cannot resolve the receiver u: %v", err)
	}
}

func TestEarlyReturnLintTracksAnEnvironmentVariableByObject(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_envvars", []string{
		"fixture_test.go:TestEarlyGetenvDirectNextLine",
		"fixture_test.go:TestEarlyGetenvAfterAConstant",
	}, "a variable carries the environment only while it holds an os.Getenv or exec.LookPath result; one overwritten with a constant, or an inner variable of the same name, tests something else, so its bare return must not be flagged")
}

func TestEarlyReturnLintReadsAReturnInATestBodyOnly(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_closures", []string{
		"fixture_test.go:TestEarlyInASubtestBody",
	}, "a return inside a func() error closure leaves only the closure, so it is not an early return of the test; a subtest body that returns bare on a missing tool is")
}

func TestEarlyReturnLintKeepsAMarkThroughAConditionalReassignment(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_conditional", []string{
		"fixture_test.go:TestEarlyConditionalOverwrite",
		"fixture_test.go:TestEarlyOverwriteInALoop",
		"fixture_test.go:TestEarlyOverwriteInASwitchCase",
	}, "a reassignment inside an if, a loop or a case may not run, so the variable can still hold the environment result at the check and its bare return must be flagged; an unconditional reassignment in the block that set the mark ends it, so that test must not be flagged")
}

func TestEarlyReturnLintReadsAnAliasedTestingImport(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_aliased", []string{
		"fixture_test.go:TestEarlyInAnAliasedSubtest",
	}, "a parameter of type *tst.T under import tst \"testing\" is a testing parameter, so its subtest body is read and its bare return flagged, and a t.Skip on it reports the test, so that test must not be flagged")
}

func TestEarlyReturnLintSaysWhenTestingIsDotImported(t *testing.T) {
	t.Parallel()
	got, err := earlyReturnTests(filepath.Join("testdata", "earlyreturn_dotimport"))
	if err == nil {
		t.Fatalf("flagged %v with no error, but the file dot-imports testing, so *T cannot be told from any other type and the lint must say so, not read the file", got)
	}
	if !strings.Contains(err.Error(), "dot") {
		t.Errorf("the error does not say the file dot-imports testing: %v", err)
	}
}

func TestEarlyReturnLintFollowsAnEnvironmentValueInAVarDeclaration(t *testing.T) {
	t.Parallel()
	assertEarlyReturnFlagged(t, "earlyreturn_vardecl", []string{
		"fixture_test.go:TestEarlyLocalVar",
		"fixture_test.go:TestEarlyLocalVarInAGroup",
		"fixture_test.go:TestEarlyPackageVar",
	}, "a variable declared with var carries the environment result like one set by := or =, at package level (in any file of the package) or in a function, so a bare return on it must be flagged; one declared from a constant must not")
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
