package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The isolated packages (internal/panemenu, internal/limitact) can reach a pane
// only through what the daemon hands them. This reads EVERY non-test file of the
// daemon package, not a list of files, and pins that hand-off to exact
// expressions, so a new file cannot slip a different sender or capture in
// (marvel#556 review: the first guard enumerated files).

type pkgFiles struct {
	fset  *token.FileSet
	files map[string]*ast.File
}

func parseDaemon(t *testing.T) pkgFiles {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil || len(names) == 0 {
		t.Fatalf("no daemon sources: %v", err)
	}
	p := pkgFiles{fset: token.NewFileSet(), files: map[string]*ast.File{}}
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		src, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(p.fset, n, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		p.files[n] = f
	}
	return p
}

func (p pkgFiles) each(fn func(name string, n ast.Node) bool) {
	var names []string
	for n := range p.files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		ast.Inspect(p.files[n], func(x ast.Node) bool { return fn(n, x) })
	}
}

func isSel(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

// fieldExprs maps a composite literal's keys to their expressions as source text.
func fieldExprs(lit *ast.CompositeLit) map[string]string {
	out := map[string]string{}
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			out["<positional>"] = types.ExprString(el)
			continue
		}
		out[types.ExprString(kv.Key)] = types.ExprString(kv.Value)
	}
	return out
}

func expectFields(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: field %s is %q, pinned as %q", what, k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: unpinned field %s = %s", what, k, got[k])
		}
	}
}

// limitSender is the only SendKeys the limit action can cause: the constant
// key, not literal, no Enter. limitKey is "2".
func TestLimitSenderIsPinned(t *testing.T) {
	t.Parallel()
	p := parseDaemon(t)
	var keyConst string
	var sendCalls, senderDecls int
	p.each(func(name string, n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			if len(x.Names) == 1 && x.Names[0].Name == "limitKey" && len(x.Values) == 1 {
				if lit, ok := x.Values[0].(*ast.BasicLit); ok {
					keyConst, _ = strconv.Unquote(lit.Value)
				}
			}
		case *ast.FuncDecl:
			if x.Name.Name != "limitSender" {
				return true
			}
			senderDecls++
			ast.Inspect(x, func(m ast.Node) bool {
				c, ok := m.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SendKeys" {
					sendCalls++
					got := make([]string, len(c.Args))
					for i, a := range c.Args {
						got[i] = types.ExprString(a)
					}
					if strings.Join(got, ",") != "paneID,limitKey,false,false" {
						t.Errorf("SendKeys arguments are (%s), pinned as (paneID,limitKey,false,false)", strings.Join(got, ","))
					}
				}
				return true
			})
		}
		return true
	})
	if keyConst != "2" {
		t.Errorf("limitKey = %q, want \"2\"", keyConst)
	}
	if senderDecls != 1 || sendCalls != 1 {
		t.Errorf("limitSender declared %d times with %d SendKeys calls, want 1 and 1", senderDecls, sendCalls)
	}
}

// The action is built once, in newLimitAction, from exactly these four
// expressions, and limitSender is referenced nowhere else. A new file's sender or
// capture cannot be substituted without changing a pinned expression here.
func TestLimitActionIsBuiltOnlyFromThePinnedExpressions(t *testing.T) {
	t.Parallel()
	p := parseDaemon(t)
	var builds, senderUses int
	p.each(func(name string, n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if isSel(x.Fun, "limitact", "New") {
				builds++
				if len(x.Args) != 1 {
					t.Errorf("limitact.New takes one Deps literal")
					return true
				}
				lit, ok := x.Args[0].(*ast.CompositeLit)
				if !ok {
					t.Errorf("%s: limitact.New is not given a literal", name)
					return true
				}
				expectFields(t, "limitact.Deps", fieldExprs(lit), map[string]string{
					"Samples": "d.limitMenu",
					"Events":  "d.events",
					"Send":    "limitSender(d.driver)",
					"Capture": "d.driver.CapturePaneJoined",
				})
			}
		case *ast.Ident:
			if x.Name == "limitSender" {
				senderUses++
			}
		}
		return true
	})
	if builds != 1 {
		t.Errorf("limitact.New is called %d times, want 1", builds)
	}
	if senderUses != 2 { // the declaration and its one use
		t.Errorf("limitSender is named %d times, want 2 (declaration and one use)", senderUses)
	}
}

