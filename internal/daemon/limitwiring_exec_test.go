package daemon

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The one process the daemon package may start is the reexec handoff probe: it
// asks the binary the daemon is about to exec whether it can read the
// credential handoff (aae-orc-4h9xp, section 1.1). The architect's ruling lets
// the guard's own tool carry the exception: a named file, a pinned call and a
// pinned argument list, while every other file keeps the ban
// (marvel#556 routes W2 and W3 were closed the same way).

// execAllowedFile is the reexec probe's file. With attachExecFile it is one of
// the two non-test files allowed to import os/exec (director ruling
// 01M88CD904, item 1).
const execAllowedFile = "reexec_handoff.go"

// attachExecFile holds the attach channel's one process.
const attachExecFile = "attach_exec.go"

// keychainExecFile holds the keychain probe's one process: /usr/bin/security
// with the one argument show-keychain-info. Director message
// 01M9H2FYGVC9738F9C3A1VMQBW, amending ruling 01M88CD904, allows it on the
// conditions that it is this file only, with a fixed path and argument, no
// stdin, a bounded timeout, no shell, and a status in place of the output.
const keychainExecFile = "keychain_access.go"

// execImportViolations lists every import in p that opens a route to a socket
// or a process, except os/exec in execAllowedFile.
func execImportViolations(p pkgFiles) []string {
	var out []string
	p.each(func(file string, n ast.Node) bool {
		imp, ok := n.(*ast.ImportSpec)
		if !ok {
			return true
		}
		path, _ := strconv.Unquote(imp.Path.Value)
		switch path {
		case "os/exec":
			if file != execAllowedFile && file != attachExecFile && file != keychainExecFile {
				out = append(out, file+" imports os/exec; only "+execAllowedFile+", "+attachExecFile+" and "+keychainExecFile+" may")
			}
		case "net/http", "net/rpc":
			out = append(out, file+" imports "+path+"; the daemon package opens no other route to a socket or a process")
		}
		return true
	})
	return out
}

func TestOsExecIsAllowedInTheProbeFileAndNowhereElse(t *testing.T) {
	t.Parallel()
	if got := execImportViolations(parseDaemon(t)); len(got) != 0 {
		t.Errorf("the daemon package's own sources break the import guard: %v", got)
	}
}

// A planted import proves the ban still holds for every other file: the same
// source passes under the allowed name and fails under any other.
func TestAnOsExecImportInAnyOtherFileIsStillRefused(t *testing.T) {
	t.Parallel()
	const src = "package daemon\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n"
	plant := func(name string) pkgFiles {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		return pkgFiles{fset: fset, files: map[string]*ast.File{name: f}}
	}
	// Three files may import os/exec: the reexec probe's, the attach
	// command's (director ruling 01M88CD904, item 1) and the keychain probe's
	// (director message 01M9H2FYGVC9738F9C3A1VMQBW). A name that only
	// resembles any of them is refused.
	for _, allowed := range []string{execAllowedFile, "attach_exec.go", "keychain_access.go"} {
		if got := execImportViolations(plant(allowed)); len(got) != 0 {
			t.Errorf("the allowed file %s was refused: %v", allowed, got)
		}
	}
	for _, other := range []string{"daemon.go", "reexec_handoff_extra.go", "planted.go", "attach_exec_extra.go", "keychain_access_extra.go", "keychain.go", "sshattach.go", "sshserver.go"} {
		if got := execImportViolations(plant(other)); len(got) != 1 || !strings.Contains(got[0], other) {
			t.Errorf("os/exec in %s: violations = %v, want one naming the file", other, got)
		}
	}
}

