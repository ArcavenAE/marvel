package toolchain

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The tapes workflow renders the committed VHS tapes in CI and puts the media
// on a release, so media stays out of git. It also compares each transcript a
// run writes with the committed copy and reports the difference without
// failing on it, so a stale tape is visible and blocks nothing.

const (
	tapesFile    = "tapes.yml"
	driftScript  = "tape-drift.sh"
	vhsAction    = "charmbracelet/vhs-action@"
	tapeOfMatrix = "docs/media/${{ matrix.tape }}.tape"
	publishIf    = "github.event_name == 'push' || inputs.tag != ''"
)

type tapesJob struct {
	RunsOn      string            `yaml:"runs-on"`
	Needs       any               `yaml:"needs"`
	If          string            `yaml:"if"`
	Timeout     int               `yaml:"timeout-minutes"`
	Permissions map[string]string `yaml:"permissions"`
	Strategy    struct {
		Matrix struct {
			Tape []string `yaml:"tape"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []ciJobStep `yaml:"steps"`
}

// macosTapes are the tapes that record a Mac-only tool (pmset and caffeinate
// for C3), so they render and drift in their own macOS jobs and stay out of the
// ubuntu matrices.
var macosTapes = []string{"c3"}

type tapesWorkflow struct {
	On          map[string]any      `yaml:"on"`
	Permissions map[string]string   `yaml:"permissions"`
	Jobs        map[string]tapesJob `yaml:"jobs"`
}

func loadTapes(t *testing.T) (tapesWorkflow, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", tapesFile))
	if err != nil {
		t.Fatalf("nothing renders the tapes on a version tag or by hand: %v", err)
	}
	var w tapesWorkflow
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatalf("parse %s: %v", tapesFile, err)
	}
	return w, string(raw)
}

func tapesJobNamed(t *testing.T, w tapesWorkflow, name string) tapesJob {
	t.Helper()
	job, ok := w.Jobs[name]
	if !ok {
		t.Fatalf("%s has no %q job", tapesFile, name)
	}
	return job
}

// stepIndex is the position of the first step the match accepts, or -1.
func stepIndex(job tapesJob, match func(ciJobStep) bool) int {
	return slices.IndexFunc(job.Steps, match)
}

func runsText(text string) func(ciJobStep) bool {
	return func(s ciJobStep) bool { return strings.Contains(s.Run, text) }
}

func usesAction(prefix string) func(ciJobStep) bool {
	return func(s ciJobStep) bool { return strings.HasPrefix(s.Uses, prefix) }
}

func TestTapesRenderOnAVersionTagOrByHandOnly(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	for event := range w.On {
		if event != "push" && event != "workflow_dispatch" {
			t.Errorf("%s also runs on %q; want a version tag or a manual dispatch only", tapesFile, event)
		}
	}
	push, _ := w.On["push"].(map[string]any)
	tags, _ := push["tags"].([]any)
	if len(push) != 1 || len(tags) != 1 || tags[0] != "v*" {
		t.Errorf("on.push = %v, want tags [v*] and nothing else", push)
	}
	dispatch, ok := w.On["workflow_dispatch"].(map[string]any)
	if !ok {
		t.Fatalf("on.workflow_dispatch with a tag input is missing: %v", w.On)
	}
	inputs, _ := dispatch["inputs"].(map[string]any)
	tag, ok := inputs["tag"].(map[string]any)
	if !ok || tag["required"] == true {
		t.Errorf("the manual dispatch needs an optional tag input, so a run can render without publishing; got %v", inputs)
	}
	for name, job := range w.Jobs {
		if job.Timeout <= 0 {
			t.Errorf("job %q has no timeout-minutes, so a hung recording holds a runner", name)
		}
	}
}

// Every committed transcript has a tape that is rendered and compared, so a new
// tape cannot be left out without this test saying so.
func TestTapesRenderEveryTapeThatHasATranscript(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	render := tapesJobNamed(t, w, "render").Strategy.Matrix.Tape
	drift := tapesJobNamed(t, w, "drift").Strategy.Matrix.Tape
	transcripts, err := filepath.Glob(filepath.Join("..", "..", "docs", "media", "*.txt"))
	if err != nil || len(transcripts) == 0 {
		t.Fatalf("no committed transcript under docs/media (err %v), so there is nothing to hold the workflow to", err)
	}
	var want, wantMac []string
	for _, f := range transcripts {
		name := strings.TrimSuffix(filepath.Base(f), ".txt")
		if slices.Contains(macosTapes, name) {
			wantMac = append(wantMac, name)
			continue
		}
		want = append(want, name)
	}
	// A macOS tape's transcript comes from the hosted macOS run and is committed
	// after it, so while docs/media/<tape>.txt is absent the macOS jobs are still
	// held to that tape, and the reason is logged.
	for _, name := range macosTapes {
		if !slices.Contains(wantMac, name) {
			t.Logf("docs/media/%s.txt is absent: it is committed after the hosted macOS run writes it; the macOS jobs are still held to tape %s", name, name)
			wantMac = append(wantMac, name)
		}
	}
	slices.Sort(want)
	slices.Sort(wantMac)
	renderMac := tapesJobNamed(t, w, "render-macos").Strategy.Matrix.Tape
	driftMac := tapesJobNamed(t, w, "drift-macos").Strategy.Matrix.Tape
	for job, c := range map[string]struct{ got, want []string }{
		"render":       {render, want},
		"drift":        {drift, want},
		"render-macos": {renderMac, wantMac},
		"drift-macos":  {driftMac, wantMac},
	} {
		sorted := slices.Sorted(slices.Values(c.got))
		if !slices.Equal(sorted, c.want) {
			t.Errorf("the %s job covers tapes %v, and the committed transcripts that belong to it are %v", job, sorted, c.want)
		}
	}
	want = append(want, wantMac...)
	slices.Sort(want)
	for _, name := range want {
		tape := readRepoFile(t, "docs", "media", name+".tape")
		for _, output := range []string{"Output out/" + name + ".mp4", "Output out/" + name + ".gif"} {
			if !strings.Contains(tape, output+"\n") {
				t.Errorf("docs/media/%s.tape has no line %q, which the workflow publishes", name, output)
			}
		}
		if _, err := os.Stat(filepath.Join("..", "..", "scripts", name+"-transcript.sh")); err != nil {
			t.Errorf("tape %s has no script to write its transcript: %v", name, err)
		}
	}
}

func TestTapesRenderWithAPinnedRendererFromBuiltBinaries(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	render := tapesJobNamed(t, w, "render")
	vhs := stepIndex(render, usesAction(vhsAction))
	if vhs < 0 {
		t.Fatalf("the render job has no %s step", vhsAction)
	}
	with := render.Steps[vhs].With
	if with["path"] != tapeOfMatrix {
		t.Errorf("vhs-action path = %v, want %s", with["path"], tapeOfMatrix)
	}
	if v, _ := with["version"].(string); !regexp.MustCompile(`^v\d+\.\d+\.\d+$`).MatchString(v) {
		t.Errorf("vhs-action version = %q, want one exact release, so the renderer changes only by a commit", v)
	}
	for job, before := range map[string]func(ciJobStep) bool{
		"render": usesAction(vhsAction),
		"drift":  runsText("-transcript.sh"),
	} {
		j := tapesJobNamed(t, w, job)
		use := stepIndex(j, before)
		for _, bin := range []string{"-o bin/marvel ./cmd/marvel", "-o bin/marvel-simulator ./cmd/simulator"} {
			if at := stepIndex(j, runsText(bin)); at < 0 || use < 0 || at > use {
				t.Errorf("the %s job must run `go build %s` before it runs the tour (build step %d, tour step %d)", job, bin, at, use)
			}
		}
	}
	up := stepIndex(render, usesAction("actions/upload-artifact@"))
	if up < vhs {
		t.Fatalf("the render job keeps no media: upload step %d, render step %d", up, vhs)
	}
	path, _ := render.Steps[up].With["path"].(string)
	for _, want := range []string{"out/${{ matrix.tape }}.mp4", "out/${{ matrix.tape }}.gif"} {
		if !strings.Contains(path, want) {
			t.Errorf("the render job's artifact path %q lacks %s", path, want)
		}
	}
	if render.Steps[up].With["if-no-files-found"] != "error" {
		t.Errorf("a render that produced no media must fail: if-no-files-found = %v", render.Steps[up].With["if-no-files-found"])
	}
}

// The job that can write to a release runs no renderer and no repository code,
// and the workflow carries no key for any other service.
func TestTapesGiveTheWriteTokenOnlyToThePublishJob(t *testing.T) {
	t.Parallel()
	w, raw := loadTapes(t)
	if len(w.Permissions) != 1 || w.Permissions["contents"] != "read" {
		t.Errorf("workflow permissions = %v, want contents: read only", w.Permissions)
	}
	publish := tapesJobNamed(t, w, "publish")
	if len(publish.Permissions) != 1 || publish.Permissions["contents"] != "write" {
		t.Errorf("publish permissions = %v, want contents: write only", publish.Permissions)
	}
	for name, job := range w.Jobs {
		for scope, level := range job.Permissions {
			if name != "publish" && level == "write" {
				t.Errorf("job %q holds %s: write; only publish may write", name, scope)
			}
		}
	}
	for _, s := range publish.Steps {
		if strings.HasPrefix(s.Uses, vhsAction) || strings.HasPrefix(s.Uses, "actions/checkout@") ||
			strings.Contains(s.Run, "scripts/") || strings.Contains(s.Run, "go build") {
			t.Errorf("the publish job holds a write token and must run no renderer or repository code: %q %q", s.Uses, s.Run)
		}
	}
	for _, m := range regexp.MustCompile(`secrets\.([A-Za-z0-9_]+)`).FindAllStringSubmatch(raw, -1) {
		if m[1] != "GITHUB_TOKEN" {
			t.Errorf("%s reads secrets.%s; the run's own token is the only key it may use", tapesFile, m[1])
		}
	}
	if m := regexp.MustCompile(`(?i)\b(r2|s3|aws|wrangler|cloudflare)(\b|_)`).FindString(raw); m != "" {
		t.Errorf("%s names %q; the upload to object storage does not live in this repository", tapesFile, m)
	}
}

func TestTapesPinEveryActionToACommit(t *testing.T) {
	t.Parallel()
	_, raw := loadTapes(t)
	uses := regexp.MustCompile(`(?m)^\s*(?:- )?uses:\s*(.*)$`).FindAllStringSubmatch(raw, -1)
	if len(uses) == 0 {
		t.Fatalf("%s uses no action", tapesFile)
	}
	pinned := regexp.MustCompile(`^\S+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)
	for _, m := range uses {
		if !pinned.MatchString(strings.TrimSpace(m[1])) {
			t.Errorf("action %q is not pinned to a commit with its release in a comment", m[1])
		}
	}
	w, _ := loadTapes(t)
	for name, job := range w.Jobs {
		// Every job, a macOS one included, starts with harden-runner: marvel's own
		// ci.yml runs it first in its macos-latest jobs at the same pin, and its
		// log shows the macOS agent installing.
		if len(job.Steps) == 0 || !strings.HasPrefix(job.Steps[0].Uses, "step-security/harden-runner@") {
			t.Errorf("job %q does not start with the harden-runner step every other job starts with", name)
		}
		for _, s := range job.Steps {
			if strings.HasPrefix(s.Uses, "actions/checkout@") && s.With["persist-credentials"] != false {
				t.Errorf("job %q checks out with persisted credentials", name)
			}
			if strings.Contains(s.Run, "${{") {
				t.Errorf("job %q puts an expression into a script; pass it through env: %q", name, s.Run)
			}
		}
	}
}

// runStep runs a step's script the way the runner does, in dir, with only the
// variables given.
func runStep(t *testing.T, dir, script string, env ...string) (int, string) {
	t.Helper()
	// The system bash, as the macOS runner's step shell is, so a Homebrew bash
	// that comes first on PATH cannot hide a bash 4 spelling.
	cmd := exec.Command("/bin/bash", "-e", "-c", script)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	}
	t.Fatalf("run step: %v", err)
	return 0, ""
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// driftGoStub stands in for `go test ./cmd/marvel -run ...Transcript...` in the
// drift step. Like the real tests, it reads the transcript the script has just
// written: it reports a pass when docs/media/e1.txt is not empty, and a failure
// when it is, as the real tests do for an empty file.
const driftGoStub = `#!/bin/sh
if [ -s docs/media/e1.txt ]; then
	echo "--- PASS: TestE1TranscriptShowsTheStory"
	echo "ok"
else
	echo "--- FAIL: TestE1TranscriptShowsTheStory"
	exit 1
fi
`

// runDriftStep runs the drift job's compare step in a scratch repository whose
// transcript script does what body says, with the transcript tests stood in for
// by driftGoStub.
func runDriftStep(t *testing.T, body string) (code int, out, summary string) {
	t.Helper()
	return runDriftStepWith(t, body, driftGoStub)
}

// runDriftStepWith is runDriftStep with a go of the caller's choosing first on
// PATH, so a test can say what the transcript tests print.
func runDriftStepWith(t *testing.T, body, goStub string) (code int, out, summary string) {
	t.Helper()
	w, _ := loadTapes(t)
	job := tapesJobNamed(t, w, "drift")
	at := stepIndex(job, runsText(driftScript))
	if at < 0 {
		t.Fatalf("the drift job has no step that runs scripts/%s", driftScript)
	}
	if job.Steps[at].Env["TAPE"] != "${{ matrix.tape }}" {
		t.Fatalf("the drift step's TAPE = %q, want the matrix tape", job.Steps[at].Env["TAPE"])
	}
	dir := t.TempDir()
	temp := t.TempDir()
	stubs := t.TempDir()
	writeFile(t, filepath.Join(dir, "scripts", driftScript), readRepoFile(t, "scripts", driftScript), 0o755)
	writeFile(t, filepath.Join(dir, "scripts", "e1-transcript.sh"), "#!/bin/bash\n"+body+"\n", 0o755)
	writeFile(t, filepath.Join(dir, "docs", "media", "e1.txt"), "committed line\n", 0o644)
	writeFile(t, filepath.Join(stubs, "go"), goStub, 0o755)
	sum := filepath.Join(temp, "summary.md")
	code, out = runStep(t, dir, job.Steps[at].Run,
		"PATH="+stubs+":/usr/bin:/bin", "HOME="+temp, "TAPE=e1", "RUNNER_TEMP="+temp, "GITHUB_STEP_SUMMARY="+sum)
	data, _ := os.ReadFile(sum)
	return code, out, string(data)
}

func TestTapeDriftIsReportedAndDoesNotFailTheRun(t *testing.T) {
	t.Parallel()
	code, out, summary := runDriftStep(t, "echo 'rendered line' > docs/media/e1.txt")
	if code != 0 {
		t.Errorf("a transcript that differs failed the step with %d, want a report only:\n%s", code, out)
	}
	for _, want := range []string{"e1.txt", "differs", "-committed line", "+rendered line"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the run summary lacks %q:\n%s", want, summary)
		}
	}
}