// The pane-menu source is built once, with pinned fields; its in-front function
// calls d.driver.PaneForeground (a call, not a blank assignment) and no other
// driver method.
func TestPaneMenuSourceIsBuiltOnlyFromThePinnedExpressions(t *testing.T) {
	t.Parallel()
	p := parseDaemon(t)
	builds := 0
	p.each(func(name string, n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || !isSel(lit.Type, "panemenu", "Config") {
			return true
		}
		builds++
		fields := fieldExprs(lit)
		inFront := fields["InFront"]
		delete(fields, "InFront")
		expectFields(t, "panemenu.Config", fields, map[string]string{
			"Samples":  "d.limitMenu",
			"Store":    "d.store",
			"Readings": "d.accounts",
			"Events":   "d.events",
			"Capture":  "d.driver.CapturePaneJoined",
			"Hooks":    "d.newLimitAction().Hooks()",
			"HostZone": "d.hostLocation",
		})
		if inFront == "" {
			t.Error("panemenu.Config has no InFront")
		}
		var fn *ast.FuncLit
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok && types.ExprString(kv.Key) == "InFront" {
				fn, _ = kv.Value.(*ast.FuncLit)
			}
		}
		if fn == nil {
			t.Error("InFront is not a function literal")
			return true
		}
		called := false
		ast.Inspect(fn, func(m ast.Node) bool {
			if c, ok := m.(*ast.CallExpr); ok && types.ExprString(c.Fun) == "d.driver.PaneForeground" {
				called = true
			}
			if sel, ok := m.(*ast.SelectorExpr); ok {
				if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "driver" && sel.Sel.Name != "PaneForeground" {
					t.Errorf("InFront touches d.driver.%s", sel.Sel.Name)
				}
			}
			return true
		})
		if !called {
			t.Error("InFront does not call d.driver.PaneForeground")
		}
		return true
	})
	if builds != 1 {
		t.Errorf("panemenu.Config is built %d times, want 1", builds)
	}
	newCalls := 0
	p.each(func(name string, n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && isSel(c.Fun, "panemenu", "New") {
			newCalls++
			if len(c.Args) != 1 || types.ExprString(c.Args[0]) != "cfg" {
				t.Errorf("%s: panemenu.New is not called with the one built cfg", name)
			}
		}
		return true
	})
	if newCalls != 1 {
		t.Errorf("panemenu.New is called %d times, want 1", newCalls)
	}
}

// enclosing names the top-level function a node sits in: "Recv.Name" or "Name".
func enclosing(fd *ast.FuncDecl) string {
	if fd.Recv != nil && len(fd.Recv.List) == 1 {
		return types.ExprString(fd.Recv.List[0].Type) + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// eachFunc walks every top-level function of the daemon package, with the
// function's name, so a finding can say where it is.
func (p pkgFiles) eachFunc(fn func(file, fun string, n ast.Node) bool) {
	p.each(func(file string, n ast.Node) bool {
		fd, ok := n.(*ast.FuncDecl)
		if !ok {
			return true
		}
		ast.Inspect(fd, func(m ast.Node) bool { return fn(file, enclosing(fd), m) })
		return false
	})
}

// Every place in the daemon that can press a key is listed here, keyed by the
// function it sits in. A new call site anywhere in the package, in a new file, a
// goroutine, an event watcher or a closure assigned to a field, changes the
// count and fails this test (marvel#556 review r4: routes N1, N3, N10 all added a
// SendKeys call). SendKeys is also never used as a value.
func TestEveryKeyPressInTheDaemonIsInventoried(t *testing.T) {
	t.Parallel()
	want := map[string]int{
		"*Daemon.notifyHandoff": 1, // the max-age handoff request, after the pre-flight
		"sendInject":            2, // the operator's inject: clear key, then the text; handleInjectAs hands it the driver
		"limitSender":           1, // the limit action's digit
		"devChannelsSender":     1, // the dev-channels answer's Enter, on the selected option 1
	}
	got := map[string]int{}
	p := parseDaemon(t)
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SendKeys" {
				got[fun]++
			}
		}
		return true
	})
	// A method value (x.SendKeys not called) is a hidden call site.
	calls := map[ast.Node]bool{}
	p.each(func(file string, n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			calls[c.Fun] = true
		}
		return true
	})
	p.each(func(file string, n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "SendKeys" && !calls[sel] {
			t.Errorf("%s: SendKeys used as a value", file)
		}
		return true
	})
	for fun, n := range got {
		if want[fun] != n {
			t.Errorf("%s calls SendKeys %d times, inventoried as %d", fun, n, want[fun])
		}
	}
	for fun, n := range want {
		if got[fun] != n {
			t.Errorf("%s was inventoried with %d SendKeys calls and has %d", fun, n, got[fun])
		}
	}
}