// The inventory: exactly three exec calls in the package, each in one function
// of one file, each with its arguments pinned. The probe's command builder
// takes the resolved exe and the three fixed arguments. The attach command
// builder takes the tmux binary, the socket name the resolver returned, and
// the desk, which the channel has already checked is digits only (director
// ruling 01M88CD904, item 2). Nothing else in the package starts a process.
func TestTheOnlyProcessesTheDaemonStartsAreTheProbeAndTheAttachClient(t *testing.T) {
	t.Parallel()
	const probeKey = "exec.CommandContext in probeCommand (reexec_handoff.go)"
	const attachKey = "exec.Command in attachCommand (attach_exec.go)"
	const keychainKey = "exec.CommandContext in execKeychainRun (keychain_access.go)"
	got := map[string]int{}
	args := map[string][]string{}
	p := parseDaemon(t)
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !isSel(sel, "exec", sel.Sel.Name) || !strings.HasPrefix(sel.Sel.Name, "Command") {
			return true
		}
		key := "exec." + sel.Sel.Name + " in " + fun + " (" + file + ")"
		got[key]++
		for _, a := range call.Args {
			// Quotes are kept: "tmux" the literal and tmux an identifier differ.
			args[key] = append(args[key], strings.Trim(exprText(a), " "))
		}
		return true
	})
	want := map[string]int{probeKey: 1, attachKey: 1, keychainKey: 1}
	for k, n := range got {
		if want[k] != n {
			t.Errorf("%s: %d calls, inventoried as %d", k, n, want[k])
		}
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("inventoried %q: %d calls, now %d", k, n, got[k])
		}
	}
	wantArgs := map[string][]string{
		probeKey:  {"ctx", "exe", `"version"`, `"--capabilities"`, `"--json"`},
		attachKey: {`"tmux"`, `"-L"`, "socket", `"attach"`, `"-t"`, `"%"+desk`},
		// One fixed path and one fixed argument: no keychain name, no caller input.
		keychainKey: {"ctx", "securityProgram", `"show-keychain-info"`},
	}
	for k, w := range wantArgs {
		if strings.Join(args[k], ",") != strings.Join(w, ",") {
			t.Errorf("%s: call arguments are %v, pinned as %v", k, args[k], w)
		}
	}
}

// execCmdLiterals lists every exec.Cmd struct literal in p, in any function or
// at package level. The inventory above counts calls to exec.Command*, and an
// &exec.Cmd{Path: ...} builds a process without one (aae-orc-4h9xp review).
func execCmdLiterals(p pkgFiles) []string {
	var out []string
	p.each(func(file string, n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if ok && lit.Type != nil && isSel(lit.Type, "exec", "Cmd") {
			out = append(out, file+": exec.Cmd literal at "+p.fset.Position(lit.Pos()).String())
		}
		return true
	})
	return out
}

func TestAnExecCmdLiteralIsCountedLikeACall(t *testing.T) {
	t.Parallel()
	const src = "package daemon\n\nimport \"os/exec\"\n\nfunc probeCommand() *exec.Cmd { return &exec.Cmd{Path: \"x\"} }\n\nvar plain = exec.Cmd{}\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, execAllowedFile, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := execCmdLiterals(pkgFiles{fset: fset, files: map[string]*ast.File{execAllowedFile: f}})
	if len(got) != 2 {
		t.Errorf("exec.Cmd literals found = %v, want the pointer literal and the value literal", got)
	}
	if real := execCmdLiterals(parseDaemon(t)); len(real) != 0 {
		t.Errorf("the daemon package builds a process from a struct literal: %v", real)
	}
}

func exprText(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.BasicLit:
		return v.Value
	case *ast.BinaryExpr:
		return exprText(v.X) + v.Op.String() + exprText(v.Y)
	}
	return "?"
}

