package proctable

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// askForPs reports whether a string names the ps program by name or by path.
func askForPs(s string) bool {
	return path.Base(s) == "ps"
}

// startsProgram is the set of os/exec calls that take a program name or path.
var startsProgram = map[string]bool{"Command": true, "CommandContext": true, "LookPath": true}

// keepsPs lists the files under cmd and internal that may still start ps. Each
// is named with its reason; a new entry needs a reason as well.
var keepsPs = map[string]string{
	// The darwin kernel table has no CPU or RSS, so the sampler keeps ps for
	// those two columns and reports them unavailable when ps is refused.
	filepath.Join("internal", "procstat", "read_darwin.go"): "CPU and RSS",
	// Tests that read another process's environment with `ps -E`, outside this
	// change; each skips when ps is refused.
	filepath.Join("internal", "bus", "supervisor_env_test.go"):   "ps -E, out of scope",
	filepath.Join("internal", "bus", "supervisor_test.go"):       "ps -E, out of scope",
	filepath.Join("internal", "tmux", "serverenv_other_test.go"): "ps -E, out of scope",
	filepath.Join("internal", "workload", "process_test.go"):     "ps -E, out of scope",
}

// psCalls returns the line of every exec.Command, exec.CommandContext or
// exec.LookPath call in src that names ps: as a string literal in the program argument
// (found from the syntax tree, so a ")" inside the context argument hides nothing), as "/bin/ps", or
// through a constant or variable that holds such a string.
func psCalls(t *testing.T, name string, src []byte) []int {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	holds := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok {
			for i, v := range vs.Values {
				if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING && i < len(vs.Names) {
					if s, err := strconv.Unquote(lit.Value); err == nil && askForPs(s) {
						holds[vs.Names[i].Name] = true
					}
				}
			}
		}
		return true
	})
	var lines []int
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !startsProgram[sel.Sel.Name] {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "exec" {
			return true
		}
		// The program is the first argument, or the second after a context.
		prog := 0
		if sel.Sel.Name == "CommandContext" {
			prog = 1
		}
		if len(call.Args) <= prog {
			return true
		}
		for _, arg := range call.Args[prog : prog+1] {
			hit := false
			ast.Inspect(arg, func(m ast.Node) bool {
				switch v := m.(type) {
				case *ast.BasicLit:
					if s, err := strconv.Unquote(v.Value); v.Kind == token.STRING && err == nil && askForPs(s) {
						hit = true
					}
				case *ast.Ident:
					if holds[v.Name] {
						hit = true
					}
				}
				return !hit
			})
			if hit {
				lines = append(lines, fset.Position(call.Pos()).Line)
				break
			}
		}
		return true
	})
	return lines
}

// GUARD, outside the RED count: a forbid-list over source text, not a behavior
// test. The sites this change moved off ps stay off it, in source and in tests,
// including test files added later. Only the files in keepsPs may start ps.
func TestNoPsExecInSourceOrInTheMovedTests(t *testing.T) {
	root := filepath.Join("..", "..")
	var hits []string
	scanned := 0
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
				return err
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			scanned++
			if _, kept := keepsPs[rel]; kept {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			for _, line := range psCalls(t, rel, b) {
				hits = append(hits, rel+":"+strconv.Itoa(line))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scanned == 0 {
		t.Fatal("the scan read no .go file: the root is wrong, so a clean result means nothing")
	}
	if len(hits) > 0 {
		t.Errorf("these calls still start ps: %v", hits)
	}
}

// GUARD, outside the RED count: the scan itself. It must see each way of
// naming ps, and must leave alone a call that does not name it.
func TestPsScanSeesEachWayOfNamingPs(t *testing.T) {
	bad := map[string]string{
		"plain":      `exec.Command("ps", "-A")`,
		"path":       `exec.Command("/bin/ps", "-A")`,
		"context":    `exec.CommandContext(ctx, "ps")`,
		"nested ctx": `exec.CommandContext(f(ctx), "ps")`,
		"lookpath":   `exec.LookPath("ps")`,
		"const":      "const name = \"ps\"\nvar _ = exec.Command(name)",
		"var":        "var name = \"/usr/bin/ps\"\nvar _ = exec.Command(name)",
	}
	for label, body := range bad {
		src := "package x\nimport \"os/exec\"\nfunc f(c int) int { return c }\nfunc g(ctx int) { _ = " + body + " }\n"
		if strings.HasPrefix(body, "const") || strings.HasPrefix(body, "var") {
			src = "package x\nimport \"os/exec\"\n" + body + "\n"
		}
		if got := psCalls(t, "x.go", []byte(src)); len(got) == 0 {
			t.Errorf("%s: the scan did not see %q", label, body)
		}
	}
	ok := "package x\nimport \"os/exec\"\nfunc g() { _ = exec.Command(\"sleep\", \"1\"); _ = exec.Command(\"echo\", \"ps\") }\n"
	if got := psCalls(t, "x.go", []byte(ok)); len(got) != 0 {
		t.Errorf("the scan flagged a call that does not start ps: lines %v", got)
	}
}