// The driver is reached in the daemon only through these methods, from these
// functions, and escapes as a bare value only into these. In the two wiring
// files only the two read-only methods appear.
func TestDriverIsReachedOnlyThroughTheInventory(t *testing.T) {
	t.Parallel()
	wantUse := map[string]bool{
		"*Daemon.handleCapture d.driver.CapturePane":                 true,
		"*Daemon.handleCapture d.driver.CapturePaneRange":            true,
		"*Daemon.captureRetiredScreen d.driver.CapturePaneRange":     true, // a retiring seat's last screen, read only
		"*Daemon.handleCapture d.driver.CapturePaneEscapes":          true,
		"*Daemon.handleCapture d.driver.CapturePaneRangeEscapes":     true,
		"*Daemon.readComposerAfterNudge d.driver.CapturePane":        true,
		"*Daemon.readComposerAfterNudge d.driver.CapturePaneEscapes": true,
		"*Daemon.repaintSettled d.driver.Repaint":                    true,
		"*Daemon.notifyHandoff d.driver.SendKeys":                    true,
		"*Daemon.startWatchdog d.driver.PaneForeground":              true,
		"*Daemon.handleDaemonStatus d.driver.Socket":                 true, // read-only: the name, never a pane
		"*Daemon.resolveAttachDesk d.driver.Socket":                  true, // read-only: the name the attach channel's tmux client is told, never a pane
		"*Daemon.startWatchdog d.driver.CapturePaneJoined":           true,
		"preflightRefusal driver.CapturePaneJoined":                  true,
		"bareDigitRefusal driver.CapturePaneEscapes":                 true,
		"limitSender drv.SendKeys":                                   true,
		"devChannelsSender drv.SendKeys":                             true, // the one Enter of the dev-channels answer
		"*Daemon.newDevChannelsAnswer d.driver.CapturePaneJoined":    true, // read-only: confirms the prompt went
		"sendInject drv.SendKeys":                                    true,
		"*Daemon.newLimitAction d.driver.CapturePaneJoined":          true,
		"*Daemon.paneMenuSource d.driver.CapturePaneJoined":          true,
		"*Daemon.paneMenuSource d.driver.PaneForeground":             true,
		"*Daemon.productionCollector d.driver.Unguarded":             true, // suspend: the two read-only pid calls, past the gate (tmux's unguarded-site test lists the calls)
		"NewWithOptions driver.SetSuspendGate":                       true, // wires the suspend gate once, at construction
		"NewWithOptions driver.SetTiming":                            true, // wires the timing registry once, at construction
		"*Daemon.loadSeatEnv d.driver.SetSeatEnv":                    true, // wires the cluster's seat_env once, at start; no pane is read or keyed
		"*Daemon.loadSeatEnv d.driver.SetSeatSecretNames":            true, // wires the seat secret variable names once, at start
		"*Daemon.loadSeatEnv d.driver.StripServerEnv":                true, // removes those names from a running server's global environment, by name
		"*Daemon.productionCollector drv.ServerPID":                  true, // read-only, through the unguarded view
		"*Daemon.productionCollector drv.PanePIDs":                   true, // read-only, through the unguarded view
	}
	wantValue := map[string]bool{
		"*Daemon.handleInjectAs":       true, // preflightRefusal(d.driver, ...), bareDigitRefusal(d.driver, ...), sendInject(d.driver, ...)
		"*Daemon.notifyHandoff":        true, // preflightRefusal(d.driver, ...)
		"*Daemon.newLimitAction":       true, // limitSender(d.driver)
		"*Daemon.newDevChannelsAnswer": true, // devChannelsSender(d.driver)
		"*Daemon.loadSeatEnv":          true, // d.driver == nil: the guard for a daemon built without a driver
		"*Daemon.paneSource":           true, // returned as composerPane (three reads, no keys), for paneReads.refresh and stamp
	}
	wiring := map[string]bool{"CapturePaneJoined": true, "PaneForeground": true}
	p := parseDaemon(t)
	used := map[string]bool{}
	values := map[string]bool{}
	p.each(func(file string, n ast.Node) bool {
		fd, ok := n.(*ast.FuncDecl)
		if !ok {
			return true
		}
		fun := enclosing(fd)
		selOfSel := map[ast.Node]bool{}
		ast.Inspect(fd, func(m ast.Node) bool {
			sel, ok := m.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x := types.ExprString(sel.X); x == "d.driver" || x == "driver" || x == "drv" {
				key := fun + " " + x + "." + sel.Sel.Name
				used[key] = true
				if !wantUse[key] {
					t.Errorf("%s: %s is not in the driver inventory", file, key)
				}
				if (file == "panemenu.go" || file == "limitaction.go" || file == "devchan.go") && x == "d.driver" && !wiring[sel.Sel.Name] {
					t.Errorf("%s: wiring file calls d.driver.%s; only CapturePaneJoined and PaneForeground", file, sel.Sel.Name)
				}
				selOfSel[sel.X] = true
			}
			return true
		})
		ast.Inspect(fd, func(m ast.Node) bool {
			if sel, ok := m.(*ast.SelectorExpr); ok && types.ExprString(sel) == "d.driver" && !selOfSel[sel] {
				values[fun] = true
				if !wantValue[fun] {
					t.Errorf("%s: d.driver escapes as a value in %s", file, fun)
				}
			}
			return true
		})
		return false
	})
	for k := range wantUse {
		if !used[k] {
			t.Errorf("inventoried driver use %q is gone; update the inventory", k)
		}
	}
	for k := range wantValue {
		if !values[k] {
			t.Errorf("inventoried driver value use in %s is gone", k)
		}
	}
}