func TestTapeDriftReportsAMatch(t *testing.T) {
	t.Parallel()
	code, out, summary := runDriftStep(t, "echo 'committed line' > docs/media/e1.txt")
	if code != 0 {
		t.Errorf("a matching transcript failed the step with %d:\n%s", code, out)
	}
	if !strings.Contains(summary, "e1.txt") || !strings.Contains(summary, "matches") || strings.Contains(summary, "differs") {
		t.Errorf("the run summary must say e1.txt matches:\n%s", summary)
	}
}

// A transcript that does not tell the tape's story must not pass the drift
// step. The transcript tests are the check, and they are read here the way the
// step reads them: a run of no tests, a failed test and a script that writes
// nothing each fail the step, and the step needs a pass marker to succeed.
func TestTapeDriftStepFailsOnATranscriptThatDoesNotPass(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script string
		goStub string
	}{
		{"a script that writes nothing", ":", driftGoStub},
		{"transcript tests that match nothing", "echo 'rendered line' > docs/media/e1.txt", "#!/bin/sh\necho 'testing: warning: no tests to run'\necho ok\n"},
		{"a failed transcript test beside a passed one", "echo 'rendered line' > docs/media/e1.txt", "#!/bin/sh\necho '--- PASS: TestE1TranscriptShowsTheStory'\necho '--- FAIL: TestE1TranscriptIsPlainASCII'\nexit 0\n"},
		{"transcript tests that exit 1", "echo 'rendered line' > docs/media/e1.txt", "#!/bin/sh\necho '--- FAIL: TestE1TranscriptShowsTheStory'\nexit 1\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out, _ := runDriftStepWith(t, c.script, c.goStub)
			if code == 0 {
				t.Errorf("%s passed the drift step, and a transcript that does not pass the tape's tests must fail it:\n%s", c.name, out)
			}
		})
	}
	t.Run("control: a transcript that passes is reported, not failed", func(t *testing.T) {
		code, out, summary := runDriftStep(t, "echo 'rendered line' > docs/media/e1.txt")
		if code != 0 || !strings.Contains(summary, "differs") {
			t.Errorf("a passing transcript that differs must exit 0 with a drift report, exit %d, summary %q:\n%s", code, summary, out)
		}
	})
}

