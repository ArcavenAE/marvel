package toolchain

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The Verify Homebrew Tap job reads the tap's own CI, which says nothing about
// the formula a release wrote: the tap's formula commits start no CI run. The
// job also checks the newest release's formula against the release. These
// tests run that step's own script against a fake gh and fixture files.

const formulaStep = "Check the tap formula against the newest release"

// fakeFormulaGh answers the three gh calls the step may make from fixture
// files named in the environment, and records each call.
const fakeFormulaGh = `#!/bin/bash
printf '%s\n' "$*" >> "$FAKE_GH_ARGS"
case "$1 $2" in
"release list")
  fields=""
  prev=""
  for a in "$@"; do
    [ "$prev" = "--json" ] && fields="$a"
    prev="$a"
  done
  filter='.'
  case "$*" in *--exclude-pre-releases*) filter='map(select(.isPrerelease | not))' ;; esac
  limit=""
  prev=""
  for a in "$@"; do
    [ "$prev" = "--limit" ] && limit="$a"
    prev="$a"
  done
  [ -n "$limit" ] && filter="$filter | .[0:$limit]"
  jq -c --arg f "$fields" "$filter | map(with_entries(select(.key as \$k | (\$f | split(\",\") | index(\$k)))))" "$FAKE_RELEASES"
  ;;
"release download") cat "$FAKE_SUMS_DIR/$3" ;;
"release view")
  # One release by tag, from the whole fixture: a tag is looked up directly, so
  # the list's --limit does not apply. A tag with no release fails, as gh does,
  # saying "release not found". A tag in FAKE_VIEW_ERR fails for another reason.
  if grep -qx -- "$3" "$FAKE_VIEW_ERR"; then echo "HTTP 502: Bad Gateway" >&2; exit 1; fi
  # A tag in FAKE_VIEW_ODD succeeds with exit 0 and prints FAKE_VIEW_BODY as is,
  # which may be nothing, blank, or not one release object.
  if grep -qx -- "$3" "$FAKE_VIEW_ODD"; then cat "$FAKE_VIEW_BODY"; exit 0; fi
  fields=""
  prev=""
  for a in "$@"; do
    [ "$prev" = "--json" ] && fields="$a"
    prev="$a"
  done
  out=$(jq -c --arg t "$3" --arg f "$fields" '[.[] | select(.tagName == $t)] | first // empty | with_entries(select(.key as $k | ($f | split(",") | index($k))))' "$FAKE_RELEASES")
  [ -n "$out" ] || { echo "release not found" >&2; exit 1; }
  # A notice on stderr beside valid JSON on stdout, as gh prints for an update.
  [ -s "$FAKE_VIEW_WARN" ] && echo "A new release of gh is available: 2.99.0" >&2
  echo "$out"
  ;;
"api repos/ArcavenAE/marvel/git/matching-refs/tags/v")
  # Every v* tag of the fixture, as the refs API lists them, with no limit.
  # FAKE_EXTRA_TAGS holds v* tags that have no release, one per line. When
  # FAKE_REFS_RAW names a file, its bytes are the whole response instead.
  if [ -n "$FAKE_REFS_RAW" ]; then cat "$FAKE_REFS_RAW"; exit 0; fi
  jq -c --rawfile x "$FAKE_EXTRA_TAGS" '([.[] | select(.tagName | startswith("v")) | .tagName] + ($x | split("\n") | map(select(. != "")))) | map({ref: ("refs/tags/" + .)})' "$FAKE_RELEASES"
  ;;
"api repos/arcavenae/homebrew-tap/contents/Formula/marvel.rb")
  grep -q '^FAKE_GH_FAIL' "$FAKE_FORMULA" && exit 1
  cat "$FAKE_FORMULA"
  ;;
"api repos/arcavenae/homebrew-tap/contents/Formula/marvel-rc.rb")
  grep -q '^FAKE_GH_FAIL' "$FAKE_FORMULA_RC" && exit 1
  cat "$FAKE_FORMULA_RC"
  ;;
*)
  echo "unexpected gh call: $*" >&2
  exit 1
  ;;
esac
`

// fakeMktemp makes a bare mktemp write into TMPDIR on every host: macOS's
// ignores TMPDIR when it has no template, so a leftover file would land outside
// the test's directory and no test could see it.
const fakeMktemp = `#!/bin/bash
[ $# -eq 0 ] && set -- "$TMPDIR/tmp.XXXXXXXX"
exec /usr/bin/mktemp "$@"
`

const (
	alphaTag   = "alpha-20261218-121156-5945457"
	alphaVer   = "0.1.0-alpha.20261218.121156.5945457"
	shaArm     = "7ff9301a86abee74f9b24064a1cd01792d22a8766352d8cba0b9291bce4b18e8"
	shaAmd     = "d50073baee605d3f9c34ce5dd0d2193066143fce20088a210a2141b06bd545e0"
	shaWrong   = "0000000000000000000000000000000000000000000000000000000000000000"
	otherAlpha = "alpha-20261218-101010-aaaaaaa"
)

func formulaText(version, tag, shaA, shaB string) string {
	return formulaTextTags(version, tag, tag, shaA, shaB)
}

// formulaTextTags lets the two urls name different tags.
func formulaTextTags(version, tagA, tagB, shaA, shaB string) string {
	return fmt.Sprintf(`class Marvel < Formula
  version "%s"
  if OS.mac? && Hardware::CPU.arm?
    url "https://github.com/ArcavenAE/marvel/releases/download/%s/marvel-darwin-arm64"
    sha256 "%s"
  elsif OS.mac?
    url "https://github.com/ArcavenAE/marvel/releases/download/%s/marvel-darwin-amd64"
    sha256 "%s"
  end
end
`, version, tagA, shaA, tagB, shaB)
}

func checksumsText() string {
	return shaArm + "  marvel-darwin-arm64\n" + shaAmd + "  marvel-darwin-amd64\n"
}

type formulaRun struct {
	out  string
	args []string
	err  error
	// left are the entries the run added to its TMPDIR and did not remove.
	left []string
}