// The pane-menu source and the limit action are not addressable from the daemon
// once built. Nothing in the package assigns through d.paneMenu or d.limitAct,
// the daemon holds no field typed as the source or the action, and the only
// assignments to the source's wiring fields are the pinned lines in
// paneMenuSource (marvel#556 review r4: routes N3 and N10 reassigned a field of
// the built source from a new file).
func TestBuiltSourceAndActionCannotBeReassigned(t *testing.T) {
	t.Parallel()
	p := parseDaemon(t)
	wiringFields := map[string]bool{"Hooks": true, "Capture": true, "InFront": true, "Send": true, "Matched": true, "Seen": true, "Cleared": true}
	pinned := map[string]string{"d.paneMenu": "panemenu.New(cfg)"}
	seen := map[string]int{}
	check := func(file, fun string, lhs, rhs ast.Expr) {
		l := types.ExprString(lhs)
		root := l
		if i := strings.IndexAny(l, ".[("); i >= 0 {
			if strings.HasPrefix(l, "d.") {
				if j := strings.IndexAny(l[2:], ".[("); j >= 0 {
					root = l[:2+j]
				}
			} else {
				root = l[:i]
			}
		}
		banned := root == "d.paneMenu" || root == "d.limitAct"
		if sel, ok := lhs.(*ast.SelectorExpr); ok && wiringFields[sel.Sel.Name] {
			banned = true
		}
		if !banned {
			return
		}
		want, ok := pinned[l]
		if !ok || fun != "*Daemon.paneMenuSource" || file != "panemenu.go" || rhs == nil || types.ExprString(rhs) != want {
			t.Errorf("%s: %s assigns %s; only the pinned lines in paneMenuSource may assign the source", file, fun, l)
			return
		}
		seen[l]++
	}
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				var r ast.Expr
				if len(x.Lhs) == len(x.Rhs) {
					r = x.Rhs[i]
				}
				check(file, fun, l, r)
			}
		case *ast.IncDecStmt:
			check(file, fun, x.X, nil)
		}
		return true
	})
	for k := range pinned {
		if seen[k] != 1 {
			t.Errorf("pinned assignment %s appears %d times, want 1", k, seen[k])
		}
	}

	rt := reflect.TypeOf(Daemon{})
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		ts := f.Type.String()
		if strings.Contains(ts, "limitact.") || strings.Contains(ts, "panemenu.Config") {
			t.Errorf("Daemon.%s is typed %s; the daemon may hold neither the source nor the action", f.Name, ts)
		}
	}
	pm, ok := rt.FieldByName("paneMenu")
	if !ok || pm.Type.Kind() != reflect.Interface || pm.Type.NumMethod() != 1 || pm.Type.Method(0).Name != "Evaluate" {
		t.Errorf("Daemon.paneMenu must be an interface with Evaluate only, is %v", pm.Type)
	}
	if _, ok := rt.FieldByName("limitAct"); ok {
		t.Error("Daemon has a limitAct field again")
	}
}

