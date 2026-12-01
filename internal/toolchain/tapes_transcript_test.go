package toolchain

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// I-910.4-H.bootstrap: a tape whose transcript is not committed yet needs one
// run that writes it, and the render and drift jobs both start from a committed
// copy. The tapes workflow therefore takes a second manual input, "transcript",
// a tape name. When it is set one job writes that tape's transcript from the
// ref and keeps it as an artifact, and the render and drift jobs stand aside.
// The job publishes nothing: it holds the read token and writes no release, tag
// or branch.

const (
	transcriptInput = "transcript"
	transcriptJob   = "transcript"
	transcriptSet   = "inputs.transcript"
	notBootstrap    = "inputs.transcript == ''"
	nameExpr        = "${{ inputs.transcript }}"
)

func transcriptStepIndexes(t *testing.T, job tapesJob) (validate, run, upload int) {
	t.Helper()
	validate = stepIndex(job, func(s ciJobStep) bool {
		for _, v := range s.Env {
			if v == nameExpr {
				return s.Run != ""
			}
		}
		return false
	})
	run = stepIndex(job, runsText("-transcript.sh\""))
	upload = stepIndex(job, usesAction("actions/upload-artifact@"))
	if validate < 0 || run < 0 || upload < 0 {
		t.Fatalf("the %s job needs a validate step (env %s), a step that runs the tape's transcript script, and an upload step; got validate %d, run %d, upload %d",
			transcriptJob, nameExpr, validate, run, upload)
	}
	return validate, run, upload
}

func TestTapesTakeAnOptionalTranscriptInput(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	dispatch, ok := w.On["workflow_dispatch"].(map[string]any)
	if !ok {
		t.Fatalf("on.workflow_dispatch is missing: %v", w.On)
	}
	inputs, _ := dispatch["inputs"].(map[string]any)
	in, ok := inputs[transcriptInput].(map[string]any)
	if !ok {
		t.Fatalf("the manual dispatch has no %q input; inputs %v", transcriptInput, inputs)
	}
	if in["required"] == true {
		t.Errorf("the %q input is required, so a normal run could not leave it out", transcriptInput)
	}
	if def, set := in["default"]; set && def != "" {
		t.Errorf("the %q input defaults to %v, want empty", transcriptInput, def)
	}
	if in["type"] != "string" {
		t.Errorf("the %q input type = %v, want string", transcriptInput, in["type"])
	}
	if _, ok := inputs["tag"]; !ok {
		t.Errorf("the tag input went missing: %v", inputs)
	}
}

func TestTapesRunTheTranscriptJobOnlyWhenTheInputIsSet(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	job := tapesJobNamed(t, w, transcriptJob)
	if !strings.Contains(job.If, transcriptSet) || strings.Contains(job.If, notBootstrap) {
		t.Errorf("the %s job runs on %q, want it to run when %s is set", transcriptJob, job.If, transcriptSet)
	}
	if !strings.HasPrefix(job.RunsOn, "ubuntu-") {
		t.Errorf("the %s job runs on %q, want the ubuntu runner the drift job uses", transcriptJob, job.RunsOn)
	}
	if job.Timeout <= 0 {
		t.Errorf("the %s job has no timeout-minutes", transcriptJob)
	}
	for _, name := range []string{"render", "drift", "render-macos", "drift-macos"} {
		got := tapesJobNamed(t, w, name).If
		if !strings.Contains(got, notBootstrap) {
			t.Errorf("the %s job runs on %q, want it skipped when the transcript input is set (%s)", name, got, notBootstrap)
		}
	}
}

func TestTapesTranscriptJobPublishesNothingAndHoldsTheReadToken(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	job := tapesJobNamed(t, w, transcriptJob)
	for k, v := range job.Permissions {
		if v != "read" {
			t.Errorf("the %s job grants %s: %s, want read only", transcriptJob, k, v)
		}
	}
	if w.Permissions["contents"] != "read" {
		t.Errorf("the workflow token is %v, want contents: read", w.Permissions)
	}
	for _, s := range job.Steps {
		for _, bad := range []string{"gh release", "git push", "git tag", "gh api", "git commit"} {
			if strings.Contains(s.Run, bad) {
				t.Errorf("the %s job step %q runs %q, but the job publishes nothing", transcriptJob, s.Name, bad)
			}
		}
	}
	if slices.ContainsFunc(job.Steps, func(s ciJobStep) bool { return s.Env["GH_TOKEN"] != "" }) {
		t.Errorf("the %s job hands a GitHub token to a step", transcriptJob)
	}
	if job.Needs != nil {
		t.Errorf("the %s job needs %v, want it to stand alone", transcriptJob, job.Needs)
	}
	publish := tapesJobNamed(t, w, "publish")
	if needs, _ := publish.Needs.([]any); slices.Contains(needs, any(transcriptJob)) {
		t.Errorf("publish waits on the %s job, which keeps no media", transcriptJob)
	}
}