// The command itself, as the ruling pins it: argv0 is the exe the reexec
// already resolved, the environment is an empty slice and not nil (a nil Env
// would inherit the daemon's), stdin is nil, stdout is read through a small cap,
// and the timeout is two seconds.
func TestTheProbeCommandIsExactlyTheRuledShape(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	cmd := probeCommand(context.Background(), "/opt/marvel/marvel-target", &out)
	if cmd.Path != "/opt/marvel/marvel-target" {
		t.Errorf("argv0 = %q, want the resolved exe", cmd.Path)
	}
	if got := strings.Join(cmd.Args, " "); got != "/opt/marvel/marvel-target version --capabilities --json" {
		t.Errorf("args = %q", got)
	}
	if cmd.Env == nil || len(cmd.Env) != 0 {
		t.Errorf("Env = %#v, want an empty non-nil slice so the daemon's environment never reaches the target", cmd.Env)
	}
	if cmd.Stdin != nil {
		t.Errorf("Stdin = %v, want nil", cmd.Stdin)
	}
	lw, ok := cmd.Stdout.(*limitedWriter)
	if !ok || lw.left != 4096 {
		t.Errorf("Stdout = %#v, want a limitedWriter capped at 4096 bytes", cmd.Stdout)
	}
	if len(cmd.ExtraFiles) != 0 {
		t.Errorf("ExtraFiles = %v, want none: the probe runs before the pipe exists", cmd.ExtraFiles)
	}
	if handoffProbeTimeout != 2*time.Second {
		t.Errorf("probe timeout = %s, want 2s", handoffProbeTimeout)
	}
}

// The keychain probe's timeout and result mapping live in keychainWithin, which
// the behavior test TestKeychainWithinBoundsTheRunAndReadsItsContext drives with
// a fake runner. This is the structural half, with three claims: keychainWithin
// assigns ctx exactly once, from `context.WithTimeout(context.Background(),
// timeout)`, so a WithCancel, a second assignment or a shadowing reassignment
// fails; it has one return, `runOutcome(ctx, run(ctx))`; and execKeychainRun's
// one return hands it keychainProbeTimeout and the pinned exec run inside a
// function literal, so the bound's value and the exec call stay where the
// constant test and the inventory above pin them.
func TestKeychainRunShapeIsPinned(t *testing.T) {
	t.Parallel()
	within, wrapped, literalPinned, ctxAssigns, ctxFromTimeout := 0, 0, 0, 0, 0
	parseDaemon(t).eachFunc(func(file, fun string, n ast.Node) bool {
		if file != keychainExecFile {
			return true
		}
		if as, ok := n.(*ast.AssignStmt); ok && fun == "keychainWithin" {
			for _, lhs := range as.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == "ctx" {
					ctxAssigns++
					if len(as.Rhs) == 1 && types.ExprString(as.Rhs[0]) == "context.WithTimeout(context.Background(), timeout)" {
						ctxFromTimeout++
					}
				}
			}
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return true
		}
		switch fun {
		case "keychainWithin":
			if types.ExprString(ret.Results[0]) == "runOutcome(ctx, run(ctx))" {
				within++
			}
		case "execKeychainRun":
			if call, ok := ret.Results[0].(*ast.CallExpr); ok && types.ExprString(call.Fun) == "keychainWithin" &&
				len(call.Args) == 2 && types.ExprString(call.Args[0]) == "keychainProbeTimeout" {
				wrapped++
				if lit, ok := call.Args[1].(*ast.FuncLit); ok && keychainLiteralIsPinned(lit) {
					literalPinned++
				}
			}
		}
		return true
	})
	if ctxAssigns != 1 || ctxFromTimeout != 1 {
		t.Errorf("keychainWithin assigns ctx %d time(s), %d from WithTimeout(context.Background(), timeout); want 1 and 1", ctxAssigns, ctxFromTimeout)
	}
	if within != 1 || wrapped != 1 {
		t.Errorf("keychainWithin returns runOutcome(ctx, run(ctx)) %d time(s) and execKeychainRun hands it keychainProbeTimeout %d time(s); want 1 and 1", within, wrapped)
	}
	if literalPinned != 1 {
		t.Errorf("execKeychainRun's function literal is exactly the pinned return of the exec run on its own ctx %d time(s); want 1", literalPinned)
	}
}