// Nothing in the daemon can get behind the built source or the action by
// reflection, unsafe pointers or type assertions, and the daemon names only the
// constructors and the input types of the two packages (marvel#556 review r5:
// pointer, reflect and assertion routes). The source's own type is unexported, so
// there is nothing to assert to; this keeps it so.
func TestDaemonCannotReachBehindTheBuiltSourceOrAction(t *testing.T) {
	t.Parallel()
	p := parseDaemon(t)
	allowed := map[string]map[string]bool{
		"panemenu": {"Config": true, "New": true, "Samples": true, "Evaluator": true},
		"limitact": {"New": true, "Deps": true},
	}
	p.each(func(file string, n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			if path, banned := bannedImport(x); banned {
				t.Errorf("%s imports %s; the daemon package may not use reflection or unsafe pointers", file, path)
			}
		case *ast.TypeAssertExpr:
			if x.Type != nil {
				if ts := types.ExprString(x.Type); strings.Contains(ts, "panemenu.") || strings.Contains(ts, "limitact.") {
					t.Errorf("%s asserts to %s", file, ts)
				}
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if names, ok := allowed[id.Name]; ok && !names[x.Sel.Name] && (file != "limitaction.go" || id.Name+"."+x.Sel.Name != "limitact.Action") {
					t.Errorf("%s names %s.%s; the daemon may name only %v", file, id.Name, x.Sel.Name, keysOf(names))
				}
			}
		}
		return true
	})
}

// bannedImport reports whether an import is reflect or unsafe, whatever its
// alias (named, dot or blank).
func bannedImport(x *ast.ImportSpec) (string, bool) {
	path, _ := strconv.Unquote(x.Path.Value)
	return path, path == "reflect" || path == "unsafe"
}

