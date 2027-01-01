package toolchain

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
  # No daemon, no answer.
  [[ "$FAKE_MODE" == daemon-dies ]] && exit 1
  g=$(cat "$FAKE_STATE" 2>/dev/null) || { echo '[]'; exit 0; }
  echo x >> "$FAKE_STATE.polls"
  state=running; [[ "$FAKE_MODE" == never-runs ]] && state=pending
  [[ "$FAKE_MODE" == shift-leaves-pending && $g == 2 ]] && state=pending
  # slow-start answers running only from the fourth look on.
  [[ "$FAKE_MODE" == slow-start ]] && (($(wc -l < "$FAKE_STATE.polls") < 4)) && state=pending
  ws=demo; [[ "$FAKE_MODE" == another-workspace ]] && ws=other
  s() { echo "{\"Workspace\":\"$ws\",\"Team\":\"squad\",\"Generation\":$1,\"State\":\"$state\"}"; }
  case "$FAKE_MODE" in
  one-session) echo "[$(s $g)]" ;;
  shift-keeps-old) if [[ $g == 2 ]]; then echo "[$(s 1),$(s 2),$(s 2)]"; else echo "[$(s $g),$(s $g)]"; fi ;;
  *) echo "[$(s $g),$(s $g)]" ;;
  esac ;;
"stop --teardown") [[ "$FAKE_MODE" == stop-fails ]] && exit 1
  [[ "$FAKE_MODE" == daemon-stays ]] || : > "$FAKE_STATE.stop" ;;
*) exit 2 ;;
esac
`

// daemonGone reports whether the fake daemon the last run started has exited.
func daemonGone(t *testing.T, state string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(state, "gen.daemon"))
	if err != nil {
		return true
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("daemon pid %q: %v", raw, err)
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// runQuickstart runs the script against the fake and returns whether it passed,
// its output and the calls it made.
func runQuickstart(t *testing.T, mode string) (bool, string, []string) {
	t.Helper()
	passed, out, calls, _ := runQuickstartIn(t, mode)
	return passed, out, calls
}

func runQuickstartIn(t *testing.T, mode string) (bool, string, []string, string) {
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
	return err == nil, string(out), strings.Split(strings.TrimSpace(string(calls)), "\n"), state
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
		// Another workspace's sessions are not the demo's.
		"another-workspace":    "2 running sessions",
		"shift-leaves-pending": "after the shift",
		"shift-keeps-old":      "after the shift",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			passed, out, _, state := runQuickstartIn(t, mode)
			// A failed run leaves no daemon behind.
			if !daemonGone(t, state) {
				t.Errorf("the daemon the script started is still running\n%s", out)
			}
			if passed || !strings.Contains(out, "quickstart-smoke:") || !strings.Contains(out, want) {
				t.Errorf("passed = %v; want a failure naming %q\n%s", passed, want, out)
			}
		})
	}
}

// A session that takes a while to start is waited for, not judged at once.
func TestQuickstartWaitsForSlowSessions(t *testing.T) {
	t.Parallel()
	if passed, out, _ := runQuickstart(t, "slow-start"); !passed {
		t.Errorf("the script did not wait for the sessions\n%s", out)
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
	// No paths or branches filter: every pull request runs it.
	if filter, ok := wf.On["pull_request"]; !ok || filter != nil {
		t.Errorf("pull_request = %v (present %v); want it present with no filter", filter, ok)
	}
	job, ok := wf.Jobs["quickstart"]
	if !ok {
		t.Fatal("quickstart.yml has no quickstart job")
	}
	for _, key := range []string{"if", "needs", "continue-on-error"} {
		if job[key] != nil {
			t.Errorf("the job has %s = %v; want none", key, job[key])
		}
	}
	var built, ran bool
	steps, _ := job["steps"].([]any)
	for _, each := range steps {
		step, _ := each.(map[string]any)
		if step["if"] != nil || step["continue-on-error"] != nil {
			t.Errorf("step %v has an if or continue-on-error", step["name"])
		}
		with, _ := step["with"].(map[string]any)
		built = built || with["args"] == "release --snapshot --clean"
		run, _ := step["run"].(string)
		if strings.Contains(run, quickstartScript) {
			// The whole step: what the snapshot built is what is run.
			const want = `set -euo pipefail
mkdir -p "$RUNNER_TEMP/snapshot"
tar xzf dist/marvel_*_linux_amd64.tar.gz -C "$RUNNER_TEMP/snapshot"
scripts/quickstart-smoke.sh "$RUNNER_TEMP/snapshot"`
			if strings.TrimSpace(run) != want {
				t.Errorf("the script's step runs\n%s\nwant\n%s", run, want)
			}
			ran = built
		}
	}
	if !built || !ran {
		t.Errorf("snapshot built = %v, script run on it = %v; want both", built, ran)
	}
}
