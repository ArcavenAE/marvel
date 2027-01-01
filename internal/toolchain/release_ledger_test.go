package toolchain

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The release ledger gives every open bug one verdict before a tag ships, and
// CHANGELOG.md takes its section from it. These tests run
// scripts/check-release-ledger.sh against a scratch repository and a stub gh.

const (
	ledgerScript = "check-release-ledger.sh"
	ledgerTag    = "v0.1.0-rc.1"
)

type ledgerCase struct {
	// rows are the ledger's lines after its header; FIXED and SIDE stand for a
	// commit the tag reaches and one it does not.
	rows []string
	// changelog replaces the default changelog when set.
	changelog string
	// bugs and typeBugs are the open issue numbers under each label.
	bugs, typeBugs []int
	// gh replaces the stub's body when set.
	gh string
	// tag replaces ledgerTag when set.
	tag string
}

// goodLedger is a case every check accepts.
func goodLedger() ledgerCase {
	return ledgerCase{
		rows: []string{
			"92\tfixed\tFIXED\tthe commit closes it",
			"317\tholds\t-\ta run showed it",
			"371\trescoped\tFIXED\tnarrowed by that commit",
			"372\tknown gap\t-\tlisted in the release notes",
		},
		bugs:     []int{92, 317},
		typeBugs: []int{371, 372, 92},
	}
}

const goodChangelog = "# Changelog\n\n## v0.1.0-rc.1\n\n- #92 fixed\n- #317 holds\n- #371 rescoped\n- #372 known gap\n"

// runLedgerCheck builds a repository holding the ledger and changelog, tags it,
// and runs the script there. It returns the exit code and the output.
func runLedgerCheck(t *testing.T, c ledgerCase) (int, string) {
	t.Helper()
	repo, bin, home := t.TempDir(), t.TempDir(), t.TempDir()
	env := []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + home,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, body string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	git("checkout", "-q", "-b", "side")
	git("commit", "-q", "--allow-empty", "-m", "never merged")
	side := git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	git("commit", "-q", "--allow-empty", "-m", "fix")
	fixed := git("rev-parse", "--short=8", "HEAD")

	ledger := "# verdicts\nissue\tverdict\tsha\tevidence\n" + strings.Join(c.rows, "\n") + "\n"
	ledger = strings.NewReplacer("FIXED", fixed, "SIDE", side).Replace(ledger)
	write(filepath.Join(repo, "docs", "release", "v0.1.0-triage.tsv"), ledger, 0o644)
	changelog := c.changelog
	if changelog == "" {
		changelog = goodChangelog
	}
	write(filepath.Join(repo, "CHANGELOG.md"), changelog, 0o644)
	git("add", "-A")
	git("commit", "-q", "-m", "release files")
	git("tag", ledgerTag)

	list := func(ns []int) string {
		var b strings.Builder
		for _, n := range ns {
			fmt.Fprintf(&b, "echo %d\n", n)
		}
		return b.String()
	}
	body := c.gh
	if body == "" {
		body = `[[ "$1 $2" == "issue list" ]] || exit 3
case "$*" in
*"--label type.bug "*) ` + "\n" + list(c.typeBugs) + ` ;;
*"--label bug "*) ` + "\n" + list(c.bugs) + ` ;;
*) exit 3 ;;
esac`
	}
	write(filepath.Join(bin, "gh"), "#!/bin/bash\n"+body+"\n", 0o755)

	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", ledgerScript))
	if err != nil {
		t.Fatal(err)
	}
	tag := c.tag
	if tag == "" {
		tag = ledgerTag
	}
	cmd := exec.Command(script, tag)
	cmd.Dir, cmd.Env = repo, env
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	}
	return -1, err.Error()
}

// expectRefusal requires exit 1 and each of the named things in the output.
func expectRefusal(t *testing.T, c ledgerCase, want ...string) {
	t.Helper()
	code, out := runLedgerCheck(t, c)
	if code != 1 {
		t.Errorf("exit = %d, want 1\n%s", code, out)
		return
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output does not say %q:\n%s", w, out)
		}
	}
}

func TestReleaseLedgerAcceptsACompleteLedger(t *testing.T) {
	t.Parallel()
	if code, out := runLedgerCheck(t, goodLedger()); code != 0 {
		t.Errorf("exit = %d, want 0\n%s", code, out)
	}
}

