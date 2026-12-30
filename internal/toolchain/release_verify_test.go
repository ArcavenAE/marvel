package toolchain

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The Verify Homebrew Tap job exists to turn a red tap into a red marvel
// release check. These tests run the job's own script against a fake gh, so
// each way the job used to pass on a bad tap is pinned.

const fakeTapGh = `#!/bin/bash
printf '%s\n' "$*" >> "$FAKE_GH_ARGS"
case "$FAKE_GH_MODE" in
error)
  echo "gh: HTTP 401: Bad credentials" >&2
  exit 1
  ;;
failure)
  echo '[{"status":"completed","conclusion":"failure","headBranch":"main","createdAt":"2026-12-18T15:00:00Z"}]'
  ;;
empty)
  echo '[]'
  ;;
success)
  echo '[{"status":"completed","conclusion":"success","headBranch":"main","createdAt":"2026-12-18T15:00:00Z"}]'
  ;;
esac
`

type tapRun struct {
	out  string
	args []string
	err  error
}

// runTapCheck extracts the "Check tap CI status" script from
// release-verify.yml and runs it under the shell GitHub uses for a run step,
// with a fake gh that answers according to mode.
func runTapCheck(t *testing.T, mode string) tapRun {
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
	for _, s := range job.Steps {
		if s.Name == "Check tap CI status" {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatal("verify-tap has no Check tap CI status step with a run script")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeTapGh), 0o755); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(root, "step.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(root, "gh-args")
	cmd := exec.Command("/bin/bash", "--noprofile", "--norc", "-eo", "pipefail", scriptPath)
	cmd.Env = []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"HOME=" + root,
		"LANG=C",
		"GH_TOKEN=scratch",
		"FAKE_GH_MODE=" + mode,
		"FAKE_GH_ARGS=" + argsPath,
	}
	b, runErr := cmd.CombinedOutput()
	var args []string
	if raw, err := os.ReadFile(argsPath); err == nil {
		args = strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	return tapRun{out: string(b), args: args, err: runErr}
}

// requireGreenTapPasses is the control each test runs first: a tap whose CI
// passed must not fail the job, so a test that only demands failure cannot be
// satisfied by a script that always fails.
func requireGreenTapPasses(t *testing.T) {
	t.Helper()
	if r := runTapCheck(t, "success"); r.err != nil {
		t.Fatalf("a green tap run failed the job: %v\n%s", r.err, r.out)
	}
}

func TestVerifyTapFailsWhenGhFails(t *testing.T) {
	t.Parallel()
	requireGreenTapPasses(t)
	r := runTapCheck(t, "error")
	if r.err == nil {
		t.Errorf("gh exited 1 (bad credentials) and the job passed, so an unreadable tap reads as a verified one\n%s", r.out)
	}
}

func TestVerifyTapFailsWhenTapCIFailed(t *testing.T) {
	t.Parallel()
	requireGreenTapPasses(t)
	r := runTapCheck(t, "failure")
	if r.err == nil {
		t.Errorf("the tap's latest run concluded failure and the job passed; a failure is only a warning\n%s", r.out)
	}
}

func TestVerifyTapFailsWhenTapCIHasNoRuns(t *testing.T) {
	t.Parallel()
	requireGreenTapPasses(t)
	r := runTapCheck(t, "empty")
	if r.err == nil {
		t.Errorf("gh listed no runs and the job passed, so a tap that was never checked reads as verified\n%s", r.out)
	}
}

func TestVerifyTapReadsTheTapCIWorkflowOnMain(t *testing.T) {
	t.Parallel()
	requireGreenTapPasses(t)
	r := runTapCheck(t, "success")
	if len(r.args) == 0 {
		t.Fatal("the script never called gh")
	}
	line := r.args[0]
	fields := strings.Fields(line)
	if i := slices.Index(fields, "--workflow"); i < 0 || i+1 >= len(fields) || fields[i+1] != "ci.yml" {
		t.Errorf("gh was called as %q; --limit 1 without --workflow ci.yml returns the newest run of any tap workflow, and the tap's Update formulas schedule runs every 15 minutes, so the CI run is never the one read", line)
	}
	if i := slices.Index(fields, "--branch"); i < 0 || i+1 >= len(fields) || fields[i+1] != "main" {
		t.Errorf("gh was called as %q; the run read must be on main, not a pull request branch", line)
	}
}