func TestTapesTranscriptJobWritesTheTranscriptFromTheRefAndKeepsIt(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	job := tapesJobNamed(t, w, transcriptJob)
	validate, run, upload := transcriptStepIndexes(t, job)
	checkout := stepIndex(job, usesAction("actions/checkout@"))
	setupGo := stepIndex(job, usesAction("actions/setup-go@"))
	build := stepIndex(job, runsText("./cmd/simulator"))
	if checkout < 0 || setupGo < 0 || build < 0 {
		t.Fatalf("the %s job needs checkout, setup-go and a build of marvel and the simulator; got %d, %d, %d", transcriptJob, checkout, setupGo, build)
	}
	if !strings.Contains(job.Steps[build].Run, "./cmd/marvel") {
		t.Errorf("the build step does not build marvel: %q", job.Steps[build].Run)
	}
	if checkout >= validate || validate >= run || build >= run || run >= upload {
		t.Errorf("step order is checkout %d, validate %d, build %d, run %d, upload %d; want checkout, then validate, then the script, then upload, with the build before the script", checkout, validate, build, run, upload)
	}
	for _, s := range job.Steps {
		if strings.Contains(s.Run, "cp ") {
			t.Errorf("step %q copies a file aside; the bootstrap does not copy a committed transcript first", s.Name)
		}
	}
	up := job.Steps[upload]
	if up.With["name"] != "transcript-"+nameExpr {
		t.Errorf("the artifact is named %v, want transcript-%s", up.With["name"], nameExpr)
	}
	if up.With["path"] != "docs/media/"+nameExpr+".txt" {
		t.Errorf("the artifact path is %v, want docs/media/%s.txt", up.With["path"], nameExpr)
	}
	if up.With["if-no-files-found"] != "error" {
		t.Errorf("the upload does not fail on a missing transcript: %v", up.With)
	}
}

// The name reaches a shell. It comes in through env and never into a run line, so
// a name cannot carry a command.
func TestTapesTranscriptNameNeverReachesARunLine(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	job := tapesJobNamed(t, w, transcriptJob)
	for _, s := range job.Steps {
		if strings.Contains(s.Run, "${{") {
			t.Errorf("step %q puts an expression in a run line: %q", s.Name, s.Run)
		}
	}
	_, run, _ := transcriptStepIndexes(t, job)
	if !regexp.MustCompile(`\$\{?[A-Z_]+\}?-transcript\.sh`).MatchString(job.Steps[run].Run) {
		t.Errorf("the script step does not run scripts/<name>-transcript.sh from the validated variable: %q", job.Steps[run].Run)
	}
}

// The validate step is run the way the runner does, with the name each way a
// name can go wrong.
func TestTapesTranscriptValidateStepAcceptsOnlyANameWithAScript(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	job := tapesJobNamed(t, w, transcriptJob)
	validate, _, _ := transcriptStepIndexes(t, job)
	step := job.Steps[validate]
	var key string
	for k, v := range step.Env {
		if v == nameExpr {
			key = k
		}
	}
	runWith := func(t *testing.T, name string) (int, string, string) {
		t.Helper()
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "scripts", "e1-transcript.sh"), "#!/bin/bash\n", 0o755)
		code, out := runStep(t, dir, step.Run, "PATH=/usr/bin:/bin", "HOME="+dir, key+"="+name)
		return code, out, dir
	}
	if code, out, _ := runWith(t, "e1"); code != 0 {
		t.Errorf("a valid name with a script failed (%d): %s", code, out)
	}
	for _, bad := range []string{"", "E1", "e-1", "e_1", "../e1", "e1/x", "e1;touch pwned", "$(touch pwned)", "e1 e2", "e1\ntouch pwned"} {
		code, out, dir := runWith(t, bad)
		if code == 0 {
			t.Errorf("the name %q passed validation: %s", bad, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
			t.Errorf("the name %q ran a command", bad)
		}
	}
	code, out, _ := runWith(t, "zz")
	if code == 0 {
		t.Errorf("a valid name with no script passed: %s", out)
	}
	if !strings.Contains(out, "scripts/zz-transcript.sh") {
		t.Errorf("the failure does not name the missing script scripts/zz-transcript.sh: %q", out)
	}
}

func TestTapesHeaderTellsHowToBootstrapATranscript(t *testing.T) {
	t.Parallel()
	_, raw := loadTapes(t)
	header, _, _ := strings.Cut(raw, "\nname: Tapes")
	if !strings.Contains(header, "new tape goes in both matrix lists") {
		t.Fatalf("the header lost the new-tape sentence: %q", header)
	}
	for _, want := range []string{"bootstrap", "transcript input", "transcript-<tape>"} {
		if !strings.Contains(header, want) {
			t.Errorf("the header does not mention %q for the bootstrap steps", want)
		}
	}
}

// The bootstrap job's value is that it stays read-only, so the conditions that
// keep it so are pinned whole and not by substring: the exact `if` of the five
// jobs (a clause such as "|| always()" would otherwise pass), the workflow token
// as exactly contents: read (an inherited actions or id-token write would
// otherwise pass), no permissions block on the job itself, and no expression in
// a step's working-directory or shell.
func TestTapesTranscriptGatesAndTokenArePinnedWhole(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	if len(w.Permissions) != 1 || w.Permissions["contents"] != "read" {
		t.Errorf("the workflow token is %v, want exactly contents: read", w.Permissions)
	}
	for _, name := range []string{"render", "drift", "render-macos", "drift-macos"} {
		if got := tapesJobNamed(t, w, name).If; got != notBootstrap {
			t.Errorf("the %s job runs on %q, want exactly %q", name, got, notBootstrap)
		}
	}
	if got := tapesJobNamed(t, w, transcriptJob).If; got != "inputs.transcript != ''" {
		t.Errorf("the %s job runs on %q, want exactly %q", transcriptJob, got, "inputs.transcript != ''")
	}
	job := tapesJobNamed(t, w, transcriptJob)
	if len(job.Permissions) != 0 {
		t.Errorf("the %s job sets its own permissions %v, want none so it keeps the workflow's read token", transcriptJob, job.Permissions)
	}
	for _, s := range job.Steps {
		if strings.Contains(s.Shell, "${{") {
			t.Errorf("step %q puts an expression in its shell: %q", s.Name, s.Shell)
		}
	}
}
