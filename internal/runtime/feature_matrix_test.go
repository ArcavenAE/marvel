package runtime

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// docs/feature-matrix.md carries two things that can rot: a table of which
// optional adapter interfaces each adapter implements, and file:line citations.
// The table is derived from the registry here and compared with the document,
// so a new adapter, or a changed capability, fails this test until the document
// is regenerated. The citations are checked only for existence (the file is
// there and is at least that long); whether a line still says what the matrix
// claims is a review question, and the document says so.
//
// Regenerate the table with the command in matrixRegenerate. It is a test flag
// and not an environment variable: the package's TestMain runs homeguard.Run,
// which clears every MARVEL_* variable before a test reads it, so a switch in the
// environment cannot reach this file. The flag is registered when the package
// initializes and parsed inside m.Run, after the guard has run, and the guard
// does not touch flags. The update test is not parallel, so its write finishes
// before the parallel tests that read the same document resume.

// matrixRegenerate is the one command that regenerates the table. The failure
// text and both documents that name it are checked against this string.
const matrixRegenerate = "go test ./internal/runtime -run TestFeatureMatrix -args -update-matrix"

var updateMatrix = flag.Bool("update-matrix", false, "rewrite the adapter capability table in docs/feature-matrix.md when it differs from the registry")

const (
	matrixDoc          = "../../docs/feature-matrix.md"
	matrixChecklistDoc = "../../docs/adapter-kit-checklist.md"
	matrixBegin        = "<!-- adapter-capabilities:begin -->"
	matrixEnd          = "<!-- adapter-capabilities:end -->"
)

// matrixAdapters is the column order of the document. A registered adapter that
// is not listed here fails TestFeatureMatrixNamesEveryRegisteredAdapter.
var matrixAdapters = []string{"claude", "codex", "opencode", "forestage", "simulator", "generic", "goose", "freehand"}

type matrixCapability struct {
	name string
	has  func(Adapter) bool
}

func matrixCapabilities() []matrixCapability {
	return []matrixCapability{
		{"StreamCapable", func(a Adapter) bool { _, ok := a.(StreamCapable); return ok }},
		{"SessionIDAssigner", func(a Adapter) bool { _, ok := a.(SessionIDAssigner); return ok }},
		{"SessionHomeAssigner", func(a Adapter) bool { _, ok := a.(SessionHomeAssigner); return ok }},
		{"StatuslineFeeder", func(a Adapter) bool { _, ok := a.(StatuslineFeeder); return ok }},
		{"ComposerCapable", func(a Adapter) bool { _, ok := a.(ComposerCapable); return ok }},
		{"ForegroundRule", func(a Adapter) bool { _, ok := a.(ForegroundRule); return ok }},
		{"SandboxRecommender", func(a Adapter) bool { _, ok := a.(SandboxRecommender); return ok }},
	}
}

func capabilityTable(t *testing.T) string {
	t.Helper()
	reg := NewRegistry()
	var b strings.Builder
	b.WriteString("| Capability | " + strings.Join(matrixAdapters, " | ") + " |\n")
	b.WriteString("|---|" + strings.Repeat("---|", len(matrixAdapters)) + "\n")
	for _, c := range matrixCapabilities() {
		cells := make([]string, 0, len(matrixAdapters))
		for _, name := range matrixAdapters {
			a := reg.Resolve(name)
			if a.Name() != name {
				t.Fatalf("adapter %q resolves to %q", name, a.Name())
			}
			if c.has(a) {
				cells = append(cells, "yes")
			} else {
				cells = append(cells, "no")
			}
		}
		fmt.Fprintf(&b, "| %s | %s |\n", c.name, strings.Join(cells, " | "))
	}
	return b.String()
}

func readMatrixDoc(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(matrixDoc)
	if err != nil {
		t.Fatalf("read %s: %v", matrixDoc, err)
	}
	return string(raw)
}

