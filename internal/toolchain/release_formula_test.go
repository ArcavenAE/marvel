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
"release list") cat "$FAKE_RELEASES" ;;
"release download") cat "$FAKE_CHECKSUMS" ;;
"api repos/arcavenae/homebrew-tap/contents/Formula/marvel.rb" | "api repos/arcavenae/homebrew-tap/contents/Formula/marvel-rc.rb") cat "$FAKE_FORMULA" ;;
*)
  echo "unexpected gh call: $*" >&2
  exit 1
  ;;
esac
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
		parts = append(parts, fmt.Sprintf(`{"tagName":%q,"publishedAt":%q,"isDraft":false}`, r[0], time.Now().Add(-d).UTC().Format(time.RFC3339)))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func runFormulaCheck(t *testing.T, releases, formula, checksums string) formulaRun {
	t.Helper()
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
		filepath.Join(root, "step.sh"):   script,
		filepath.Join(root, "releases"):  releases,
		filepath.Join(root, "formula"):   formula,
		filepath.Join(root, "checksums"): checksums,
	}
	for p, c := range files {
		if err := os.WriteFile(p, []byte(c), 0o755); err != nil {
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
		"FAKE_CHECKSUMS=" + filepath.Join(root, "checksums"),
	}
	// The step's own literal env values reach the script, as they do in CI;
	// an expression such as ${{ github.token }} has no value here.
	for k, v := range stepEnv {
		if !strings.Contains(v, "${{") {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	b, runErr := cmd.CombinedOutput()
	var args []string
	if raw, err := os.ReadFile(argsPath); err == nil {
		args = strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	return formulaRun{out: string(b), args: args, err: runErr}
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
	r := runFormulaCheck(t, releaseJSON([2]string{alphaTag, "3h"}), formulaTextTags(alphaVer, alphaTag, otherAlpha, shaArm, shaAmd), checksumsText())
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
		if strings.HasPrefix(a, "release download") || strings.HasPrefix(a, "api ") {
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