// releaseJSON renders gh release list --json tagName,publishedAt,isDraft
// output, newest first, each published the given time ago.
func releaseJSON(rel ...[2]string) string {
	var parts []string
	for _, r := range rel {
		d, err := time.ParseDuration(r[1])
		if err != nil {
			panic(err)
		}
		parts = append(parts, fmt.Sprintf(`{"tagName":%q,"publishedAt":%q,"isDraft":false,"isPrerelease":%t}`, r[0], time.Now().Add(-d).UTC().Format(time.RFC3339), strings.HasPrefix(r[0], "alpha-")))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func runFormulaCheck(t *testing.T, releases, formula, checksums string) formulaRun {
	t.Helper()
	return runFormulaCheckSums(t, releases, formula, map[string]string{alphaTag: checksums})
}

// runFormulaCheckSums runs the step with checksums.txt text per release tag; a
// tag with no entry has no release to download from.
func runFormulaCheckSums(t *testing.T, releases, formula string, sums map[string]string) formulaRun {
	t.Helper()
	return runFormulaCheckRC(t, releases, formula, formula, sums)
}

// runFormulaCheckRC also gives the formula the tap holds for the v* channel,
// Formula/marvel-rc.rb; the other runners serve the same text for both.
func runFormulaCheckRC(t *testing.T, releases, formula, formulaRC string, sums map[string]string) formulaRun {
	t.Helper()
	return runFormulaCheckTags(t, releases, formula, formulaRC, sums, "")
}

// fakeOpts shapes the fake gh beyond the release fixture: extraTags are v* tags
// the refs API lists with no release behind them (one per line); viewErr are
// tags whose release view fails with an error other than "release not found";
// when rawRefs is set, its text is the whole refs response, an empty string
// included.
type fakeOpts struct {
	extraTags string
	viewErr   string
	rawRefs   *string
	// viewWarn makes every successful release view print a notice on stderr.
	viewWarn bool
	// viewOdd are tags whose release view exits 0 and prints viewBody as is.
	viewOdd  string
	viewBody string
}

// runFormulaCheckTags also lists extraTags, one v* tag per line, in the refs
// API with no release behind them.
func runFormulaCheckTags(t *testing.T, releases, formula, formulaRC string, sums map[string]string, extraTags string) formulaRun {
	t.Helper()
	return runFormulaCheckOpts(t, releases, formula, formulaRC, sums, fakeOpts{extraTags: extraTags})
}

func runFormulaCheckOpts(t *testing.T, releases, formula, formulaRC string, sums map[string]string, o fakeOpts) formulaRun {
	t.Helper()
	extraTags := o.extraTags
	jobs, err := ciJobs(filepath.Join("..", "..", ".github", "workflows", "release-verify.yml"))
	if err != nil {
		t.Fatal(err)
	}
	job, ok := jobs["verify-tap"]
	if !ok {
		t.Fatal("release-verify.yml has no verify-tap job")
	}
	var script string
	stepEnv := map[string]string{}
	for _, s := range job.Steps {
		if s.Name == formulaStep {
			script = s.Run
			stepEnv = s.Env
		}
	}
	if script == "" {
		t.Fatalf("verify-tap has no %q step with a run script, so nothing compares the tap's formula with the release", formulaStep)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(bin, "gh"):         fakeFormulaGh,
		filepath.Join(bin, "mktemp"):     fakeMktemp,
		filepath.Join(root, "step.sh"):   script,
		filepath.Join(root, "releases"):  releases,
		filepath.Join(root, "formula"):   formula,
		filepath.Join(root, "formularc"): formulaRC,
		filepath.Join(root, "extratags"): extraTags,
		filepath.Join(root, "viewerr"):   o.viewErr,
		filepath.Join(root, "viewwarn"):  map[bool]string{true: "warn\n", false: ""}[o.viewWarn],
		filepath.Join(root, "viewodd"):   o.viewOdd,
		filepath.Join(root, "viewbody"):  o.viewBody,
	}
	rawEnv := ""
	if o.rawRefs != nil {
		files[filepath.Join(root, "rawrefs")] = *o.rawRefs
		rawEnv = filepath.Join(root, "rawrefs")
	}
	for p, c := range files {
		if err := os.WriteFile(p, []byte(c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sumsDir := filepath.Join(root, "sums")
	if err := os.MkdirAll(sumsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for tag, text := range sums {
		if err := os.WriteFile(filepath.Join(sumsDir, tag), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	argsPath := filepath.Join(root, "gh-args")
	cmd := exec.Command("/bin/bash", "--noprofile", "--norc", "-eo", "pipefail", filepath.Join(root, "step.sh"))
	cmd.Env = []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"HOME=" + root,
		"LANG=C",
		"GH_TOKEN=scratch",
		"FAKE_GH_ARGS=" + argsPath,
		"FAKE_RELEASES=" + filepath.Join(root, "releases"),
		"FAKE_FORMULA=" + filepath.Join(root, "formula"),
		"FAKE_FORMULA_RC=" + filepath.Join(root, "formularc"),
		"FAKE_EXTRA_TAGS=" + filepath.Join(root, "extratags"),
		"FAKE_VIEW_ERR=" + filepath.Join(root, "viewerr"),
		"FAKE_VIEW_WARN=" + filepath.Join(root, "viewwarn"),
		"FAKE_VIEW_ODD=" + filepath.Join(root, "viewodd"),
		"FAKE_VIEW_BODY=" + filepath.Join(root, "viewbody"),
		"TMPDIR=" + root,
		"FAKE_REFS_RAW=" + rawEnv,
		"FAKE_SUMS_DIR=" + sumsDir,
	}
	// The step's own literal env values reach the script, as they do in CI;
	// an expression such as ${{ github.token }} has no value here.
	for k, v := range stepEnv {
		if !strings.Contains(v, "${{") {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	before := map[string]bool{"gh-args": true}
	if ents, err := os.ReadDir(root); err == nil {
		for _, e := range ents {
			before[e.Name()] = true
		}
	}
	b, runErr := cmd.CombinedOutput()
	var left []string
	if ents, err := os.ReadDir(root); err == nil {
		for _, e := range ents {
			if !before[e.Name()] {
				left = append(left, e.Name())
			}
		}
	}
	var args []string
	if raw, err := os.ReadFile(argsPath); err == nil {
		args = strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	return formulaRun{out: string(b), args: args, err: runErr, left: left}
}

// requireMatchPasses is the control each test runs first: a formula that
// matches its release must not fail the step.
func requireMatchPasses(t *testing.T) {
	t.Helper()
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaAmd), checksumsText())
	if r.err != nil {
		t.Fatalf("a formula that matches its release failed the step: %v\n%s", r.err, r.out)
	}
}

// hasErrorLine reports whether out has an ::error:: line that holds every word.
func hasErrorLine(out string, words ...string) bool {
	for _, l := range strings.Split(out, "\n") {
		if !strings.Contains(l, "::error::") {
			continue
		}
		ok := true
		for _, w := range words {
			if !strings.Contains(l, w) {
				ok = false
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func TestVerifyFormulaFailsOnAWrongVersion(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText("0.1.0-alpha.20260101.000000.0000000", alphaTag, shaArm, shaAmd), checksumsText())
	if r.err == nil {
		t.Errorf("the formula's version names another release and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "version", "0.1.0-alpha.20260101.000000.0000000") {
		t.Errorf("the step failed without an ::error:: line naming the version it found:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsOnAWrongSha(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaWrong), checksumsText())
	if r.err == nil {
		t.Errorf("a formula sha256 differs from checksums.txt and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "sha256", "marvel-darwin-amd64") {
		t.Errorf("the step failed without an ::error:: line naming sha256 and the asset whose sha256 differs:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsOnAUrlForAnotherTag(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	// Only the second url names the other tag, so a step that reads the first
	// url alone passes this fixture and fails the test.
	r := runFormulaCheckSums(t, releaseJSON([2]string{alphaTag, "3h"}), formulaTextTags(alphaVer, alphaTag, otherAlpha, shaArm, shaAmd),
		map[string]string{alphaTag: checksumsText(), otherAlpha: checksumsText()})
	if r.err == nil {
		t.Errorf("the formula's second url names another release's tag and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "url", otherAlpha) {
		t.Errorf("the step failed without an ::error:: line naming the url and its tag %s:\n%s", otherAlpha, r.out)
	}
}

func TestVerifyFormulaPassesWhenNoReleaseIsOldEnough(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	// The only release is 10 minutes old, so its tap sync may not have run.
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "10m"}), formulaText("0.0.0", "none", shaWrong, shaWrong), checksumsText())
	if r.err != nil {
		t.Errorf("no release is older than 35 minutes and the step failed: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "no release to check") {
		t.Errorf("the step did not say \"no release to check\":\n%s", r.out)
	}
	for _, a := range r.args {
		// The v channel lists its tags first, so the refs call is the one api
		// call allowed; the tap, a release and its files must stay unread.
		if strings.HasPrefix(a, "release download") || strings.HasPrefix(a, "release view") ||
			(strings.HasPrefix(a, "api ") && !strings.HasPrefix(a, "api repos/ArcavenAE/marvel/git/matching-refs/")) {
			t.Errorf("the step read %q although no release was old enough to check", a)
		}
	}
}

func TestVerifyFormulaChecksTheNewestReleaseOlderThan35Minutes(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	// The newest release is 5 minutes old and the formula does not match it
	// yet; the one before it is 3 hours old and matches. The older one is the
	// one checked, so the step passes and downloads that tag's checksums.
	r := runFormulaCheck(t, releaseJSON([2]string{otherAlpha, "5m"}, [2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaAmd), checksumsText())
	if r.err != nil {
		t.Errorf("a release newer than 35 minutes was checked, or the older match failed: %v\n%s", r.err, r.out)
	}
	var downloaded []string
	for _, a := range r.args {
		if strings.HasPrefix(a, "release download") {
			downloaded = append(downloaded, a)
		}
	}
	if len(downloaded) != 1 || !strings.Contains(downloaded[0], alphaTag) {
		t.Errorf("checksums were fetched with %q, want one download for %s", downloaded, alphaTag)
	}
}

func TestVerifyTapRunsOnAScheduleAndNotPerPush(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release-verify.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On map[string]any `yaml:"on"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	if _, ok := wf.On["workflow_run"]; ok {
		t.Error("release-verify.yml still triggers on workflow_run, which holds a runner for every push to main while the job waits")
	}
	if _, ok := wf.On["workflow_dispatch"]; !ok {
		t.Error("release-verify.yml has no workflow_dispatch trigger")
	}
	sched, ok := wf.On["schedule"].([]any)
	if !ok || len(sched) == 0 {
		t.Fatal("release-verify.yml has no schedule trigger")
	}
	cron := fmt.Sprint(sched[0])
	if !strings.Contains(cron, "*/2") {
		t.Errorf("the schedule %s does not run every 2 hours", cron)
	}
}

const (
	newerAlpha    = "alpha-20261218-170654-0f6649b"
	newerAlphaVer = "0.1.0-alpha.20261218.170654.0f6649b"
	shaNewArm     = "1111111111111111111111111111111111111111111111111111111111111111"
	shaNewAmd     = "2222222222222222222222222222222222222222222222222222222222222222"
	olderAlpha    = "alpha-20261218-040544-8654e55"
	olderAlphaVer = "0.1.0-alpha.20261218.040544.8654e55"
)

func newerSums() string {
	return shaNewArm + "  marvel-darwin-arm64\n" + shaNewAmd + "  marvel-darwin-amd64\n"
}

// The tap's sync takes the newest alpha, so on a repo that releases per push
// its formula usually names a release newer than the one 35 minutes old. That
// is not a failure: the checked release is a floor.
func TestVerifyFormulaPassesWhenTheTapIsAheadOfTheCheckedRelease(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheckSums(t,
		releaseJSON([2]string{newerAlpha, "10m"}, [2]string{alphaTag, "3h"}),
		formulaText(newerAlphaVer, newerAlpha, shaNewArm, shaNewAmd),
		map[string]string{alphaTag: checksumsText(), newerAlpha: newerSums()})
	if r.err != nil {
		t.Errorf("the formula names a newer release and matches it, and the step failed: %v\n%s", r.err, r.out)
	}
}

func TestVerifyFormulaFailsWhenTheTapIsBehind(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	// The formula is consistent with an older release, so it matches its own
	// release but the tap has not caught up to the checked one.
	r := runFormulaCheckSums(t,
		releaseJSON([2]string{alphaTag, "3h"}, [2]string{olderAlpha, "9h"}),
		formulaText(olderAlphaVer, olderAlpha, shaArm, shaAmd),
		map[string]string{alphaTag: checksumsText(), olderAlpha: checksumsText()})
	if r.err == nil {
		t.Errorf("the formula names a release older than the checked one and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "the tap is behind", olderAlpha) {
		t.Errorf("the step failed without an ::error:: line saying \"the tap is behind\" and naming %s:\n%s", olderAlpha, r.out)
	}
}

// Review 6415744735 and 6415790210 on marvel#1781.

const (
	rcTag = "v0.2.0"
	rcVer = "0.2.0"
)

// formulaNoSha has a second url that no sha256 line follows.
func formulaNoSha(version, tag, shaA string) string {
	return fmt.Sprintf(`class Marvel < Formula
  version "%s"
  if OS.mac? && Hardware::CPU.arm?
    url "https://github.com/ArcavenAE/marvel/releases/download/%s/marvel-darwin-arm64"
    sha256 "%s"
  elsif OS.mac?
    url "https://github.com/ArcavenAE/marvel/releases/download/%s/marvel-darwin-amd64"
  end
end
`, version, tag, shaA, tag)
}

func TestVerifyFormulaFailsOnAUrlWithNoSha256(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaNoSha(alphaVer, alphaTag, shaArm), checksumsText())
	if r.err == nil {
		t.Errorf("a url has no sha256 line after it, so that asset is never compared, and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "marvel-darwin-amd64", "sha256") {
		t.Errorf("the step failed without an ::error:: line naming the asset with no sha256:\n%s", r.out)
	}
}

// The first url has no sha256 line and the next url does: the first asset
// must not be dropped when the second url starts.
func TestVerifyFormulaFailsOnAUrlWithNoSha256BeforeAnotherUrl(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	f := fmt.Sprintf(`class Marvel < Formula
  version "%s"
  if OS.mac? && Hardware::CPU.arm?
    url "https://github.com/ArcavenAE/marvel/releases/download/%s/marvel-darwin-arm64"
  elsif OS.mac?
    url "https://github.com/ArcavenAE/marvel/releases/download/%s/marvel-darwin-amd64"
    sha256 "%s"
  end
end
`, alphaVer, alphaTag, alphaTag, shaAmd)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), f, checksumsText())
	if r.err == nil {
		t.Errorf("the first url has no sha256 line and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "marvel-darwin-arm64", "sha256") {
		t.Errorf("the step failed without an ::error:: line naming marvel-darwin-arm64:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsOnASha256NoCheck(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	f := strings.Replace(formulaText(alphaVer, alphaTag, shaArm, shaAmd), `sha256 "`+shaAmd+`"`, "sha256 :no_check", 1)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), f, checksumsText())
	if r.err == nil {
		t.Errorf("a sha256 is :no_check, so that asset is never compared, and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "marvel-darwin-amd64", "sha256") {
		t.Errorf("the step failed without an ::error:: line naming the asset whose sha256 is not a digest:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsOnAnEmptyShaWhenChecksumsHasNoEntry(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	// checksums.txt lacks the amd64 entry and the formula's sha256 there is
	// empty: two empty values must not read as equal.
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, ""), shaArm+"  marvel-darwin-arm64\n")
	if r.err == nil {
		t.Errorf("an empty sha256 met a missing checksums.txt entry and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "marvel-darwin-amd64", "sha256") {
		t.Errorf("the step failed without an ::error:: line naming the asset:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsWhenChecksumsHasNoEntryForAnAsset(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaAmd), shaArm+"  marvel-darwin-arm64\n")
	if r.err == nil {
		t.Errorf("checksums.txt has no entry for marvel-darwin-amd64 and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "checksums.txt", "marvel-darwin-amd64", "no entry") {
		t.Errorf("the step failed without an ::error:: line saying checksums.txt has no entry for marvel-darwin-amd64:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsWhenChecksumsIsEmpty(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaAmd), "")
	if r.err == nil {
		t.Errorf("checksums.txt is empty and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "checksums.txt", "no entry") {
		t.Errorf("the step failed without an ::error:: line saying checksums.txt has no entry:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsWhenChecksumsCannotBeFetched(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	// The sums map has no file for the tag, so the fake gh's download fails.
	r := runFormulaCheckSums(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaAmd), map[string]string{})
	if r.err == nil {
		t.Errorf("the checksums.txt download failed and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "checksums.txt", alphaTag) {
		t.Errorf("the step failed without an ::error:: line saying checksums.txt of %s could not be downloaded:\n%s", alphaTag, r.out)
	}
}

// The step checks the newest release of each channel, so the rc formula is
// read while alphas keep landing.
func TestVerifyFormulaChecksTheRcFormulaWhileAlphasLand(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rcGood := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	rcDrift := formulaText(rcVer, rcTag, shaNewArm, shaWrong)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "5h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	ok := runFormulaCheckRC(t, rel, formulaText(alphaVer, alphaTag, shaArm, shaAmd), rcGood, sums)
	if ok.err != nil {
		t.Fatalf("both channels match their releases and the step failed: %v\n%s", ok.err, ok.out)
	}
	bad := runFormulaCheckRC(t, rel, formulaText(alphaVer, alphaTag, shaArm, shaAmd), rcDrift, sums)
	if bad.err == nil {
		t.Errorf("the rc formula's sha256 differs from checksums.txt of %s while an alpha is newer, and the step passed\n%s", rcTag, bad.out)
	} else if !hasErrorLine(bad.out, "marvel-rc.rb", "sha256", "marvel-darwin-amd64") {
		t.Errorf("the step failed without an ::error:: line naming marvel-rc.rb and the asset:\n%s", bad.out)
	}
}

func TestVerifyFormulaMapsAVTagToTheRcFormulaAndItsVersion(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{rcTag, "5h"})
	sums := map[string]string{rcTag: newerSums()}
	ok := runFormulaCheckRC(t, rel, formulaText("9.9.9", "none", shaWrong, shaWrong), formulaText(rcVer, rcTag, shaNewArm, shaNewAmd), sums)
	if ok.err != nil {
		t.Fatalf("a v* release and a matching marvel-rc formula failed the step: %v\n%s", ok.err, ok.out)
	}
	bad := runFormulaCheckRC(t, rel, formulaText("9.9.9", "none", shaWrong, shaWrong), formulaText("0.1.9", rcTag, shaNewArm, shaNewAmd), sums)
	if bad.err == nil {
		t.Errorf("the rc formula's version is 0.1.9 for tag %s and the step passed\n%s", rcTag, bad.out)
	} else if !hasErrorLine(bad.out, "marvel-rc.rb", "version", "0.1.9") {
		t.Errorf("the step failed without an ::error:: line naming marvel-rc.rb and its version:\n%s", bad.out)
	}
}

// The release list is not filtered to final releases: alphas are
// pre-releases, and the step must still check them.
func TestVerifyFormulaDoesNotSkipPreReleases(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaWrong), checksumsText())
	if r.err == nil {
		t.Errorf("the only release is a pre-release with a wrong formula and the step passed, so the pre-release was skipped\n%s", r.out)
	}
	for _, a := range r.args {
		if strings.HasPrefix(a, "release list") && strings.Contains(a, "pre-release") {
			t.Errorf("the release list is filtered by pre-release status: %q", a)
		}
	}
}

func TestVerifyTapHasNoPullRequestTrigger(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release-verify.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On map[string]any `yaml:"on"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	for k := range wf.On {
		if k != "schedule" && k != "workflow_dispatch" {
			t.Errorf("release-verify.yml has a %q trigger; only schedule and workflow_dispatch are allowed", k)
		}
	}
}

// alphaVersionOf is the version the tap writes for an alpha tag.
func alphaVersionOf(tag string) string { return "0.1.0-" + strings.ReplaceAll(tag, "-", ".") }

// alphasThenRC lists n alphas, each an hour or more old and newer than the v*
// release, which is 80 hours old. The CI prune keeps 30 alphas, so past 30 a
// 30-entry window holds alphas only.
func alphasThenRC(n int) (string, string) {
	var rel [][2]string
	newest := ""
	for i := 0; i < n; i++ {
		tag := fmt.Sprintf("alpha-20261218-%06d-aaaaaaa", 100000-i)
		if i == 0 {
			newest = tag
		}
		rel = append(rel, [2]string{tag, fmt.Sprintf("%dm", 60+i)})
	}
	rel = append(rel, [2]string{rcTag, "80h"})
	return releaseJSON(rel...), newest
}

func TestVerifyFormulaChecksTheRcFormulaWhenMoreThan30AlphasFollowTheVTag(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel, newest := alphasThenRC(35)
	alphaFormula := formulaText(alphaVersionOf(newest), newest, shaArm, shaAmd)
	sums := map[string]string{newest: checksumsText(), rcTag: newerSums()}
	ok := runFormulaCheckRC(t, rel, alphaFormula, formulaText(rcVer, rcTag, shaNewArm, shaNewAmd), sums)
	if ok.err != nil {
		t.Fatalf("both channels match their releases, 35 alphas follow the v* release, and the step failed: %v\n%s", ok.err, ok.out)
	}
	bad := runFormulaCheckRC(t, rel, alphaFormula, formulaText(rcVer, rcTag, shaNewArm, shaWrong), sums)
	if bad.err == nil {
		t.Errorf("35 alphas follow the v* release, the rc formula's sha256 is wrong and the step passed, so the rc channel was not read\n%s", bad.out)
	} else if !hasErrorLine(bad.out, "marvel-rc.rb", "sha256", "marvel-darwin-amd64") {
		t.Errorf("the step failed without an ::error:: line naming marvel-rc.rb and the asset:\n%s", bad.out)
	}
}

func TestVerifyFormulaFailsWhenTheReleaseListHasNoAlphaOrVRelease(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	for name, rel := range map[string]string{
		"empty list":      "[]",
		"other tags only": releaseJSON([2]string{"nightly-20261218", "3h"}),
	} {
		r := runFormulaCheck(t, rel, formulaText(alphaVer, alphaTag, shaArm, shaAmd), checksumsText())
		if r.err == nil {
			t.Errorf("%s: the release list has no alpha-* or v* release, so nothing was checked, and the step passed\n%s", name, r.out)
		} else if !hasErrorLine(r.out, "no alpha-* or v* release") {
			t.Errorf("%s: the step failed without an ::error:: line saying the list has no alpha-* or v* release:\n%s", name, r.out)
		}
	}
}

func TestVerifyFormulaFailsWhenAFormulaNamesTheOtherChannelsTag(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	// The rc formula names an alpha published after the newest v* release,
	// with that alpha's own version, urls and sums.
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "5h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	rc := runFormulaCheckRC(t, rel, formulaText(alphaVer, alphaTag, shaArm, shaAmd), formulaText(alphaVer, alphaTag, shaArm, shaAmd), sums)
	if rc.err == nil {
		t.Errorf("Formula/marvel-rc.rb names the alpha %s and the step passed\n%s", alphaTag, rc.out)
	} else if !hasErrorLine(rc.out, "marvel-rc.rb", alphaTag, "does not start with") {
		t.Errorf("the step failed without an ::error:: line saying marvel-rc.rb names %s, which does not start with the channel's prefix:\n%s", alphaTag, rc.out)
	}
	// The alpha formula names the v* release, which is newer than the alpha
	// checked.
	rel = releaseJSON([2]string{rcTag, "1h"}, [2]string{alphaTag, "5h"})
	al := runFormulaCheckRC(t, rel, formulaText(rcVer, rcTag, shaNewArm, shaNewAmd), formulaText(rcVer, rcTag, shaNewArm, shaNewAmd), sums)
	if al.err == nil {
		t.Errorf("Formula/marvel.rb names the v* release %s and the step passed\n%s", rcTag, al.out)
	} else if !hasErrorLine(al.out, "marvel.rb", rcTag, "does not start with") {
		t.Errorf("the step failed without an ::error:: line saying marvel.rb names %s, which does not start with the channel's prefix:\n%s", rcTag, al.out)
	}
}

// The next three pin guards that the step's other cases only reach through a
// later check. Each passes at the step's present head by design.
func TestVerifyFormulaFailsWhenTheReleaseListCannotBeParsedForAChannel(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := `[{"tagName":"` + alphaTag + `","publishedAt":"not a date","isDraft":false,"isPrerelease":true}]`
	r := runFormulaCheck(t, rel, formulaText(alphaVer, alphaTag, shaArm, shaAmd), checksumsText())
	if r.err == nil {
		t.Errorf("a release has no readable publish time and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "could not read the release list") {
		t.Errorf("the step failed without an ::error:: line saying the release list could not be read:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsWhenTheTapFormulaCannotBeRead(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), "FAKE_GH_FAIL\n", checksumsText())
	if r.err == nil {
		t.Errorf("the tap read failed and the step passed\n%s", r.out)
	} else if !hasErrorLine(r.out, "could not read Formula/marvel.rb") {
		t.Errorf("the step failed without an ::error:: line saying Formula/marvel.rb could not be read:\n%s", r.out)
	}
}

func TestVerifyFormulaFailsOnATagWithNeitherPrefix(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	odd := "nightly-20261218"
	rel := releaseJSON([2]string{odd, "1h"}, [2]string{alphaTag, "5h"})
	r := runFormulaCheck(t, rel, formulaText("9.9.9", odd, shaArm, shaAmd), checksumsText())
	if r.err == nil {
		t.Errorf("Formula/marvel.rb names %s, which is neither alpha-* nor v*, and the step passed\n%s", odd, r.out)
	} else if !hasErrorLine(r.out, "marvel.rb", odd, "does not start with") {
		t.Errorf("the step failed without an ::error:: line naming marvel.rb and %s and saying it does not start with its channel's prefix; this case pins that prefix check, since no other branch of the step is reached by such a tag:\n%s", odd, r.out)
	}
}

func TestVerifyTapHeaderNamesBothChannels(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release-verify.yml"))
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Join(strings.SplitN(string(b), "\n", 9)[:8], "\n")
	if !strings.Contains(head, "each channel") {
		t.Errorf("the header does not say the formula check covers each channel (alpha and v*):\n%s", head)
	}
}

// A list cut at gh's --limit can hide a whole channel. With more alphas newer
// than the newest v* release than the limit holds, the v* channel has nothing
// in the list, and "no release to check" would read as a pass. The step must
// say it could not tell.

// alphaChannelFor lists n alphas then the v* release, as alphasThenRC does, and
// returns the alpha channel's formula and the checksums that match the newest
// alpha.
func alphaChannelFor(n int) (rel, alphaFormula string, sums map[string]string) {
	rel, newest := alphasThenRC(n)
	alphaFormula = formulaText(alphaVersionOf(newest), newest, shaArm, shaAmd)
	sums = map[string]string{newest: checksumsText(), rcTag: newerSums()}
	return rel, alphaFormula, sums
}

// The v channel finds its release by tag, never from the newest 100: a list
// cut at the limit cannot hide it. ArcavenAE/marvel has 1176 releases, so the
// 100 newest are alphas, and the v* release sits far behind the cut.
func TestVerifyFormulaChecksAVTagBehindTheCut(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel, alphaFormula, sums := alphaChannelFor(1176)
	ok := runFormulaCheckRC(t, rel, alphaFormula, formulaText(rcVer, rcTag, shaNewArm, shaNewAmd), sums)
	if ok.err != nil {
		t.Fatalf("both channels match, 1176 alphas are newer than the v* release and the list holds 100, and the step failed: %v\n%s", ok.err, ok.out)
	}
	bad := runFormulaCheckRC(t, rel, alphaFormula, formulaText(rcVer, rcTag, shaNewArm, shaWrong), sums)
	if bad.err == nil {
		t.Fatalf("the v* release is behind the cut, its formula's sha256 is wrong and the step passed, so the channel was not read\n%s", bad.out)
	}
	if !hasErrorLine(bad.out, "marvel-rc.rb", "sha256", "marvel-darwin-amd64") {
		t.Errorf("the step failed without an ::error:: line naming marvel-rc.rb and the asset whose sha256 differs:\n%s", bad.out)
	}
}

// With 1176 releases and no v* tag among them, the v channel has nothing to
// check. It skips and says so, and the step passes: the scheduled run must not
// go red every two hours for a channel that has never had a release.
func TestVerifyFormulaSkipsTheVChannelWhenNoVTagExistsAmongManyReleases(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel, newest := alphasThenRC(1176)
	rel = strings.ReplaceAll(rel, `"tagName":"`+rcTag+`"`, `"tagName":"nightly-1"`)
	alphaFormula := formulaText(alphaVersionOf(newest), newest, shaArm, shaAmd)
	r := runFormulaCheckRC(t, rel, alphaFormula, formulaText("9.9.9", "none", shaWrong, shaWrong), map[string]string{newest: checksumsText()})
	if r.err != nil {
		t.Fatalf("1176 releases hold no v* tag and the step failed: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "no release to check for v") {
		t.Errorf("the step passed without a line saying the v channel has no release to check:\n%s", r.out)
	}
}

// The newest v* tag is the highest version, not the latest published: v0.1.10
// was published before v0.1.9 here, and the tap's formula names v0.1.10.
func TestVerifyFormulaPicksTheNewestVTagByVersion(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{"v0.1.9", "70h"}, [2]string{"v0.1.10", "80h"})
	sums := map[string]string{alphaTag: checksumsText(), "v0.1.10": newerSums(), "v0.1.9": checksumsText()}
	ok := runFormulaCheckRC(t, rel, formulaText(alphaVer, alphaTag, shaArm, shaAmd), formulaText("0.1.10", "v0.1.10", shaNewArm, shaNewAmd), sums)
	if ok.err != nil {
		t.Fatalf("the formula names v0.1.10, the highest v* version, and the step failed: %v\n%s", ok.err, ok.out)
	}
	bad := runFormulaCheckRC(t, rel, formulaText(alphaVer, alphaTag, shaArm, shaAmd), formulaText("0.1.10", "v0.1.10", shaNewArm, shaWrong), sums)
	if bad.err == nil {
		t.Errorf("v0.1.10 is the highest version, its formula's sha256 is wrong and the step passed\n%s", bad.out)
	}
}

// A v* tag whose release view fails for a reason other than "release not found"
// fails the step: an unreadable release is never read as none. v9.9.9 is the
// newest tag by version and its view fails with a 502; v0.2.0 below it is fine,
// so a step that skipped the unreadable tag and went on would pass.
func TestVerifyFormulaFailsWhenAVTagHasNoReadableRelease(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "80h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	rcFormula := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	ok := runFormulaCheckTags(t, rel, alphaFormula, rcFormula, sums, "")
	if ok.err != nil {
		t.Fatalf("control: the v* release and its formula match and the step failed: %v\n%s", ok.err, ok.out)
	}
	bad := runFormulaCheckOpts(t, rel, alphaFormula, rcFormula, sums, fakeOpts{extraTags: "v9.9.9\n", viewErr: "v9.9.9\n"})
	if bad.err == nil {
		t.Fatalf("the release view of v9.9.9 fails with a 502 and the step passed as if it were not there\n%s", bad.out)
	}
	if !hasErrorLine(bad.out, "could not read the release of tag", "v9.9.9") {
		t.Errorf("the step failed without an ::error:: line saying the release of tag v9.9.9 could not be read:\n%s", bad.out)
	}
}

// A bare v* tag with no release (gh says "release not found") is skipped with a
// line naming it, and the next tag is checked. Failing on it would turn the
// scheduled run red until someone deleted the tag.
func TestVerifyFormulaSkipsAVTagThatHasNoRelease(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "80h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	rcFormula := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	r := runFormulaCheckTags(t, rel, alphaFormula, rcFormula, sums, "v9.9.9\n")
	if r.err != nil {
		t.Fatalf("v9.9.9 has no release, v0.2.0 does and matches, and the step failed: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "v9.9.9 has no release") {
		t.Errorf("the step skipped v9.9.9 without a line naming it and saying it has no release:\n%s", r.out)
	}
	if !strings.Contains(r.out, "Checking Formula/marvel-rc.rb against "+rcTag) {
		t.Errorf("the step did not go on to check "+rcTag+":\n%s", r.out)
	}
}

// A notice on stderr beside a valid release on stdout must not fail the step:
// only stdout is JSON, and a gh update notice is not a read failure. Reading
// stderr into the release text made it reach jq and turned the schedule red.
func TestVerifyFormulaReadsAReleaseDespiteANoticeOnStderr(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "80h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	rcFormula := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	r := runFormulaCheckOpts(t, rel, alphaFormula, rcFormula, sums, fakeOpts{viewWarn: true})
	if r.err != nil {
		t.Fatalf("release view prints a notice on stderr and valid JSON on stdout, and the step failed: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "Checking Formula/marvel-rc.rb against "+rcTag) {
		t.Errorf("the step did not check "+rcTag+":\n%s", r.out)
	}
}

// A refs response that is missing is not an empty list. An exit 0 with no
// output, or a page that is not an array, fails; the valid [] still skips (see
// SkipsTheVChannelWhenNoVTagExistsAmongManyReleases).
func TestVerifyFormulaFailsWhenTheRefsResponseIsMissing(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "80h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	rcFormula := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	for name, raw := range map[string]string{
		"no output":      "",
		"blank line":     "\n",
		"an object page": `{"message":"Not Found"}`,
		"one bad page":   "[]\n{\"message\":\"x\"}\n",
	} {
		raw := raw
		r := runFormulaCheckOpts(t, rel, alphaFormula, rcFormula, sums, fakeOpts{rawRefs: &raw})
		if r.err == nil {
			t.Errorf("%s: the refs response is not a list of arrays and the step passed as if there were no v* tag\n%s", name, r.out)
		}
		if !hasErrorLine(r.out, "v* tag list") {
			t.Errorf("%s: the step failed without an ::error:: line about the v* tag list:\n%s", name, r.out)
		}
	}
	for name, raw := range map[string]string{"one empty page": "[]\n", "two pages": "[]\n[]\n"} {
		raw := raw
		r := runFormulaCheckOpts(t, rel, alphaFormula, rcFormula, sums, fakeOpts{rawRefs: &raw})
		if r.err != nil {
			t.Errorf("%s: a valid empty list skips the v channel and the step failed: %v\n%s", name, r.err, r.out)
		}
	}
}

// This channel is stable releases: only an exact vX.Y.Z counts. v1.2.3-rc1 sorts
// ahead of v1.2.3 by tag string, so a suffix tag must not be a candidate.
func TestVerifyFormulaIgnoresAPreReleaseSuffixTagInTheStableChannel(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{"v1.2.3", "80h"}, [2]string{"v1.2.3-rc1", "90h"})
	sums := map[string]string{alphaTag: checksumsText(), "v1.2.3": newerSums(), "v1.2.3-rc1": checksumsText()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	r := runFormulaCheckRC(t, rel, alphaFormula, formulaText("1.2.3", "v1.2.3", shaNewArm, shaNewAmd), sums)
	if r.err != nil {
		t.Fatalf("v1.2.3 and v1.2.3-rc1 both exist, the formula names v1.2.3, and the step failed: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "Checking Formula/marvel-rc.rb against v1.2.3 or newer") {
		t.Errorf("the step did not check v1.2.3:\n%s", r.out)
	}
}

// A release view that exits 0 with no usable release is not a release too
// young to check: it fails the step. Empty stdout, a blank line, an object
// without the expected fields and two objects all read as an unreadable
// release. v9.9.9 is the newest tag and v0.2.0 below it is fine, so a step that
// advanced past v9.9.9 as "not old enough" would pass.
func TestVerifyFormulaFailsWhenAReleaseViewSucceedsWithNoRelease(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "80h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	rcFormula := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	for name, body := range map[string]string{
		"empty stdout":     "",
		"blank line":       "\n",
		"missing fields":   `{"tagName":"v9.9.9"}` + "\n",
		"two objects":      `{"tagName":"v9.9.9","publishedAt":"2020-01-01T00:00:00Z","isDraft":false}` + "\n" + `{"tagName":"v9.9.8","publishedAt":"2020-01-01T00:00:00Z","isDraft":false}` + "\n",
		"not an object":    "[]\n",
		"null publishedAt": `{"tagName":"v9.9.9","publishedAt":null,"isDraft":false}` + "\n",
	} {
		body := body
		r := runFormulaCheckOpts(t, rel, alphaFormula, rcFormula, sums, fakeOpts{extraTags: "v9.9.9\n", viewOdd: "v9.9.9\n", viewBody: body})
		if r.err == nil {
			t.Errorf("%s: release view of v9.9.9 exits 0 without one usable release and the step passed as if it were too young\n%s", name, r.out)
		}
		if !hasErrorLine(r.out, "release of tag", "v9.9.9") {
			t.Errorf("%s: the step failed without an ::error:: line saying the release of tag v9.9.9 is not usable:\n%s", name, r.out)
		}
	}
}

// Only an exact vX.Y.Z is a candidate, pinned apart from the sort. Here no exact
// tag exists: v1.2.3-rc1 has a release and so does vfoo. The sort key is
// anchored, so a suffix tag lands last, and dropping the filter alone would
// still reach it once the exact tags ran out. The step must skip the channel.
func TestVerifyFormulaSkipsTheChannelWhenOnlyASuffixTagHasARelease(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{"v1.2.3-rc1", "80h"}, [2]string{"vfoo", "90h"})
	sums := map[string]string{alphaTag: checksumsText(), "v1.2.3-rc1": newerSums(), "vfoo": newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	r := runFormulaCheckRC(t, rel, alphaFormula, formulaText("9.9.9", "none", shaWrong, shaWrong), sums)
	if r.err != nil {
		t.Fatalf("only v1.2.3-rc1 and vfoo have a release, neither is an exact version, and the step failed: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "no release to check for v") {
		t.Errorf("the step passed without a line saying the v channel has no release to check:\n%s", r.out)
	}
	if strings.Contains(r.out, "against v1.2.3-rc1") || strings.Contains(r.out, "against vfoo") {
		t.Errorf("the step checked a tag that is not an exact version:\n%s", r.out)
	}
}

// The stderr file the step makes is removed on every way out of the lookup:
// a normal pass, a skipped tag, an unreadable release and an unusable view.
func TestVerifyFormulaLeavesNoTempFileBehind(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "80h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	rcFormula := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	for name, o := range map[string]fakeOpts{
		"a pass":             {},
		"a skipped tag":      {extraTags: "v9.9.9\n"},
		"an unreadable view": {extraTags: "v9.9.9\n", viewErr: "v9.9.9\n"},
		"an unusable view":   {extraTags: "v9.9.9\n", viewOdd: "v9.9.9\n"},
	} {
		r := runFormulaCheckOpts(t, rel, alphaFormula, rcFormula, sums, o)
		if len(r.left) != 0 {
			t.Errorf("%s: the step left %v in TMPDIR", name, r.left)
		}
	}
}

// Control: 100 alphas, all younger than 35 minutes, fill the list and leave
// the alpha channel nothing old enough to check, so one may be behind the cut.
// That failure stays for the alpha channel. This passes before and after.
func TestVerifyFormulaStillFailsWhenTheListIsFullOfAlphasTooYoungToCheck(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	var rel [][2]string
	for i := 0; i < 100; i++ {
		rel = append(rel, [2]string{fmt.Sprintf("alpha-20261218-%06d-aaaaaaa", 200000-i), "5m"})
	}
	r := runFormulaCheck(t, releaseJSON(rel...), formulaText(alphaVer, alphaTag, shaArm, shaAmd), checksumsText())
	if r.err == nil {
		t.Fatalf("100 alphas younger than 35 minutes fill the list and the step passed\n%s", r.out)
	}
	if !hasErrorLine(r.out, "cut at the limit", "alpha-") {
		t.Errorf("the step failed without an ::error:: line saying the list was cut at the limit for alpha-*:\n%s", r.out)
	}
}

// Control: the v* release is the 100th entry, the last one the list holds, so
// it is found and checked. This passes before and after the change.
func TestVerifyFormulaChecksAVReleaseThatIsTheLastEntryTheListHolds(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel, alphaFormula, sums := alphaChannelFor(99)
	ok := runFormulaCheckRC(t, rel, alphaFormula, formulaText(rcVer, rcTag, shaNewArm, shaNewAmd), sums)
	if ok.err != nil {
		t.Fatalf("both channels match, the v* release is the 100th entry, and the step failed: %v\n%s", ok.err, ok.out)
	}
	bad := runFormulaCheckRC(t, rel, alphaFormula, formulaText(rcVer, rcTag, shaNewArm, shaWrong), sums)
	if bad.err == nil {
		t.Errorf("the v* release is the 100th entry, its formula's sha256 is wrong and the step passed, so the channel was not read\n%s", bad.out)
	}
}

// Control: a list the limit did not cut and that holds no v* release has
// nothing to check for it, which is not an error. This passes before and after.
func TestVerifyFormulaSkipsAVChannelWhenAShortListHasNoVRelease(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaText(alphaVer, alphaTag, shaArm, shaAmd), checksumsText())
	if r.err != nil {
		t.Fatalf("a short list with one alpha and no v* release failed the step: %v\n%s", r.err, r.out)
	}
}

// A release view that exits 0 with the three fields present but of the wrong
// type is not usable either (review 6421114062 on #1791). A string "false" for
// isDraft is truthy, so the draft test skips the release and the channel passes
// on "no release to check"; a null isDraft reads as not a draft; a null or
// numeric tagName is printed into the selected line. Each must fail the step
// with an error line naming the release of tag v9.9.9.
func TestVerifyFormulaFailsWhenAReleaseViewHasFieldsOfTheWrongType(t *testing.T) {
	t.Parallel()
	requireMatchPasses(t)
	rel := releaseJSON([2]string{alphaTag, "1h"}, [2]string{rcTag, "80h"})
	sums := map[string]string{alphaTag: checksumsText(), rcTag: newerSums()}
	alphaFormula := formulaText(alphaVer, alphaTag, shaArm, shaAmd)
	rcFormula := formulaText(rcVer, rcTag, shaNewArm, shaNewAmd)
	for name, body := range map[string]string{
		"string isDraft false": `{"tagName":"v9.9.9","publishedAt":"2020-01-01T00:00:00Z","isDraft":"false"}` + "\n",
		"string isDraft true":  `{"tagName":"v9.9.9","publishedAt":"2020-01-01T00:00:00Z","isDraft":"true"}` + "\n",
		"null isDraft":         `{"tagName":"v9.9.9","publishedAt":"2020-01-01T00:00:00Z","isDraft":null}` + "\n",
		"numeric isDraft":      `{"tagName":"v9.9.9","publishedAt":"2020-01-01T00:00:00Z","isDraft":0}` + "\n",
		"numeric tagName":      `{"tagName":9,"publishedAt":"2020-01-01T00:00:00Z","isDraft":false}` + "\n",
		"null tagName":         `{"tagName":null,"publishedAt":"2020-01-01T00:00:00Z","isDraft":false}` + "\n",
		"numeric publishedAt":  `{"tagName":"v9.9.9","publishedAt":5,"isDraft":false}` + "\n",
	} {
		body := body
		r := runFormulaCheckOpts(t, rel, alphaFormula, rcFormula, sums, fakeOpts{extraTags: "v9.9.9\n", viewOdd: "v9.9.9\n", viewBody: body})
		if r.err == nil {
			t.Errorf("%s: release view of v9.9.9 exits 0 with a wrongly typed field and the step passed\n%s", name, r.out)
		}
		if !hasErrorLine(r.out, "release of tag", "v9.9.9") {
			t.Errorf("%s: the step did not fail with an ::error:: line saying the release of tag v9.9.9 is not usable:\n%s", name, r.out)
		}
	}
}