// The import ban is what keeps a new non-test file from overwriting the keychain
// seams through reflect.ValueOf(d).Elem().Set(...) or an unsafe.Pointer cast, forms
// that name no counted identifier. Each banned import, in each alias form, is
// flagged, and an ordinary import is not.
func TestImportBanFlagsReflectAndUnsafeInEveryForm(t *testing.T) {
	t.Parallel()
	flagged := func(src string) []string {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, im := range f.Imports {
			if path, banned := bannedImport(im); banned {
				out = append(out, path)
			}
		}
		return out
	}
	for _, c := range []struct {
		name, src string
		want      []string
	}{
		{"reflect", "package daemon\nimport \"reflect\"\n", []string{"reflect"}},
		{"reflect aliased", "package daemon\nimport r \"reflect\"\n", []string{"reflect"}},
		{"reflect blank", "package daemon\nimport _ \"reflect\"\n", []string{"reflect"}},
		{"reflect dot", "package daemon\nimport . \"reflect\"\n", []string{"reflect"}},
		{"unsafe", "package daemon\nimport \"unsafe\"\n", []string{"unsafe"}},
		{"unsafe aliased", "package daemon\nimport u \"unsafe\"\n", []string{"unsafe"}},
		{"unsafe in a group", "package daemon\nimport (\n\t\"fmt\"\n\t\"unsafe\"\n)\n", []string{"unsafe"}},
		{"reflect raw string", "package daemon\nimport `reflect`\n", []string{"reflect"}},
		{"unsafe raw string", "package daemon\nimport `unsafe`\n", []string{"unsafe"}},
		{"unsafe aliased raw string", "package daemon\nimport u `unsafe`\n", []string{"unsafe"}},
		{"unsafe escaped", "package daemon\nimport \"uns\\x61fe\"\n", []string{"unsafe"}},
		{"unsafe aliased escaped", "package daemon\nimport u \"uns\\x61fe\"\n", []string{"unsafe"}},
		{"reflect escaped", "package daemon\nimport \"refl\\x65ct\"\n", []string{"reflect"}},
		{"reflect aliased escaped", "package daemon\nimport r \"refl\\x65ct\"\n", []string{"reflect"}},
		{"both", "package daemon\nimport (\n\t\"reflect\"\n\t\"unsafe\"\n)\n", []string{"reflect", "unsafe"}},
		{"neither", "package daemon\nimport (\n\t\"fmt\"\n\t\"go/types\"\n)\n", nil},
	} {
		got := flagged(c.src)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: flagged %v, want %v", c.name, got, c.want)
		}
	}
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The existing inject path is the other way to type a string into a pane, and a
// hook or a watcher could reach it with "3": by calling the handler, by feeding a
// request to the connection handlers over a pipe, or by dialing the daemon's own
// socket as a client. Every function on that road has an inventory of callers
// (marvel#556 review r5 and r6: routes N1c, W2, W3), and so does the helper the
// handler sends its keys through, sendInject. The handler is reached only
// from the dispatcher, the dispatcher only from the connection reader, the
// connection handlers only from the listener and the SSH server, and the client
// entry points from nothing in this package. None is used as a value.
func TestInjectPathHasOnlyItsInventoriedCallers(t *testing.T) {
	t.Parallel()
	want := map[string]map[string]int{
		// The handler is named once, in the method table filled by init
		// (methods.go), and the table is read by dispatchUntimed.
		"handleInjectAs": {"init": 1},
		// The helper that presses the inject's keys. Its body is pinned by the
		// key-press inventory; this pins who may call it, since it takes the
		// driver as a value and a second caller would type into a pane.
		"sendInject": {"*Daemon.handleInjectAs": 1},
		// dispatchAs times the call and hands it to dispatchUntimed, which looks the
		// method up in the table.
		"dispatchUntimed": {"*Daemon.dispatchAs": 1},
		"dispatchAs":      {"*Daemon.handleRWCAs": 1, "*Daemon.dispatch": 1},
		"dispatch":        {},
		"handleRWCAs":     {"*Daemon.handleConn": 1, "*Daemon.handleRWC": 1, "*SSHServer.handleConnection": 1},
		"handleRWC":       {},
		// The one terminal route into a pane besides the inventoried key
		// presses: an admin key's attach channel (director ruling 01M88CD904,
		// item 5). It is reached from the SSH connection handler, once, in the
		// marvel-attach branch; the next test pins that it checks the key's
		// scope and the gate before anything else.
		"handleAttach": {"*SSHServer.handleConnection": 1},
		"handleConn":   {"*Daemon.Start": 1},
		// The client lives in internal/daemonrpc, which carries its own inventory
		// of the same entry points and of every dial. Nothing in this package
		// calls them (the tests that talk to a daemon are _test files, which this
		// inventory does not parse).
		"SendRequest":     {},
		"SendRequestWith": {},
		"WatchEventsWith": {},
		// Two functions in other packages that type literal text plus Enter into a
		// pane: the max-age sender the controller holds, and a runtime instance's
		// Inject. The daemon package calls neither.
		"Notify": {},
		"Inject": {},
	}
	got := map[string]map[string]int{}
	for name := range want {
		got[name] = map[string]int{}
	}
	p := parseDaemon(t)
	called := map[ast.Node]bool{}
	// A write to the controller's Notify field installs the sender; it is not a
	// call and not a read. What the installed function can do is covered by the
	// key-press inventory. Exactly one write is allowed, pinned by file, function
	// and expression (teamCtrl.Notify = d.notifyHandoff in the daemon
	// constructor), not by the field's name: any other assignment installs a
	// second sender the inventory does not know.
	notifyWrites := 0
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			for i, l := range as.Lhs {
				sel, ok := l.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Notify" {
					continue
				}
				notifyWrites++
				if file != "daemon.go" || fun != "NewWithOptions" || types.ExprString(l) != "teamCtrl.Notify" ||
					len(as.Rhs) != len(as.Lhs) || types.ExprString(as.Rhs[i]) != "d.notifyHandoff" {
					t.Errorf("%s: %s writes %s = %s; the only allowed write is teamCtrl.Notify = d.notifyHandoff in daemon.go NewWithOptions", file, fun, types.ExprString(l), types.ExprString(as.Rhs[min(i, len(as.Rhs)-1)]))
				}
				called[sel] = true
				called[sel.Sel] = true
			}
		}
		return true
	})
	defer func() {
		if notifyWrites != 1 {
			t.Errorf("%d writes to a Notify field, want exactly the one pinned", notifyWrites)
		}
	}()
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		called[c.Fun] = true
		name := ""
		switch f := c.Fun.(type) {
		case *ast.SelectorExpr:
			name = f.Sel.Name
			called[f.Sel] = true
		case *ast.Ident:
			name = f.Name
		}
		if m, ok := got[name]; ok {
			m[fun]++
		}
		return true
	})
	p.each(func(file string, n ast.Node) bool {
		var name string
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if called[x] {
				return true
			}
			name = x.Sel.Name
		case *ast.Ident:
			if called[x] {
				return true
			}
			name = x.Name
		default:
			return true
		}
		if _, tracked := got[name]; tracked && !isDeclName(p, n) {
			t.Errorf("%s: %s used as a value", file, name)
		}
		return true
	})
	for name, w := range want {
		if !reflect.DeepEqual(got[name], w) {
			t.Errorf("callers of %s are %v, inventoried as %v", name, got[name], w)
		}
	}

	// handleInjectAs is named once, in the method table, so the road to it now
	// runs through the table's Handle field. Count that road the same way: every
	// use of methodTable by the function it sits in, and every use of a Handle
	// selector. A second reader of the table, or a second place that calls a
	// handler out of it, changes a count and fails here. The known readers are
	// init (which fills it), recordMethods, the dispatcher, deriveMethodSets and
	// FanOutMethods; the last two read the flags and never call a handler.
	// recordMethods reads each recorded handler once and stores a wrapper in its
	// place. The wrapper calls that handler only when the wrapper is called, so
	// the dispatcher stays the one road in.
	tableUses := map[string]int{}
	tableTotal, handleTotal := 0, 0
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "methodTable" {
			tableUses[fun]++
		}
		return true
	})
	p.each(func(file string, n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if x.Name == "methodTable" {
				tableTotal++
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "Handle" {
				handleTotal++
			}
		}
		return true
	})
	wantTable := map[string]int{"init": 1, "recordMethods": 2, "*Daemon.dispatchUntimed": 1, "deriveMethodSets": 1, "FanOutMethods": 1}
	if !reflect.DeepEqual(tableUses, wantTable) {
		t.Errorf("methodTable is used in %v, inventoried as %v", tableUses, wantTable)
	}
	// The declaration is the one use outside a function.
	if tableTotal != 7 {
		t.Errorf("methodTable is named %d times in the package, want 7 (its declaration and the uses above)", tableTotal)
	}
	if handleTotal != 3 {
		t.Errorf("a Handle selector appears %d times in the package, want 3 (the dispatcher's call, and recordMethods' read and write)", handleTotal)
	}
	handleCalls := 0
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Handle" {
				handleCalls++
				if fun != "*Daemon.dispatchUntimed" {
					t.Errorf("%s calls a table handler from %s; only the dispatcher may", file, fun)
				}
			}
		}
		return true
	})
	if handleCalls != 1 {
		t.Errorf("%d calls of a table handler, want 1", handleCalls)
	}
}

