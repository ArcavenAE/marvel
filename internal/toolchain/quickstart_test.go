package toolchain

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const quickstartScript = "quickstart-smoke.sh"

// fakeMarvel stands for an installed marvel. It keeps the generation of the
// demo's two sessions in a file and logs every call. FAKE_MODE breaks one step.
const fakeMarvel = `#!/bin/bash
echo "$*" >> "$FAKE_LOG"
case "$1 $2" in
"daemon ") [[ "$FAKE_MODE" == daemon-dies ]] && exit 1
  echo $$ > "$FAKE_STATE.daemon"; while [[ ! -e "$FAKE_STATE.stop" ]]; do sleep 0.1; ((SECONDS < 60)) || exit 1; done ;;
"example ") echo demo ;;
"example demo") echo '[workspace]' ;;
"work "*) [[ "$FAKE_MODE" == work-fails ]] && exit 1
  echo 1 > "$FAKE_STATE" ;;
"shift "*) [[ "$FAKE_MODE" == shift-noop ]] || echo 2 > "$FAKE_STATE" ;;
"get sessions")
  g=$(cat "$FAKE_STATE" 2>/dev/null) || { echo '[]'; exit 0; }
  state=running; [[ "$FAKE_MODE" == never-runs ]] && state=pending
  one="{\"Workspace\":\"demo\",\"Team\":\"squad\",\"Generation\":$g,\"State\":\"$state\"}"
  if [[ "$FAKE_MODE" == one-session ]]; then echo "[$one]"; else echo "[$one,$one]"; fi ;;
"stop --teardown") [[ "$FAKE_MODE" == stop-fails ]] && exit 1
  [[ "$FAKE_MODE" == daemon-stays ]] || : > "$FAKE_STATE.stop" ;;
*) exit 2 ;;
esac
`

// runQuickstart runs the script against the fake and returns whether it passed,
// its output and the calls it made.
func runQuickstart(t *testing.T, mode string) (bool, string, []string) {
	t.Helper()
	bin, state := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "marvel"), []byte(fakeMarvel), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", quickstartScript))
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(state, "calls")
	cmd := exec.Command(script, bin)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "QUICKSTART_WAIT=5",
		"FAKE_MODE=" + mode, "FAKE_LOG=" + log, "FAKE_STATE=" + filepath.Join(state, "gen"),
	}
	out, err := cmd.CombinedOutput()
	calls, _ := os.ReadFile(log)
	return err == nil, string(out), strings.Split(strings.TrimSpace(string(calls)), "\n")
}

// readmeQuickstart returns the marvel commands of the README's Quick Start
// block, without redirections, backgrounding or the watch flag.
func readmeQuickstart(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "\n## Quick Start\n\n```sh\n")
	if !ok {
		t.Fatal("README.md has no Quick Start block")
	}
	block, _, _ := strings.Cut(rest, "```")
	var cmds []string
	for _, line := range strings.Split(block, "\n") {
		words, ok := strings.CutPrefix(line, "marvel ")
		if !ok {
			continue
		}
		words, _, _ = strings.Cut(words, " >")
		words = strings.TrimSuffix(strings.TrimSuffix(words, " &"), " -w")
		cmds = append(cmds, words)
	}
	return cmds
}

// The script runs every command the README tells a new user to run.
func TestQuickstartRunsTheReadmeCommands(t *testing.T) {
	t.Parallel()
	passed, out, calls := runQuickstart(t, "")
	if !passed {
		t.Fatalf("the script failed against a working marvel\n%s", out)
	}
	want := readmeQuickstart(t)
	if len(want) < 6 {
		t.Fatalf("README Quick Start has %d marvel commands %q; the test reads it wrong", len(want), want)
	}
	for _, w := range want {
		found := false
		for _, c := range calls {
			found = found || c == w || strings.HasPrefix(c, w+" ")
		}
		if !found {
			t.Errorf("the script never ran `marvel %s`; it ran %q", w, calls)
		}
	}
}

// A step that does not do what the README says fails the run: exit codes alone
// would pass a marvel that started nothing.
func TestQuickstartFailsWhenAStepDoesNothing(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{
		"daemon-dies":  "daemon",
		"work-fails":   "marvel work",
		"never-runs":   "2 running sessions",
		"one-session":  "2 running sessions",
		"shift-noop":   "after the shift",
		"stop-fails":   "marvel stop",
		"daemon-stays": "still running",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			passed, out, _ := runQuickstart(t, mode)
			if passed || !strings.Contains(out, "quickstart-smoke:") || !strings.Contains(out, want) {
				t.Errorf("passed = %v; want a failure naming %q\n%s", passed, want, out)
			}
		})
	}
}

// quickstart.yml builds the snapshot on a pull request and runs the script on
// what it built, with nothing that lets a failure pass.
func TestQuickstartWorkflowRunsTheSnapshot(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "quickstart.yml"))
	if err != nil {
		t.Fatalf("no quickstart workflow: %v", err)
	}
	var wf struct {
		On   map[string]any            `yaml:"on"`
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	if _, ok := wf.On["pull_request"]; !ok {
		t.Error("quickstart.yml does not run on a pull request")
	}
	job, ok := wf.Jobs["quickstart"]
	if !ok {
		t.Fatal("quickstart.yml has no quickstart job")
	}
	if job["if"] != nil || job["continue-on-error"] != nil {
		t.Errorf("the job has if = %v, continue-on-error = %v; want neither", job["if"], job["continue-on-error"])
	}
	var built, ran bool
	steps, _ := job["steps"].([]any)
	for _, each := range steps {
		step, _ := each.(map[string]any)
		with, _ := step["with"].(map[string]any)
		built = built || with["args"] == "release --snapshot --clean"
		run, _ := step["run"].(string)
		if strings.Contains(run, "scripts/"+quickstartScript) {
			ran = built && step["if"] == nil && step["continue-on-error"] == nil && !strings.Contains(run, "|| ")
		}
	}
	if !built || !ran {
		t.Errorf("snapshot built = %v, script run on it = %v; want both", built, ran)
	}
}