// A tour that did not come up is a broken run, not drift.
func TestTapeDriftFailsWhenNoTranscriptCouldBeWritten(t *testing.T) {
	t.Parallel()
	code, out, summary := runDriftStep(t, "echo 'the tour did not come up' >&2; exit 1")
	if code == 0 {
		t.Errorf("a failed transcript script passed the step:\n%s\nsummary:\n%s", out, summary)
	}
	if strings.Contains(summary, "matches") {
		t.Errorf("a run that wrote no transcript reports a match:\n%s", summary)
	}
}

func TestTapeDriftScriptFailsWithoutBothFiles(t *testing.T) {
	t.Parallel()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", driftScript))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("no script compares a rendered transcript with the committed one: %v", err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "here.txt"), "a line\n", 0o644)
	for _, pair := range [][2]string{{"here.txt", "gone.txt"}, {"gone.txt", "here.txt"}} {
		cmd := exec.Command(script, pair[0], pair[1])
		cmd.Dir = dir
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "gone.txt") {
			t.Errorf("%s %v: err %v, want a failure naming gone.txt:\n%s", driftScript, pair, err, out)
		}
	}
}

// runPublishStep runs the publish step with a gh that finds the release only
// from the call numbered appears, and logs every call.
func runPublishStep(t *testing.T, appears string) (code int, out, calls string) {
	t.Helper()
	return runPublishStepWith(t, appears, "2", "0")
}

