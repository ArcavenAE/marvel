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

// keptPs is what one file may still run. The entry is keyed on the call, not
// the file: the file may start ps as many times as calls says, and each call
// must begin with the literal arguments in args, so a new ps call of another
// shape in the same file is a hit.
type keptPs struct {
	reason string
	args   []string
	calls  int
}

// keepsPs lists the files under cmd and internal that may still start ps. Each
// is named with its reason; a new entry needs a reason as well.
var keepsPs = map[string]keptPs{
	// The darwin kernel table has no CPU or RSS, so the sampler keeps ps for
	// those two columns (the one call, in runPS, takes them as its argument) and
	// reports them unavailable when ps is refused.
	filepath.Join("internal", "procstat", "read_darwin.go"): {"CPU and RSS", []string{"-A", "-o"}, 1},
	// Tests that read another process's environment with `ps -E`, outside this
	// change; each skips when ps is refused.
	filepath.Join("internal", "bus", "supervisor_env_test.go"):   {"ps -E, out of scope", []string{"-E"}, 1},
	filepath.Join("internal", "bus", "supervisor_test.go"):       {"ps -E, out of scope", []string{"-E"}, 1},
	filepath.Join("internal", "tmux", "serverenv_other_test.go"): {"ps -E, out of scope", []string{"-E"}, 1},
	filepath.Join("internal", "workload", "process_test.go"):     {"ps -E, out of scope", []string{"-E"}, 1},
}

// psCall is one call that names ps: its line, and the string literals that
// follow the program in its argument list.
type psCall struct {
	line int
	args []string
}

// allows says whether the calls in one file fit what keepsPs lets it run.
func (k keptPs) allows(calls []psCall) bool {
	if len(calls) != k.calls {
		return false
	}
	for _, c := range calls {
		if len(c.args) < len(k.args) {
			return false
		}
		for i, want := range k.args {
			if c.args[i] != want {
				return false
			}
		}
	}
	return true
}

// psCalls returns the line of every exec.Command, exec.CommandContext or
// exec.LookPath call in src that names ps: as a string literal in the program argument
// (found from the syntax tree, so a ")" inside the context argument hides nothing), as "/bin/ps", or
// through a constant or variable that holds such a string.
func psCalls(t *testing.T, name string, src []byte) []psCall {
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
	var found []psCall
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
				c := psCall{line: fset.Position(call.Pos()).Line}
				for _, a := range call.Args[prog+1:] {
					if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil {
							c.args = append(c.args, s)
						}
						continue
					}
					break
				}
				found = append(found, c)
				break
			}
		}
		return true
	})
	return found
}

// GUARD, outside the RED count: a forbid-list over source text, not a behavior
// test. The sites this change moved off ps stay off it, in source and in tests,
// including test files added later. Only the calls keepsPs names may start ps.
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
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			calls := psCalls(t, rel, b)
			if kept, ok := keepsPs[rel]; ok && kept.allows(calls) {
				return nil
			}
			for _, c := range calls {
				hits = append(hits, rel+":"+strconv.Itoa(c.line))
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

// GUARD, outside the RED count: keepsPs is keyed on the call. A kept file that
// starts ps a second time, or with other arguments, is a hit.
func TestKeptPsAllowsOnlyItsOwnCalls(t *testing.T) {
	kept := keptPs{reason: "x", args: []string{"-E"}, calls: 1}
	own := psCall{line: 1, args: []string{"-E", "-o", "command="}}
	if !kept.allows([]psCall{own}) {
		t.Error("the call the entry names was refused")
	}
	if kept.allows([]psCall{own, own}) {
		t.Error("a second ps call in the kept file passed")
	}
	if kept.allows([]psCall{{line: 2, args: []string{"-A"}}}) {
		t.Error("a ps call with other arguments passed")
	}
}
