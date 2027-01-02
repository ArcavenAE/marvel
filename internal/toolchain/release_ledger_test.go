package toolchain

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The release ledger gives every open bug one verdict before a tag ships, and
// CHANGELOG.md takes its section from it. These tests run
// scripts/check-release-ledger.sh against a scratch repository and a stub gh.

const (
	ledgerScript = "check-release-ledger.sh"
	ledgerTag    = "v0.1.0-rc.1"
)

type ledgerCase struct {
	// rows are the ledger's lines after its header. FIXED stands for a commit
	// the tag reaches, SIDE for one never merged, and LATER for one the
	// checkout's HEAD reaches and the tag does not.
	rows []string
	// changelog replaces the default changelog when set.
	changelog string
	// bugs and typeBugs are the open issue numbers under each label.
	bugs, typeBugs []int
	// closed are the issue numbers gh reports as closed.
	closed []int
	// labels are the repository's labels; nil means both bug labels exist.
	labels []string
	// gh replaces the stub's body when set.
	gh string
	// tag replaces ledgerTag when set; extraTag is a second tag on the same
	// commit.
	tag, extraTag string
	// after rewrites files in the working tree once the tag is made.
	after map[string]string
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

const goodChangelog = "# Changelog\n\n## v0.1.0-rc.1\n\n- #92 fixed\n- #317 holds\n- #371 rescoped\n- #372 known gap\n" +
	"\n### Known reading gaps\n\n- #953: a seat with no bus connection reads healthy\n- #813: rows read running while the daemon refuses verbs\n"

// runLedgerCheck builds a repository holding the ledger and changelog, tags it,
// moves the checkout on past the tag, and runs the script there. It returns the
// exit code and the output.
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
	commit := func(message string) string {
		git("commit", "-q", "--allow-empty", "-m", message)
		return git("rev-parse", "--short=8", "HEAD")
	}

	git("init", "-q", "-b", "main")
	commit("base")
	git("checkout", "-q", "-b", "side")
	side := commit("never merged")
	git("checkout", "-q", "main")
	fixed := commit("fix")
	git("checkout", "-q", "-b", "release")
	git("checkout", "-q", "main")
	later := commit("after the release branch")
	git("checkout", "-q", "release")

	ledger := "# verdicts\nissue\tverdict\tsha\tevidence\n" + strings.Join(c.rows, "\n") + "\n"
	ledger = strings.NewReplacer("FIXED", fixed, "SIDE", side, "LATER", later).Replace(ledger)
	write(filepath.Join(repo, "docs", "release", "v0.1.0-triage.tsv"), ledger, 0o644)
	changelog := c.changelog
	if changelog == "" {
		changelog = goodChangelog
	}
	write(filepath.Join(repo, "CHANGELOG.md"), changelog, 0o644)
	git("add", "-A")
	git("commit", "-q", "-m", "release files")
	git("tag", ledgerTag)
	if c.extraTag != "" {
		git("tag", c.extraTag)
	}
	git("merge", "-q", "--no-edit", "main")
	for path, body := range c.after {
		write(filepath.Join(repo, path), body, 0o644)
	}

	list := func(ns []int) string {
		var b strings.Builder
		for _, n := range ns {
			fmt.Fprintf(&b, "%d ", n)
		}
		return b.String()
	}
	// The stub answers as gh does: only open issues when asked, and no more
	// than --limit, which is 30 when not given.
	body := c.gh
	if body == "" {
		labels := c.labels
		if labels == nil {
			labels = []string{"bug", "type.bug"}
		}
		body = `if [[ "$1 $2" == "label list" ]]; then printf '%s\n' ` + strings.Join(labels, " ") + `; exit 0; fi
if [[ "$1 $2" == "issue view" && "$* " == *"--json state "* ]]; then
	case " ` + list(c.closed) + `" in *" $3 "*) echo CLOSED ;; *) echo OPEN ;; esac
	exit 0
fi
[[ "$1 $2" == "issue list" && "$* " == *"--state open "* ]] || exit 3
case "$* " in
*"--label type.bug "*) all="` + list(c.typeBugs) + `" ;;
*"--label bug "*) all="` + list(c.bugs) + `" ;;
*) exit 3 ;;
esac
limit=30
while (($#)); do [[ "$1" == --limit ]] && limit="$2"; shift; done
for n in $all; do ((limit-- > 0)) || break; echo "$n"; done`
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
		"no evidence":        {func(c *ledgerCase) { c.rows[1] = "317\tholds\t-\t-" }, []string{"#317", "no evidence"}},
		"a label that does not exist": {
			func(c *ledgerCase) { c.labels = []string{"bug"}; c.typeBugs = nil },
			[]string{"no label type.bug"},
		},
		// A repository with no open bug under either label is more likely a
		// wrong read than a finished one.
		"both lists empty": {
			func(c *ledgerCase) { c.bugs, c.typeBugs = nil, nil },
			[]string{"no open bugs under either label"},
		},
		"no evidence, CRLF": {func(c *ledgerCase) { c.rows[1] = "317\tholds\t-\t-\r" }, []string{"#317", "no evidence"}},
		"gh fails": {
			func(c *ledgerCase) { c.gh = `echo 'gh: HTTP 502' >&2; exit 1` },
			[]string{"could not read the open issues"},
		},
		// More bugs than one page holds, whatever page size is asked.
		"a full page": {
			func(c *ledgerCase) {
				for n := 2000; n < 3100; n++ {
					c.bugs = append(c.bugs, n)
				}
			},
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

// Check two: the tag has its own changelog section, naming every ledger issue
// with the ledger's verdict.
func TestReleaseLedgerNeedsAChangelogSection(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		changelog string
		want      []string
	}{
		"no section": {"# Changelog\n\n- #92 fixed\n", []string{"no section for " + ledgerTag}},
		// The final release's section must not stand for the candidate, nor
		// the candidate's for a later one.
		"another tag's section": {
			strings.Replace(goodChangelog, "## v0.1.0-rc.1", "## v0.1.0-rc.10", 1),
			[]string{"no section for " + ledgerTag},
		},
		"an issue only in another section": {
			strings.Replace(goodChangelog, "- #372 known gap\n", "\n## v0.0.1\n\n- #372 known gap\n", 1),
			[]string{"does not name #372 as known gap"},
		},
		"an issue inside another number": {
			strings.Replace(goodChangelog, "#92 ", "#920 ", 1),
			[]string{"does not name #92 as fixed"},
		},
		"another verdict than the ledger's": {
			strings.Replace(goodChangelog, "#317 holds", "#317 fixed", 1),
			[]string{"does not name #317 as holds"},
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

// Check three: every commit a row names is one the tag reaches, and a fixed
// row names one.
func TestReleaseLedgerNeedsFixedCommitsInTheTag(t *testing.T) {
	t.Parallel()
	unreached := []string{"#92", "not reachable from " + ledgerTag}
	for name, tc := range map[string]struct {
		row  string
		want []string
	}{
		"a commit off the tag":           {"92\tfixed\tSIDE\tnot merged", unreached},
		"a commit HEAD has and it lacks": {"92\tfixed\tLATER\ttoo late", unreached},
		"an unknown commit":              {"92\tfixed\tdeadbeef\ttypo", unreached},
		"off the tag on another verdict": {"92\trescoped\tSIDE\tnot merged", unreached},
		"no commit":                      {"92\tfixed\t-\ttrust me", []string{"#92", "names no commit"}},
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
		expectRefusal(t, c, "no tag v0.1.0-rc.2")
	})
	t.Run("the files are read from the tag", func(t *testing.T) {
		t.Parallel()
		c := goodLedger()
		c.after = map[string]string{"CHANGELOG.md": "# Changelog\n", "docs/release/v0.1.0-triage.tsv": ""}
		if code, out := runLedgerCheck(t, c); code != 0 {
			t.Errorf("exit = %d, want 0: an edit after the tag changed the answer\n%s", code, out)
		}
		c = goodLedger()
		c.changelog, c.after = "# Changelog\n", map[string]string{"CHANGELOG.md": goodChangelog}
		expectRefusal(t, c, "no section for "+ledgerTag)
	})
	t.Run("another version has its own ledger", func(t *testing.T) {
		t.Parallel()
		c := goodLedger()
		c.tag, c.extraTag = "v0.2.0", "v0.2.0"
		c.changelog = strings.Replace(goodChangelog, "v0.1.0-rc.1", "v0.2.0", 1)
		expectRefusal(t, c, "no ledger docs/release/v0.2.0-triage.tsv")
	})
}

// release-ledger.yml runs the check for a v* tag, with the history the
// reachability check needs. The assertions read the job's own keys, so a line
// elsewhere cannot satisfy them.
func TestReleaseLedgerWorkflowRunsTheCheckOnATag(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release-ledger.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On struct {
			Push struct {
				Tags []string `yaml:"tags"`
			} `yaml:"push"`
		} `yaml:"on"`
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	job, ok := wf.Jobs["release-ledger"]
	if !ok {
		t.Fatal("release-ledger.yml has no release-ledger job")
	}
	same := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", what, got, want)
		}
	}
	if !slices.Equal(wf.On.Push.Tags, []string{"v*"}) {
		t.Errorf("push tags = %q, want v*", wf.On.Push.Tags)
	}
	same("release-ledger if", job["if"], nil)
	same("release-ledger continue-on-error", job["continue-on-error"], nil)
	same("release-ledger permissions", job["permissions"], map[string]any{"contents": "read", "issues": "read"})

	var fullHistory, checks int
	steps, _ := job["steps"].([]any)
	for _, each := range steps {
		step, _ := each.(map[string]any)
		if uses, _ := step["uses"].(string); strings.HasPrefix(uses, "actions/checkout@") {
			if with, _ := step["with"].(map[string]any); with["fetch-depth"] == 0 {
				fullHistory++
			}
		}
		if run, _ := step["run"].(string); strings.Contains(run, ledgerScript) {
			checks++
			same("the check's run line", strings.TrimSpace(run), "scripts/"+ledgerScript+` "$TAG"`)
			same("the check's if", step["if"], nil)
			same("the check's continue-on-error", step["continue-on-error"], nil)
			same("the check's env", step["env"], map[string]any{
				"TAG":      "${{ inputs.tag || github.ref_name }}",
				"GH_TOKEN": "${{ github.token }}",
				"GH_REPO":  "${{ github.repository }}",
			})
		}
	}
	same("checkouts with full history", fullHistory, 1)
	same("steps that run the check", checks, 1)
}

// The tag's section names the known reading gaps, and each one it names is
// still open: a closed one would tell a reader of the release about a fault
// that is gone.
func TestReleaseLedgerNeedsOpenKnownReadingGaps(t *testing.T) {
	t.Parallel()
	const heading = "\n### Known reading gaps\n"
	without, _, _ := strings.Cut(goodChangelog, heading)
	for name, tc := range map[string]struct {
		changelog string
		closed    []int
		want      []string
	}{
		"no gaps heading": {changelog: without, want: []string{"no Known reading gaps"}},
		"a heading with nothing under it": {
			changelog: without + heading, want: []string{"no Known reading gaps"},
		},
		// Gaps listed in an older release's section do not count for this tag.
		"the gaps are in another section": {
			changelog: without + "\n## v0.0.1\n" + heading + "\n- #953\n", want: []string{"no Known reading gaps"},
		},
		"prose with no issue": {changelog: without + heading + "\n- TODO\n", want: []string{"no Known reading gaps"}},
		// A list line in another form is not skipped once a good one is there.
		"a star item": {
			changelog: goodChangelog + "* #953\n", want: []string{"does not start with \"- #N\""},
		},
		"an item with a prefix": {
			changelog: goodChangelog + "- marvel#953\n", want: []string{"does not start with \"- #N\""},
		},
		"a numbered item": {
			changelog: goodChangelog + "1. #953\n", want: []string{"does not start with \"- #N\""},
		},
		"a closed issue":        {closed: []int{813}, want: []string{"#813", "is not open"}},
		"the first one is open": {closed: []int{953}, want: []string{"#953", "is not open"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := goodLedger()
			c.changelog, c.closed = tc.changelog, tc.closed
			expectRefusal(t, c, tc.want...)
		})
	}
}

// A gap whose state cannot be read is not taken to be open.
func TestReleaseLedgerFailsWhenAGapCannotBeRead(t *testing.T) {
	t.Parallel()
	c := goodLedger()
	c.gh = `if [[ "$1 $2" == "label list" ]]; then printf '%s\n' bug type.bug; exit 0; fi
if [[ "$2" == view ]]; then echo 'gh: HTTP 502' >&2; exit 1; fi
case "$* " in *"--label bug "*) echo 92; echo 317 ;; *) echo 371; echo 372; echo 92 ;; esac`
	expectRefusal(t, c, "could not read the state of #953")
}

// A release with no gap to name says so in one line.
func TestReleaseLedgerAcceptsNoReadingGaps(t *testing.T) {
	t.Parallel()
	c := goodLedger()
	without, _, _ := strings.Cut(goodChangelog, "\n### Known reading gaps\n")
	c.changelog = without + "\n### Known reading gaps\n\nNone.\n"
	if code, out := runLedgerCheck(t, c); code != 0 {
		t.Errorf("exit = %d, want 0\n%s", code, out)
	}
}

// A HEALTH cell is read as more than it says, so the README says what it means.
func TestReadmeSaysHealthMeansLiveness(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "\n## Healthchecks\n")
	if !ok {
		t.Fatal("README.md has no Healthchecks section")
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	if !strings.Contains(section, "\nHEALTH means liveness.") {
		t.Error("the Healthchecks section of README.md does not say that HEALTH means liveness")
	}
}