// publishSuccessWait is the WAIT_SECONDS the tests of a release that does appear
// give the step. The step measures it in wall clock, so it is only a ceiling for
// the test: it leaves room for a slow host, and a run that finds the release
// returns at once. The workflow's own value is not read here.
const publishSuccessWait = "120"

// runPublishStepWith is runPublishStep with the step's WAIT_SECONDS and a pause,
// in seconds, that the fake gh makes on each release view (as a loaded host
// would).
func runPublishStepWith(t *testing.T, appears, wait, viewPause string) (code int, out, calls string) {
	t.Helper()
	w, _ := loadTapes(t)
	job := tapesJobNamed(t, w, "publish")
	at := stepIndex(job, runsText("gh release upload"))
	if at < 0 {
		t.Fatalf("the publish job uploads nothing to a release")
	}
	env := job.Steps[at].Env
	if env["TAG"] != "${{ inputs.tag || github.ref_name }}" {
		t.Fatalf("the publish step's TAG = %q, want the dispatch tag, else the pushed tag", env["TAG"])
	}
	if env["WAIT_SECONDS"] == "" || env["POLL_SECONDS"] == "" {
		t.Fatalf("the wait for the release needs WAIT_SECONDS and POLL_SECONDS: %v", env)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	writeFile(t, filepath.Join(dir, "media", "e1.mp4"), "mp4", 0o644)
	writeFile(t, filepath.Join(dir, "media", "e1.gif"), "gif", 0o644)
	writeFile(t, filepath.Join(dir, "bin", "gh"), "#!/bin/bash\necho \"$*\" >> '"+log+"'\n"+
		"if [[ \"$1 $2\" == 'release view' ]]; then\n"+
		"  sleep "+viewPause+"\n"+
		"  (( $(grep -c '^release view' '"+log+"') >= "+appears+" )) || { echo 'release not found' >&2; exit 1; }\n"+
		"fi\n", 0o755)
	code, out = runStep(t, dir, job.Steps[at].Run,
		"PATH="+filepath.Join(dir, "bin")+":/usr/bin:/bin", "HOME="+dir, "TAG=v9.9.9",
		"GITHUB_REPOSITORY=example/repo", "WAIT_SECONDS="+wait, "POLL_SECONDS=0")
	data, _ := os.ReadFile(log)
	return code, out, string(data)
}

// checkPublishTakesTheRenderedMedia holds the two jobs together: publish runs
// on its own runner, so the media it uploads is only what it downloads from the
// artifacts render kept, into the directory its upload reads.
func checkPublishTakesTheRenderedMedia(t *testing.T, render, publish tapesJob) {
	t.Helper()
	up := stepIndex(render, usesAction("actions/upload-artifact@"))
	down := stepIndex(publish, usesAction("actions/download-artifact@"))
	send := stepIndex(publish, runsText("gh release upload"))
	if up < 0 || down < 0 || down > send {
		t.Errorf("publish must download render's media before it uploads it: render upload step %d, publish download step %d, release upload step %d", up, down, send)
		return
	}
	name, _ := render.Steps[up].With["name"].(string)
	if !strings.Contains(name, "${{ matrix.tape }}") {
		t.Errorf("render's artifact name %q must differ per tape, or the matrix jobs collide", name)
	}
	with := publish.Steps[down].With
	if want := strings.Replace(name, "${{ matrix.tape }}", "*", 1); with["pattern"] != want {
		t.Errorf("publish downloads artifacts matching %v, and render names them %q, so want %q", with["pattern"], name, want)
	}
	if with["path"] != "media" || with["merge-multiple"] != true {
		t.Errorf("publish must put every artifact's files straight into media: path %v, merge-multiple %v", with["path"], with["merge-multiple"])
	}
}

// A tag push starts this workflow and the release workflow together, so the
// release may not exist yet when the media is ready.
func TestTapesPublishWaitsForTheReleaseThenUploadsTheMedia(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	publish := tapesJobNamed(t, w, "publish")
	if publish.If != publishIf {
		t.Errorf("publish runs if %q, want %q, so a dispatch with no tag publishes nothing", publish.If, publishIf)
	}
	// publish waits for render, alone or in a list with the macOS render job.
	holdsRender := publish.Needs == "render"
	if list, ok := publish.Needs.([]any); ok {
		holdsRender = slices.Contains(list, any("render"))
	}
	if !holdsRender {
		t.Errorf("publish needs %v, want it to hold render", publish.Needs)
	}
	checkPublishTakesTheRenderedMedia(t, tapesJobNamed(t, w, "render"), publish)
	code, out, calls := runPublishStepWith(t, "3", publishSuccessWait, "0")
	if code != 0 {
		t.Fatalf("publish failed with %d after the release appeared:\n%s\ncalls:\n%s", code, out, calls)
	}
	var upload string
	for _, c := range strings.Split(calls, "\n") {
		if strings.HasPrefix(c, "release upload ") {
			upload += c
		}
	}
	for _, want := range []string{"v9.9.9", "media/e1.mp4", "media/e1.gif", "--repo example/repo", "--clobber"} {
		if !strings.Contains(upload, want) {
			t.Errorf("the upload call %q lacks %q; all calls:\n%s", upload, want, calls)
		}
	}
	if strings.Contains(calls, "release create") {
		t.Errorf("publish must not create a release:\n%s", calls)
	}
}

// A test of a release that does appear must not fail because the host is slow:
// the step counts its wait in wall clock (marvel#1666), so the budget the test
// gives it has to leave room for a slow poll. Each release view here takes a
// second, so the third call comes after about three seconds.
func TestTapesPublishFindsAReleaseThatAppearsOnASlowHost(t *testing.T) {
	t.Parallel()
	code, out, calls := runPublishStepWith(t, "3", publishSuccessWait, "1")
	if code != 0 {
		t.Errorf("publish failed with %d when the release appeared on the third slow poll:\n%s\ncalls:\n%s", code, out, calls)
	}
	if !strings.Contains(calls, "release upload ") {
		t.Errorf("publish never uploaded after the release appeared:\n%s", calls)
	}
}

func TestTapesPublishGivesUpWhenNoReleaseAppears(t *testing.T) {
	t.Parallel()
	code, out, calls := runPublishStep(t, "1000000000")
	if code == 0 || strings.Contains(calls, "release upload") {
		t.Errorf("with no release, publish returned %d and called:\n%s\n%s", code, calls, out)
	}
	if !strings.Contains(out, "v9.9.9") {
		t.Errorf("the failure must name the tag it waited for:\n%s", out)
	}
}

// The macOS tapes render and drift in jobs of their own on a macOS runner, built
// the way the ubuntu jobs are, and the ubuntu jobs run on ubuntu and stay out of
// the macOS tapes' way.
func TestTapesRunTheMacOSTapesInTheirOwnMacOSJobs(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	for _, name := range []string{"render", "drift"} {
		if on := tapesJobNamed(t, w, name).RunsOn; !strings.HasPrefix(on, "ubuntu-") {
			t.Errorf("job %q runs on %q, want an ubuntu runner", name, on)
		}
		for _, tape := range macosTapes {
			if slices.Contains(tapesJobNamed(t, w, name).Strategy.Matrix.Tape, tape) {
				t.Errorf("job %q renders the macOS tape %q on ubuntu", name, tape)
			}
		}
	}
	for _, name := range []string{"render-macos", "drift-macos"} {
		job := tapesJobNamed(t, w, name)
		if !strings.HasPrefix(job.RunsOn, "macos-") {
			t.Errorf("job %q runs on %q, want a macOS runner", name, job.RunsOn)
		}
		if got := slices.Sorted(slices.Values(job.Strategy.Matrix.Tape)); !slices.Equal(got, macosTapes) {
			t.Errorf("job %q covers tapes %v, want %v", name, got, macosTapes)
		}
		if job.Timeout <= 0 {
			t.Errorf("job %q has no timeout-minutes", name)
		}
		if len(job.Steps) == 0 || !strings.HasPrefix(job.Steps[0].Uses, "step-security/harden-runner@") {
			t.Errorf("job %q does not start with the harden-runner step, which marvel's own macOS jobs start with", name)
		}
		if at := stepIndex(job, runsText("-o bin/marvel ./cmd/marvel")); at < 0 {
			t.Errorf("job %q does not build bin/marvel", name)
		}
	}
	render := tapesJobNamed(t, w, "render-macos")
	// How vhs reaches a macOS runner is not pinned here: the first render-macos run
	// settles whether the vhs action supports it, with a pinned brew install of vhs
	// as the fallback. What is held is that some step renders the tape from
	// matrix.tape, after the build and the tmux install.
	vhs := stepIndex(render, func(s ciJobStep) bool {
		return (strings.HasPrefix(s.Uses, vhsAction) && s.With["path"] == tapeOfMatrix) ||
			regexp.MustCompile(`(?m)^\s*vhs\s+\S*docs/media/\$\{?TAPE\b`).MatchString(s.Run)
	})
	if vhs < 0 {
		t.Fatalf("the render-macos job has no step that renders docs/media/<matrix tape>.tape (the vhs action with path %s, or a vhs run over $TAPE)", tapeOfMatrix)
	}
	if s := render.Steps[vhs]; strings.HasPrefix(s.Uses, vhsAction) {
		if v, _ := s.With["version"].(string); !regexp.MustCompile(`^v\d+\.\d+\.\d+$`).MatchString(v) {
			t.Errorf("render-macos vhs-action version = %q, want one exact release", v)
		}
	}
	// A macOS runner image does not bring tmux, and marvel cannot run the
	// caffeinate session without it, so both macOS jobs install it before the step
	// that renders or writes the transcript, as ci.yml does for its macOS tests.
	tmuxAt := func(job tapesJob) int {
		return stepIndex(job, func(s ciJobStep) bool { return strings.Contains(s.Run, "brew install tmux") })
	}
	if at := tmuxAt(render); at < 0 || at > vhs {
		t.Errorf("render-macos must install tmux (step %d) before it renders (step %d)", at, vhs)
	}
	if build := stepIndex(render, runsText("-o bin/marvel ./cmd/marvel")); build < 0 || build > vhs {
		t.Errorf("render-macos must build bin/marvel (step %d) before it renders (step %d)", build, vhs)
	}
	up := stepIndex(render, usesAction("actions/upload-artifact@"))
	if up < vhs {
		t.Fatalf("render-macos keeps no media: upload step %d, render step %d", up, vhs)
	}
	if name, _ := render.Steps[up].With["name"].(string); name != "tape-${{ matrix.tape }}" {
		t.Errorf("render-macos artifact name = %q, want tape-${{ matrix.tape }}, so the publish job finds it", name)
	}
	path, _ := render.Steps[up].With["path"].(string)
	for _, want := range []string{"out/${{ matrix.tape }}.mp4", "out/${{ matrix.tape }}.gif"} {
		if !strings.Contains(path, want) {
			t.Errorf("render-macos artifact path %q lacks %s", path, want)
		}
	}
	if render.Steps[up].With["if-no-files-found"] != "error" {
		t.Errorf("a macOS render that produced no media must fail: if-no-files-found = %v", render.Steps[up].With["if-no-files-found"])
	}
	drift := tapesJobNamed(t, w, "drift-macos")
	run := stepIndex(drift, runsText(driftScript))
	if run < 0 {
		t.Fatalf("the drift-macos job has no step that runs scripts/%s", driftScript)
	}
	if drift.Steps[run].Env["TAPE"] != "${{ matrix.tape }}" {
		t.Errorf("the drift-macos step's TAPE = %q, want the matrix tape", drift.Steps[run].Env["TAPE"])
	}
	script := stepIndex(drift, runsText("-transcript.sh"))
	if script < 0 || script > run {
		t.Errorf("drift-macos must write the transcript (step %d) before it compares it (step %d)", script, run)
	}
	if at := tmuxAt(drift); at < 0 || at > script {
		t.Errorf("drift-macos must install tmux (step %d) before it writes the transcript (step %d)", at, script)
	}
	// publish downloads every tape-* artifact, so on a tag run it must wait for
	// the macOS render too, or the C3 media is missing from the release.
	needs := map[string]bool{}
	switch n := tapesJobNamed(t, w, "publish").Needs.(type) {
	case string:
		needs[n] = true
	case []any:
		for _, v := range n {
			if name, ok := v.(string); ok {
				needs[name] = true
			}
		}
	}
	for _, want := range []string{"render", "render-macos"} {
		if !needs[want] {
			t.Errorf("the publish job needs %v, want it to wait for %s as well", slices.Sorted(maps.Keys(needs)), want)
		}
	}
}

// The M3 tape (read and type into a running agent's pane) is rendered and
// compared beside E1, so the matrix of both jobs names it.
func TestTapesRenderTheM3Tape(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	for _, job := range []string{"render", "drift"} {
		got := tapesJobNamed(t, w, job).Strategy.Matrix.Tape
		if !slices.Contains(got, "m3") || !slices.Contains(got, "e1") {
			t.Errorf("the %s job covers tapes %v, want both e1 and m3", job, got)
		}
	}
}

// The E2 tape (a killed worker replaced, a scribe read and typed into) is
// rendered and compared beside E1 and M3.
func TestTapesRenderTheE2Tape(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	for _, job := range []string{"render", "drift"} {
		got := tapesJobNamed(t, w, job).Strategy.Matrix.Tape
		if !slices.Contains(got, "e2") {
			t.Errorf("the %s job covers tapes %v, want e2 as well", job, got)
		}
	}
}

// The C1 tape (a question and its answer through the director-mcp shim on a
// scratch bus) is rendered and compared beside the others.
func TestTapesRenderTheC1Tape(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	for _, job := range []string{"render", "drift"} {
		got := tapesJobNamed(t, w, job).Strategy.Matrix.Tape
		if !slices.Contains(got, "c1") {
			t.Errorf("the %s job covers tapes %v, want c1 as well", job, got)
		}
	}
}

// runsWhenNeedFails reports whether a job still runs when the job it names
// fails, read from the job graph: a job whose needs hold the failed job and
// whose if has no status function (success is the implied one) is skipped, and
// a job that does not need it, or has failure(), always() or !cancelled() in
// its if, runs.
func runsWhenNeedFails(job tapesJob, failed string) bool {
	var needs []string
	switch n := job.Needs.(type) {
	case string:
		needs = []string{n}
	case []any:
		for _, v := range n {
			if name, ok := v.(string); ok {
				needs = append(needs, name)
			}
		}
	}
	if !slices.Contains(needs, failed) {
		return true
	}
	for _, fn := range []string{"always()", "failure()", "!cancelled()"} {
		if strings.Contains(job.If, fn) {
			return true
		}
	}
	return false
}

// A drift job that fails (the hero transcript tests, or any tape's) must stop
// the publish: publish adds the media to a release, and the drift step is
// blocking so that media that no longer matches its transcript is not
// published (review of marvel#1809).
func TestTapesPublishSkipsWhenADriftJobFails(t *testing.T) {
	w, _ := loadTapes(t)
	publish := tapesJobNamed(t, w, "publish")
	for _, drift := range []string{"drift", "drift-macos"} {
		if runsWhenNeedFails(publish, drift) {
			t.Errorf("publish still runs when %s fails: its needs are %v and its if is %q", drift, publish.Needs, publish.If)
		}
	}
	// The control: the reader sees the render jobs, which publish already needs.
	for _, render := range []string{"render", "render-macos"} {
		if runsWhenNeedFails(publish, render) {
			t.Errorf("publish runs when %s fails, and it needs it", render)
		}
	}
}

func TestRunsWhenNeedFailsReadsTheJobGraph(t *testing.T) {
	cases := []struct {
		name string
		job  tapesJob
		want bool
	}{
		{"needs the failed job, no status function", tapesJob{Needs: []any{"a", "b"}, If: publishIf}, false},
		{"needs it as a single string", tapesJob{Needs: "a"}, false},
		{"does not need it", tapesJob{Needs: []any{"b"}}, true},
		{"needs it with always()", tapesJob{Needs: []any{"a"}, If: "always() && " + publishIf}, true},
		{"needs it with failure()", tapesJob{Needs: []any{"a"}, If: "failure()"}, true},
		{"needs it with !cancelled()", tapesJob{Needs: []any{"a"}, If: "!cancelled()"}, true},
	}
	for _, c := range cases {
		if got := runsWhenNeedFails(c.job, "a"); got != c.want {
			t.Errorf("%s: runs = %v, want %v", c.name, got, c.want)
		}
	}
}