// isDeclName reports whether an identifier is the name of a function declaration
// itself, which is not a use.
func isDeclName(p pkgFiles, n ast.Node) bool {
	id, ok := n.(*ast.Ident)
	if !ok {
		return false
	}
	found := false
	p.each(func(file string, m ast.Node) bool {
		if fd, ok := m.(*ast.FuncDecl); ok && fd.Name == id {
			found = true
		}
		return !found
	})
	return found
}

// A connection into the daemon's own socket, or a pipe into its handlers, is a
// way to send it an inject request. The dials were the client's, and the client
// now lives in internal/daemonrpc, whose own copy of this inventory pins them
// there. This package has none: no dial, no net.Pipe, no Dialer type, and the
// process may not spawn commands or open HTTP or RPC connections.
func TestNoNewRouteIntoTheDaemonsOwnSocket(t *testing.T) {
	t.Parallel()
	wantDial := map[string]int{}
	gotDial := map[string]int{}
	p := parseDaemon(t)
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x := types.ExprString(sel.X)
		if x != "net" && x != "ssh" && x != "tls" {
			return true
		}
		if sel.Sel.Name == "Pipe" || sel.Sel.Name == "Dialer" || strings.HasPrefix(sel.Sel.Name, "Dial") {
			gotDial[x+"."+sel.Sel.Name+" in "+fun]++
		}
		return true
	})
	for k, n := range gotDial {
		if wantDial[k] != n {
			t.Errorf("%s: %d uses, inventoried as %d", k, n, wantDial[k])
		}
	}
	for k, n := range wantDial {
		if gotDial[k] != n {
			t.Errorf("inventoried %q: %d uses, now %d", k, n, gotDial[k])
		}
	}
	// The import ban lives in execImportViolations (limitwiring_exec_test.go),
	// with its three pinned exceptions: os/exec in reexec_handoff.go,
	// attach_exec.go and keychain_access.go.
	for _, v := range execImportViolations(p) {
		t.Error(v)
	}
}

// notifyHandoffUses lists every mention of notifyHandoff in the package other
// than its declaration and the one pinned install, teamCtrl.Notify =
// d.notifyHandoff in daemon.go NewWithOptions. notifyHandoff types a literal
// plus Enter into a pane after #560's preflight, so a caller that passes it
// "3" reaches a menu's option key through the sender the key-press inventory
// already counts once (the N1c class). A call, a method value or a bare name
// elsewhere is a new route and is listed.
func notifyHandoffUses(p pkgFiles) []string {
	allowed := map[ast.Node]bool{}
	p.eachFunc(func(file, fun string, n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || file != "daemon.go" || fun != "NewWithOptions" || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i := range as.Lhs {
			if types.ExprString(as.Lhs[i]) == "teamCtrl.Notify" && types.ExprString(as.Rhs[i]) == "d.notifyHandoff" {
				allowed[as.Rhs[i]] = true
			}
		}
		return true
	})
	var uses []string
	p.each(func(file string, n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name == "notifyHandoff" && !allowed[x] {
				uses = append(uses, file+": "+types.ExprString(x))
			}
		case *ast.Ident:
			if x.Name == "notifyHandoff" && !isDeclName(p, x) && !isSelectorName(p, x) {
				uses = append(uses, file+": "+x.Name)
			}
		}
		return true
	})
	return uses
}