// keychainLiteralIsPinned reports whether lit takes one parameter named ctx and
// has a single statement: a return of the exec call that waits for the
// program, .Run(), on that ctx. A .Start() would return once the process
// launched, so Readable would go true without waiting for the answer, and a
// reassigned ctx would drop the timeout's bound; neither is a single pinned
// return.
func keychainLiteralIsPinned(lit *ast.FuncLit) bool {
	params := lit.Type.Params.List
	if len(params) != 1 || len(params[0].Names) != 1 || params[0].Names[0].Name != "ctx" {
		return false
	}
	if len(lit.Body.List) != 1 {
		return false
	}
	ret, ok := lit.Body.List[0].(*ast.ReturnStmt)
	return ok && len(ret.Results) == 1 &&
		types.ExprString(ret.Results[0]) == `exec.CommandContext(ctx, securityProgram, "show-keychain-info").Run()`
}

// keychainAccess is where the daemon picks the runner and the platform it hands
// probeKeychain. The behavior tests inject d.keychainRun and d.keychainGOOS, so
// nothing else would notice the fallback for a zero Daemon change to a stub that
// returns nil (which would read every session as keychain-readable), to another
// platform name, or a write that sticks after the first probe. This is the
// structural half, with these claims for both locals, run and goos: each is
// declared once, with `:=`, from its seam (d.keychainRun, d.keychainGOOS); the
// only other write is the fallback, `run = execKeychainRun` or
// `goos = runtime.GOOS`, once, as the whole body of its `== nil` or `== ""`
// check; no address is taken of either local, and neither is a range target or
// an inc/dec target; and the one return is `probeKeychain(goos, run)`.
func TestKeychainAccessFallsBackToTheExecRunner(t *testing.T) {
	t.Parallel()
	type local struct {
		seam, cond, fallback string
		declared, fallbacks  int
	}
	locals := map[string]*local{
		"run":  {seam: "d.keychainRun", cond: "run == nil", fallback: "execKeychainRun"},
		"goos": {seam: "d.keychainGOOS", cond: `goos == ""`, fallback: "runtime.GOOS"},
	}
	var otherWrites []string
	returns := 0
	p := parseDaemon(t)
	named := func(e ast.Expr) *local {
		for {
			paren, ok := e.(*ast.ParenExpr)
			if !ok {
				break
			}
			e = paren.X
		}
		if id, ok := e.(*ast.Ident); ok {
			return locals[id.Name]
		}
		return nil
	}
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		if file != keychainExecFile || fun != "*Daemon.keychainAccess" {
			return true
		}
		bad := func(n ast.Node, what string) {
			otherWrites = append(otherWrites, p.fset.Position(n.Pos()).String()+": "+what)
		}
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				l := named(lhs)
				if l == nil {
					continue
				}
				name := types.ExprString(lhs)
				switch {
				case len(s.Lhs) == 1 && len(s.Rhs) == 1 && s.Tok == token.DEFINE && types.ExprString(s.Rhs[0]) == l.seam:
					l.declared++
				case len(s.Lhs) == 1 && len(s.Rhs) == 1 && s.Tok == token.ASSIGN && types.ExprString(s.Rhs[0]) == l.fallback:
					// counted as the fallback only where the if below finds it
				default:
					bad(s, "writes "+name+" (lhs "+strconv.Itoa(i)+")")
				}
			}
		case *ast.IncDecStmt:
			if named(s.X) != nil {
				bad(s, "inc/dec of "+types.ExprString(s.X))
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{s.Key, s.Value} {
				if e != nil && named(e) != nil {
					bad(s, "ranges into "+types.ExprString(e))
				}
			}
		case *ast.UnaryExpr:
			if s.Op == token.AND && named(s.X) != nil {
				bad(s, "takes the address of "+types.ExprString(s.X))
			}
		case *ast.IfStmt:
			for _, l := range locals {
				if types.ExprString(s.Cond) == l.cond && s.Init == nil && s.Else == nil && len(s.Body.List) == 1 {
					if as, ok := s.Body.List[0].(*ast.AssignStmt); ok && as.Tok == token.ASSIGN && len(as.Lhs) == 1 &&
						len(as.Rhs) == 1 && types.ExprString(as.Rhs[0]) == l.fallback && named(as.Lhs[0]) == l {
						l.fallbacks++
					}
				}
			}
		case *ast.ReturnStmt:
			if len(s.Results) == 1 && types.ExprString(s.Results[0]) == "probeKeychain(goos, run)" {
				returns++
			}
		}
		return true
	})
	for name, l := range locals {
		if l.declared != 1 || l.fallbacks != 1 {
			t.Errorf("keychainAccess: %s declared from %s %d time(s), fallback to %s under `%s` %d; want 1 and 1", name, l.seam, l.declared, l.fallback, l.cond, l.fallbacks)
		}
	}
	if len(otherWrites) > 0 || returns != 1 {
		t.Errorf("keychainAccess: other writes to run or goos %v; return probeKeychain(goos, run) %d time(s), want none and 1", otherWrites, returns)
	}
}

