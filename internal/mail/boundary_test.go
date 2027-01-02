package mail

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// laterLink names the packages the design adds after this one that may be
// absent today. internal/watcher exists and is required.
var laterLink = map[string]bool{"./internal/turn": true}

// boundaryPackages are the packages the boundary covers.
var boundaryPackages = []string{"./internal/mail", "./internal/mail/mailtest", "./internal/turn", "./internal/watcher", "./internal/register"}

const (
	natsPrefix  = "github.com/nats-io/"
	adapterPath = "github.com/arcavenae/marvel/internal/mail/jetstream"
)

// repoRoot is the module root. go test runs a test in its package's directory,
// two levels below the root. The source path runtime.Caller reports is not a
// path on disk in a build with -trimpath.
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("cannot tell the working directory: %v", err)
	}
	return filepath.Join(wd, "..", "..")
}

// forbiddenDeps lists the dependencies of one package, by path relative to the
// module root, and returns each one that the watcher's boundary forbids: any
// NATS package, and the JetStream adapter (docs/design/marvel-watcher.md
// section 3). A package that does not load is an error, never an empty list.
func forbiddenDeps(t *testing.T, pkg string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", pkg)
	cmd.Dir = repoRoot(t)
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("go list -deps %s: %v\n%s", pkg, err, stderr)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatalf("go list -deps %s listed nothing, so the check would read nothing", pkg)
	}
	var bad []string
	for _, d := range deps {
		if strings.HasPrefix(d, natsPrefix) || d == adapterPath {
			bad = append(bad, d)
		}
	}
	return bad
}

// boundaryViolation is the assertion itself: it returns the complaint for a
// package that breaks the boundary, and "" for one that keeps it. The real
// check and its planted control both go through it, so a change to what it
// accepts changes both.
func boundaryViolation(t *testing.T, pkg string) string {
	t.Helper()
	if bad := forbiddenDeps(t, pkg); len(bad) != 0 {
		return fmt.Sprintf("%s depends on %v; only internal/mail/jetstream may import NATS", pkg, bad)
	}
	return ""
}

// Only internal/mail/jetstream may import NATS. The packages the watcher is
// built from must not, and must not reach the adapter either, so marvel keeps
// working with the broker adapter swapped for another queue.
func TestTheWatcherPackagesImportNoNATS(t *testing.T) {
	for _, pkg := range boundaryPackages {
		t.Run(pkg, func(t *testing.T) {
			dir := filepath.Join(repoRoot(t), filepath.FromSlash(strings.TrimPrefix(pkg, "./")))
			if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) && laterLink[pkg] {
				// internal/turn and internal/watcher are later links of the
				// watcher; the check covers each from the commit that adds it.
				t.Skipf("%s does not exist yet", pkg)
			}
			if v := boundaryViolation(t, pkg); v != "" {
				t.Error(v)
			}
		})
	}
}

// The control: a package that does import NATS must draw the same complaint
// from the same assertion, so a check that reads nothing cannot pass.
func TestThePlantedNATSImportDrawsTheBoundaryComplaint(t *testing.T) {
	v := boundaryViolation(t, "./internal/mail/testdata/plantednats")
	if !strings.Contains(v, natsPrefix) {
		t.Fatalf("the planted package imports NATS and the boundary assertion said %q", v)
	}
}

// Once internal/watcher exists the check on it is required, not skippable, and
// internal/register is covered too (docs/design/watcher-mail-age-first-slice.md
// test 8). The planted control above still goes through the same assertion.
func TestTheWatcherIsARequiredLinkAndTheRegisterIsCovered(t *testing.T) {
	if laterLink["./internal/watcher"] {
		t.Error("internal/watcher still counts as a later link: its boundary check may skip")
	}
	if !slices.Contains(boundaryPackages, "./internal/register") {
		t.Errorf("internal/register is not covered by the boundary: %v", boundaryPackages)
	}
}
