// Package changedtests picks the Go tests a change adds or edits, so CI can
// repeat only those under -race. A helper-only edit selects nothing: the
// selection is by the text of each Test function.
package changedtests

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/scanner"
	"go/token"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Count is how many times CI repeats a selected test.
const Count = 20

// Timeout is go test's limit for one package's repeats. Its own default of 10
// minutes fails a test that takes over 30 seconds, and a change to many slow
// tests in one package can pass 20 minutes with none failing (marvel#1952).
// The job's timeout-minutes in .github/workflows/ci.yml leaves room for this.
const Timeout = "40m"

// File is one _test.go file at both ends of a change. Base is nil for a file
// the change adds, and Head is nil for one it removes.
type File struct {
	Path       string
	Base, Head []byte
}

// Skip is a changed test file, or one of its tests, that is not repeated.
type Skip struct{ Path, Test, Reason string }

const (
	notBuilt  = "not built on linux/amd64"
	unchanged = "no new or edited Test function"
)

// Run is one go test invocation: a package directory and its selected tests.
type Run struct {
	Dir   string
	Tests []string
}

// Select returns the names of the tests in head that base lacks or words
// differently. Comment and layout edits do not count.
func Select(base, head []byte) ([]string, error) {
	after, err := tests(head)
	if err != nil {
		return nil, err
	}
	before := map[string]string{}
	if base != nil {
		if before, err = tests(base); err != nil {
			return nil, err
		}
	}
	var names []string
	for name, text := range after {
		if before[name] != text {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// tests maps each Test function in src to its tokens, comments and layout
// left out, so only a change in what it says makes two of them differ.
func tests(src []byte) (map[string]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !isTest(fn) {
			continue
		}
		out[fn.Name.Name] = words(src[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset])
	}
	return out, nil
}

// isTest reports whether go test would run fn as a test.
func isTest(fn *ast.FuncDecl) bool {
	rest, ok := strings.CutPrefix(fn.Name.Name, "Test")
	if !ok || fn.Recv != nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(rest); unicode.IsLower(r) {
		return false
	}
	star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "T"
}

// words joins the Go tokens of src. Semicolons are dropped because the scanner
// inserts them according to line breaks, which are layout.
func words(src []byte) string {
	fset := token.NewFileSet()
	var sc scanner.Scanner
	sc.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
	var b strings.Builder
	for {
		_, tok, lit := sc.Scan()
		switch {
		case tok == token.EOF:
			return b.String()
		case tok == token.SEMICOLON:
			continue
		case lit == "":
			lit = tok.String()
		}
		b.WriteString(lit)
		b.WriteByte(0)
	}
}

// builtOnLinux reports whether the CI job's go test -race compiles the file, by
// its name suffix and build constraint.
func builtOnLinux(name string, src []byte) (bool, error) {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = "linux", "amd64", true
	ctx.BuildTags = []string{"race"}
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
	return ctx.MatchFile(path.Dir(name), path.Base(name))
}

// Plan groups the selected tests of every file by package directory, and lists
// what it leaves out. A test is taken only from a file that linux builds, so
// an unchanged test of the same name never stands in for a changed one.
func Plan(files []File) ([]Run, []Skip, error) {
	byDir := map[string][]string{}
	var skipped []Skip
	for _, f := range files {
		if f.Head == nil {
			continue
		}
		names, err := Select(f.Base, f.Head)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f.Path, err)
		}
		if len(names) == 0 {
			skipped = append(skipped, Skip{Path: f.Path, Reason: unchanged})
			continue
		}
		built, err := builtOnLinux(f.Path, f.Head)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f.Path, err)
		}
		if !built {
			for _, name := range names {
				skipped = append(skipped, Skip{Path: f.Path, Test: name, Reason: notBuilt})
			}
			continue
		}
		dir := path.Dir(f.Path)
		byDir[dir] = append(byDir[dir], names...)
	}
	var runs []Run
	for _, dir := range slices.Sorted(maps.Keys(byDir)) {
		names := byDir[dir]
		slices.Sort(names)
		runs = append(runs, Run{Dir: dir, Tests: slices.Compact(names)})
	}
	return runs, skipped, nil
}

// Args are the go command's arguments for the run.
func (r Run) Args() []string {
	return []string{
		"test", "-race", "-count=" + strconv.Itoa(Count), "-timeout=" + Timeout,
		"-run", "^(" + strings.Join(r.Tests, "|") + ")$", "./" + r.Dir,
	}
}