// Check one: every open bug, under either label, has one row with a verdict.
func TestReleaseLedgerNeedsARowForEveryOpenBug(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(*ledgerCase)
		want []string
	}{
		"a bug with no row":      {func(c *ledgerCase) { c.bugs = append(c.bugs, 694) }, []string{"#694 has no row"}},
		"a type.bug with no row": {func(c *ledgerCase) { c.typeBugs = append(c.typeBugs, 695) }, []string{"#695 has no row"}},
		// 9 is inside 92, so a substring match would accept it.
		"a number inside another": {func(c *ledgerCase) { c.bugs = append(c.bugs, 9) }, []string{"#9 has no row"}},
		"a second row":            {func(c *ledgerCase) { c.rows = append(c.rows, "317\tfixed\tFIXED\tagain") }, []string{"#317 has 2 rows"}},
		"no verdict yet": {
			func(c *ledgerCase) { c.rows[1] = "317\tundecided\t-\ta person decides" },
			[]string{"#317", "a person must decide"},
		},
		"an unknown verdict": {func(c *ledgerCase) { c.rows[1] = "317\tfenced\t-\told word" }, []string{"#317", "fenced"}},
		"gh fails": {
			func(c *ledgerCase) { c.gh = `echo 'gh: HTTP 502' >&2; exit 1` },
			[]string{"could not read the open issues"},
		},
		"a full page": {
			func(c *ledgerCase) { c.gh = `for ((i = 1; i <= 1000; i++)); do echo "$i"; done` },
			[]string{"may be cut off"},
		},
		"an answer that is no number": {
			func(c *ledgerCase) { c.gh = `echo 'rate limited'` },
			[]string{"could not read the open issues"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := goodLedger()
			tc.edit(&c)
			expectRefusal(t, c, tc.want...)
		})
	}
}

// Check two: the tag has its own changelog section, naming every ledger issue.
func TestReleaseLedgerNeedsAChangelogSection(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		changelog string
		want      []string
	}{
		"no section": {"# Changelog\n\n- #92 #317 #371 #372\n", []string{"no section for " + ledgerTag}},
		// The final release's section must not stand for the candidate, nor
		// the candidate's for a later one.
		"another tag's section": {
			strings.Replace(goodChangelog, "## v0.1.0-rc.1", "## v0.1.0-rc.10", 1),
			[]string{"no section for " + ledgerTag},
		},
		"an issue only in another section": {
			strings.Replace(goodChangelog, "- #372 known gap\n", "\n## v0.0.1\n\n- #372\n", 1),
			[]string{"does not name #372"},
		},
		"an issue inside another number": {
			strings.Replace(goodChangelog, "#92 ", "#920 ", 1),
			[]string{"does not name #92"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := goodLedger()
			c.changelog = tc.changelog
			expectRefusal(t, c, tc.want...)
		})
	}
}

// Check three: every fixed row names a commit the tag reaches.
func TestReleaseLedgerNeedsFixedCommitsInTheTag(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		row  string
		want []string
	}{
		"a commit off the tag": {"92\tfixed\tSIDE\tnot merged", []string{"#92", "not reachable from " + ledgerTag}},
		"an unknown commit":    {"92\tfixed\tdeadbeef\ttypo", []string{"#92", "not reachable from " + ledgerTag}},
		"no commit":            {"92\tfixed\t-\ttrust me", []string{"#92", "names no commit"}},
		// A branch name is reachable today and moves tomorrow.
		"a ref name": {"92\tfixed\tmain\ta branch", []string{"#92", "names no commit"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := goodLedger()
			c.rows[0] = tc.row
			expectRefusal(t, c, tc.want...)
		})
	}
	t.Run("a tag that does not exist", func(t *testing.T) {
		t.Parallel()
		c := goodLedger()
		c.tag = "v0.1.0-rc.2"
		c.changelog = strings.Replace(goodChangelog, "rc.1", "rc.2", 1)
		expectRefusal(t, c, "not reachable from v0.1.0-rc.2")
	})
}

// release-verify.yml runs the check for a v* tag, with the history the
// reachability check needs, and keeps the scheduled tap check off tag pushes.
func TestReleaseVerifyRunsTheLedgerCheckOnATag(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", ".github", "workflows", "release-verify.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := ciJobs(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := jobs["release-ledger"]; !ok {
		t.Fatal("release-verify.yml has no release-ledger job")
	}
	var runs bool
	for _, s := range jobs["release-ledger"].Steps {
		runs = runs || strings.Contains(s.Run, "scripts/"+ledgerScript+` "$TAG"`)
	}
	if !runs {
		t.Errorf("the release-ledger job does not run scripts/%s \"$TAG\"", ledgerScript)
	}
	for _, want := range []string{"tags:\n      - \"v*\"", "fetch-depth: 0", "issues: read", "if: github.event_name != 'push'"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("release-verify.yml does not contain %q", want)
		}
	}
}