func TestFeatureMatrixNamesEveryRegisteredAdapter(t *testing.T) {
	t.Parallel()
	reg := NewRegistry()
	listed := map[string]bool{}
	for _, n := range matrixAdapters {
		listed[n] = true
	}
	for name := range reg.adapters {
		if !listed[name] {
			t.Errorf("adapter %q is registered but has no column in docs/feature-matrix.md (add it to matrixAdapters and the document)", name)
		}
	}
	for _, n := range matrixAdapters {
		if _, ok := reg.adapters[n]; !ok {
			t.Errorf("matrixAdapters names %q, which is not registered", n)
		}
	}
}

// matrixRewrite returns doc with the block between the markers replaced by want.
// It changes nothing else, and reports a document that lacks the markers.
func matrixRewrite(doc, want string) (string, error) {
	i, j := strings.Index(doc, matrixBegin), strings.Index(doc, matrixEnd)
	if i < 0 || j < i {
		return "", fmt.Errorf("%s lacks the %s ... %s block", matrixDoc, matrixBegin, matrixEnd)
	}
	return doc[:i+len(matrixBegin)+1] + want + doc[j:], nil
}

func TestFeatureMatrixAdapterTableMatchesTheCode(t *testing.T) {
	want := capabilityTable(t)
	doc := readMatrixDoc(t)
	updated, err := matrixRewrite(doc, want)
	if err != nil {
		t.Fatal(err)
	}
	if updated == doc {
		return
	}
	if *updateMatrix {
		if err := os.WriteFile(matrixDoc, []byte(updated), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	i, j := strings.Index(doc, matrixBegin), strings.Index(doc, matrixEnd)
	got := doc[i+len(matrixBegin)+1 : j]
	t.Errorf("the adapter capability table in docs/feature-matrix.md is out of date.\nwant:\n%s\ngot:\n%s\nregenerate: %s", want, got, matrixRegenerate)
}

func TestMatrixRewriteReplacesOnlyTheBlock(t *testing.T) {
	t.Parallel()
	doc := "head\n" + matrixBegin + "\nold row\n" + matrixEnd + "\ntail\n"
	got, err := matrixRewrite(doc, "new row\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "head\n" + matrixBegin + "\nnew row\n" + matrixEnd + "\ntail\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if same, _ := matrixRewrite(doc, "old row\n"); same != doc {
		t.Errorf("an equal table changed the document: %q", same)
	}
	if _, err := matrixRewrite("no markers here", "x"); err == nil {
		t.Error("a document without the markers was accepted")
	}
}

// The switch is a flag the guard cannot clear, and every place that tells a
// reader how to regenerate names it, and none still names the old variable.
func TestMatrixRegenerateCommandIsTheSameEverywhere(t *testing.T) {
	t.Parallel()
	if flag.Lookup("update-matrix") == nil {
		t.Fatal("the update-matrix flag is not registered")
	}
	for _, path := range []string{matrixDoc, matrixChecklistDoc} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		doc := string(raw)
		if !strings.Contains(doc, matrixRegenerate) {
			t.Errorf("%s does not name the regenerate command %q", path, matrixRegenerate)
		}
		if strings.Contains(doc, "MARVEL_UPDATE_MATRIX") {
			t.Errorf("%s still names MARVEL_UPDATE_MATRIX, which the home guard clears", path)
		}
	}
}

var matrixCite = regexp.MustCompile("`((?:internal|cmd|docs|_kos)/[A-Za-z0-9_./-]+\\.(?:go|md|yaml)):([0-9]+)(?:-([0-9]+))?`")

// Every file:line citation points at a file that exists and is long enough.
func TestFeatureMatrixCitationsExist(t *testing.T) {
	t.Parallel()
	doc := readMatrixDoc(t)
	cites := matrixCite.FindAllStringSubmatch(doc, -1)
	if len(cites) == 0 {
		t.Fatal("the document carries no citations")
	}
	root := filepath.Join("..", "..")
	for _, m := range cites {
		path, first, last := m[1], m[2], m[3]
		lines := countLines(t, filepath.Join(root, path))
		if lines < 0 {
			t.Errorf("citation %s:%s names a file that does not exist", path, first)
			continue
		}
		hi, _ := strconv.Atoi(first)
		if last != "" {
			hi, _ = strconv.Atoi(last)
		}
		if hi > lines {
			t.Errorf("citation %s is past the end of the file (%d lines)", m[0], lines)
		}
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	return bytes.Count(raw, []byte("\n"))
}

// matrixRowCells returns the adapter cells of the document's table row whose
// first cell is label, keyed by adapter name in matrixAdapters order. The
// table is hand-written outside the generated block, so this reads it as text.
func matrixRowCells(t *testing.T, doc, label string) map[string]string {
	t.Helper()
	for _, line := range strings.Split(doc, "\n") {
		cells := strings.Split(strings.Trim(line, "| "), " | ")
		if len(cells) != len(matrixAdapters)+2 || strings.TrimSpace(cells[0]) != label {
			continue
		}
		out := map[string]string{}
		for i, name := range matrixAdapters {
			out[name] = strings.TrimSpace(cells[i+1])
		}
		return out
	}
	t.Fatalf("%s has no table row %q", matrixDoc, label)
	return nil
}

// matrixCellSaysNo reports whether a table cell reads "no", the value that says
// an adapter does not do the thing. "none" is a different word (the Needs
// column) and is not "no".
func matrixCellSaysNo(cell string) bool {
	return strings.EqualFold(strings.TrimSpace(cell), "no")
}

func TestMatrixCellSaysNoIgnoresCase(t *testing.T) {
	t.Parallel()
	for cell, want := range map[string]bool{
		"no": true, " no ": true, "No": true, "NO": true, "nO": true,
		"none": false, "None": false, "partial": false, "yes": false, "": false,
	} {
		if got := matrixCellSaysNo(cell); got != want {
			t.Errorf("matrixCellSaysNo(%q) = %v, want %v", cell, got, want)
		}
	}
}

// An adapter that maps a role's permissions to launch flags (PermissionMapper)
// must not read "no" in the row that says whether the flag is injected. codex
// maps plan, auto and workspaceNetwork and refuses the rest, so its cell is
// partial, and the Evidence bullet under the table says which modes.
// matrixLaunchFlagRowProblems checks the launch-flag row's cells against the
// adapters that map permissions: maps reports whether the named adapter does.
func matrixLaunchFlagRowProblems(label string, cells map[string]string, maps func(name string) bool) []string {
	var problems []string
	mappers := 0
	for _, name := range matrixAdapters {
		if maps(name) {
			mappers++
		}
		if maps(name) && matrixCellSaysNo(cells[name]) {
			problems = append(problems, fmt.Sprintf("adapter %q implements PermissionMapper, so the row %q cannot read %q for it (docs/feature-matrix.md)", name, label, cells[name]))
		}
	}
	if mappers == 0 {
		problems = append(problems, fmt.Sprintf("no adapter implements PermissionMapper, so the row %q was not checked", label))
	}
	return problems
}

func TestMatrixLaunchFlagRowCheckNeedsAMapper(t *testing.T) {
	t.Parallel()
	cells := map[string]string{"claude": "yes", "codex": "no"}
	problems := matrixLaunchFlagRowProblems("row", cells, func(string) bool { return false })
	if len(problems) != 1 || !strings.Contains(problems[0], "no adapter implements PermissionMapper") {
		t.Errorf("with no adapter implementing PermissionMapper the check must say the row was not checked, got %q", problems)
	}
}

func TestFeatureMatrixLaunchFlagRowAgreesWithPermissionMapper(t *testing.T) {
	t.Parallel()
	const label = "role `permissions` injected as a launch flag"
	cells := matrixRowCells(t, readMatrixDoc(t), label)
	reg := NewRegistry()
	maps := func(name string) bool { _, ok := reg.Resolve(name).(PermissionMapper); return ok }
	for _, p := range matrixLaunchFlagRowProblems(label, cells, maps) {
		t.Error(p)
	}
}