// TestKeychainSeamsAppearOnlyAtTheirAllowedSites: keychainRun and keychainGOOS
// are test seams, held in keychainProbeState. keychainAccess falls back to the
// real exec runner and runtime.GOOS only while they are unset, so any write in a
// non-test file would replace the real probe for every daemon and leave the
// package tests green. Blocking write forms one by one kept losing (an
// assignment, a parenthesized left side, an address taken, a range target, a
// positional literal), so this is an allowlist: in the non-test files, every
// identifier named keychainRun, keychainGOOS or keychainProbeState must sit at
// one of the sites below, counted exactly, whatever the syntax around it. Any
// other mention, as an assignment, a range or inc/dec target, a method value, an
// address, a keyed literal or a use in a new function, fails. A composite
// literal of keychainProbeState fails on its own too, positional or keyed, since
// the type has no constructor and its zero value is the production value, and so
// does an & whose operand is a seam selector, at the allowed sites too: the seams
// are read by value only.
func TestKeychainSeamsAppearOnlyAtTheirAllowedSites(t *testing.T) {
	t.Parallel()
	allowed := map[string]int{
		// the type, its two fields, and the one embedding in Daemon
		"keychain_access.go|type keychainProbeState|keychainProbeState": 1,
		"keychain_access.go|type keychainProbeState|keychainRun":        1,
		"keychain_access.go|type keychainProbeState|keychainGOOS":       1,
		"daemon.go|type Daemon|keychainProbeState":                      1,
		// the one read of each seam
		"keychain_access.go|*Daemon.keychainAccess|keychainRun":  1,
		"keychain_access.go|*Daemon.keychainAccess|keychainGOOS": 1,
	}
	names := map[string]bool{"keychainRun": true, "keychainGOOS": true, "keychainProbeState": true}
	got := map[string]int{}
	var literals []string
	p := parseDaemon(t)
	for file, f := range p.files {
		for _, decl := range f.Decls {
			where := "decl"
			switch d := decl.(type) {
			case *ast.FuncDecl:
				where = enclosing(d)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						where = "type " + ts.Name.Name
					}
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					if names[x.Name] {
						got[file+"|"+where+"|"+x.Name]++
					}
				case *ast.CompositeLit:
					if id, ok := x.Type.(*ast.Ident); ok && id.Name == "keychainProbeState" {
						literals = append(literals, p.fset.Position(x.Pos()).String()+": composite literal of keychainProbeState")
					}
				case *ast.UnaryExpr:
					op := x.X
					for {
						paren, ok := op.(*ast.ParenExpr)
						if !ok {
							break
						}
						op = paren.X
					}
					if sel, ok := op.(*ast.SelectorExpr); ok && x.Op == token.AND && names[sel.Sel.Name] {
						literals = append(literals, p.fset.Position(x.Pos()).String()+": address taken of "+types.ExprString(sel))
					}
				}
				return true
			})
		}
	}
	var problems []string
	for k, n := range got {
		if allowed[k] != n {
			problems = append(problems, fmt.Sprintf("%s: %d mention(s), allowed %d", k, n, allowed[k]))
		}
	}
	for k, n := range allowed {
		if got[k] != n {
			problems = append(problems, fmt.Sprintf("%s: %d mention(s), allowed %d", k, got[k], n))
		}
	}
	problems = append(problems, literals...)
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("a keychain test seam appears outside its allowed sites, which would skip the real probe:\n%s", strings.Join(problems, "\n"))
	}
}