// isSelectorName reports whether an identifier is the Sel of a selector
// expression, which notifyHandoffUses has already judged as a whole.
func isSelectorName(p pkgFiles, id *ast.Ident) bool {
	found := false
	p.each(func(file string, m ast.Node) bool {
		if s, ok := m.(*ast.SelectorExpr); ok && s.Sel == id {
			found = true
		}
		return !found
	})
	return found
}

func TestNotifyHandoffHasNoCallerBesideItsInstall(t *testing.T) {
	t.Parallel()
	for _, u := range notifyHandoffUses(parseDaemon(t)) {
		t.Errorf("notifyHandoff reached outside its pinned install: %s", u)
	}
}

// The guard fails on a new caller: a call, a method value, a bare name, and a
// second install in another function or file are each listed, and the pinned
// install alone is not.
func TestNotifyHandoffGuardCatchesANewCaller(t *testing.T) {
	t.Parallel()
	const pinned = "package daemon\nfunc NewWithOptions(d *Daemon) { teamCtrl.Notify = d.notifyHandoff }\n"
	tests := []struct {
		name  string
		files map[string]string
		want  int
	}{
		{"only the pinned install", map[string]string{"daemon.go": pinned}, 0},
		{"a call", map[string]string{"daemon.go": pinned, "watch.go": "package daemon\nfunc watch(d *Daemon) { _ = d.notifyHandoff(s, \"3\") }\n"}, 1},
		{"a method value", map[string]string{"daemon.go": pinned, "watch.go": "package daemon\nfunc watch(d *Daemon) { f := d.notifyHandoff; _ = f }\n"}, 1},
		{"a package-level var", map[string]string{"daemon.go": pinned, "watch.go": "package daemon\nvar send = (*Daemon).notifyHandoff\n"}, 1},
		{"a second install", map[string]string{"daemon.go": pinned + "func other(d *Daemon) { teamCtrl.Notify = d.notifyHandoff }\n"}, 1},
		{"the install moved to another file", map[string]string{"daemon.go": "package daemon\n", "watch.go": pinned}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := pkgFiles{fset: token.NewFileSet(), files: map[string]*ast.File{}}
			for name, src := range tc.files {
				f, err := parser.ParseFile(p.fset, name, src, 0)
				if err != nil {
					t.Fatal(err)
				}
				p.files[name] = f
			}
			if got := notifyHandoffUses(p); len(got) != tc.want {
				t.Errorf("uses = %v, want %d", got, tc.want)
			}
		})
	}
}

// The attach handler is the one route that gives a client a terminal in a pane.
// Its first statement is the refusal of any key that is not admin, and its
// second is the refusal while the gate is off: nothing is read from the
// client's payload, resolved or built before both (director ruling 01M88CD904,
// item 5).
func TestAttachHandlerChecksScopeThenGateBeforeAnythingElse(t *testing.T) {
	t.Parallel()
	p := parseDaemon(t)
	var body *ast.BlockStmt
	p.each(func(file string, n ast.Node) bool {
		if fd, ok := n.(*ast.FuncDecl); ok && enclosing(fd) == "*SSHServer.handleAttach" {
			body = fd.Body
			return false
		}
		return true
	})
	if body == nil || len(body.List) < 2 {
		t.Fatal("the attach handler (*SSHServer.handleAttach) is missing or has fewer than two statements")
	}
	for i, want := range []string{"c.scope != ScopeAdmin", "!s.attachEnabled()"} {
		ifs, ok := body.List[i].(*ast.IfStmt)
		if !ok || types.ExprString(ifs.Cond) != want {
			t.Errorf("statement %d of handleAttach is not `if %s`", i+1, want)
			continue
		}
		// A refusal must end the handler: the body's last statement is a return.
		if n := len(ifs.Body.List); n == 0 {
			t.Errorf("`if %s` in handleAttach has an empty body", want)
		} else if _, isRet := ifs.Body.List[n-1].(*ast.ReturnStmt); !isRet {
			t.Errorf("`if %s` in handleAttach does not end in a return", want)
		}
	}
}
