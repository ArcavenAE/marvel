package toolchain

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// restructurePackages are the packages docs/design/code-restructure-plan.md
// moves code out of or into: Move 1 takes the client from internal/daemon to
// internal/daemonrpc, and Move 2 takes the bus supervisor lifecycle from
// internal/bus to internal/workload, with the restart schedule in
// internal/backoff. CI tests them only on Linux unless a macOS job runs them,
// so a move that behaves differently on darwin would merge green
// (aae-orc-xe1pw). Every entry exists on main; a package the restructure adds
// later joins this list in the PR that creates it.
var restructurePackages = []string{
	"internal/daemon",
	"internal/daemonrpc",
	"internal/bus",
	"internal/workload",
	"internal/backoff",
	"internal/team",
	"internal/session",
	"internal/api",
	"internal/tmux",
	"internal/tmux/tmuxtest",
	"internal/tmux/tmuxtest/fake",
}

// extraMacOSPackages are packages outside the restructure plan that the same
// macOS job runs because they carry darwin-only code and tests that no other
// job builds: internal/childproof reads a process's identity through
// sysctl on darwin, and its read_darwin_test.go runs nowhere else; and
// internal/procstat reads the process table through ps on darwin, and its
// table_darwin_test.go, including the test that starts a child with a
// rewritten argv[0], runs nowhere else; and internal/hostvitals reads the load
// averages through sysctl on darwin, and its read_darwin tests run nowhere else.
// internal/toolchain holds the tests that run the workflow steps' shell under
// the bash on PATH, which is bash 3.2 on macOS, so a bash 4 spelling in a step
// fails there and nowhere else; without this job it surfaces only in a
// developer's pre-push hook. They are held to the same gate as
// restructurePackages, but do not widen the plan's list, which stays the
// packages the plan moves code between.
var extraMacOSPackages = []string{
	"internal/childproof",
	"internal/procstat",
	"internal/hostvitals",
	"internal/toolchain",
}

// modulePath prefixes a package directory to give the import path the skip
// gate names.
const modulePath = "github.com/arcavenae/marvel"

// TestRestructurePackagesRunOnMacOS requires one macOS job to run every
// restructure package and every extraMacOSPackages entry, and to install the
// two tools whose absence makes those tests skip rather than run: tmux
// (internal/daemon) and nats-server (internal/bus). The nats-server version is the job's
// NATS_SERVER_VERSION, which TestNatsServerPinMatchesCI holds to the mise pin
// in every job.
func TestRestructurePackagesRunOnMacOS(t *testing.T) {
	t.Parallel()

	repo := filepath.Join("..", "..")
	want := slices.Concat(restructurePackages, extraMacOSPackages)
	for _, pkg := range want {
		if !hasTests(t, filepath.Join(repo, pkg)) {
			t.Fatalf("%s has no test files; the list is stale or the repo root is wrong", pkg)
		}
	}

	jobs, err := ciJobs(filepath.Join(repo, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if reasons := macOSGateReasons(jobs, want); len(reasons) > 0 {
		t.Errorf("no macOS job runs the packages %v with tmux and nats-server installed:\n  %s",
			want, strings.Join(reasons, "\n  "))
	}
}

// macOSGateReasons returns nothing when a job on macOSRunner tests pkgs under
// the skip gate with no macOSGaps, and otherwise why each macOS job falls short.
func macOSGateReasons(jobs map[string]ciJob, pkgs []string) []string {
	var reasons []string
	for _, name := range slices.Sorted(maps.Keys(jobs)) {
		job := jobs[name]
		if !macOSRunner(job.RunsOn) {
			continue
		}
		missing := macOSGaps(job, pkgs)
		if len(missing) == 0 {
			return nil
		}
		reasons = append(reasons, fmt.Sprintf("job %s: %s", name, strings.Join(missing, "; ")))
	}
	if len(reasons) == 0 {
		reasons = []string{"no job runs on macOS"}
	}
	return reasons
}

// macOSLabel is the runner the restructure packages are held to, pinned for
// the same reason as linuxLabels.
const macOSLabel = "macos-latest"

// macOSRunner reports whether a runs-on label is macOSLabel.
func macOSRunner(label string) bool { return label == macOSLabel }

// The runner labels are pinned, not matched by prefix: a self-hosted runner
// given a label such as ubuntu-self-hosted brings its own env and tools, which
// the guards cannot see (review 5599661990 on marvel#994).
func TestShippedCIPinsTheRunnerLabels(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// relabel sets the runs-on of the job under header to label.
	relabel := func(header, label string) string {
		i := strings.Index(text, header)
		if i < 0 || strings.Count(text, header) != 1 {
			t.Fatalf("ci.yml has %d copies of %q", strings.Count(text, header), header)
		}
		j := strings.Index(text[i:], "    runs-on: ")
		k := strings.Index(text[i+j:], "\n")
		if j < 0 || k < 0 {
			t.Fatalf("no runs-on under %q", header)
		}
		return text[:i+j] + "    runs-on: " + label + text[i+j+k:]
	}
	load := func(text string) map[string]ciJob {
		p := filepath.Join(t.TempDir(), "ci.yml")
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		jobs, err := ciJobs(p)
		if err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	for _, tc := range []struct {
		name         string
		text         string
		linux, macOS bool // whether each guard should pass
	}{
		{"the shipped labels", text, true, true},
		{"quality-gate on a self-hosted ubuntu label", relabel("  quality-gate:\n", "ubuntu-self-hosted"), false, true},
		{"quality-gate on another ubuntu image", relabel("  quality-gate:\n", "ubuntu-22.04"), false, true},
		{"quality-gate on the ubuntu 26 image", relabel("  quality-gate:\n", "ubuntu-26.04"), true, true},
		{"quality-gate on the ubuntu 26 image with a suffix", relabel("  quality-gate:\n", "ubuntu-26.04-self-hosted"), false, true},
		{"quality-gate on a prefix of the ubuntu 26 image", relabel("  quality-gate:\n", "ubuntu-26"), false, true},
		{"quality-gate on a third ubuntu image", relabel("  quality-gate:\n", "ubuntu-28.04"), false, true},
		{"restructure-macos on a self-hosted macos label", relabel("  restructure-macos:\n", "macos-self-hosted"), true, false},
		{"restructure-macos on another macos image", relabel("  restructure-macos:\n", "macos-14"), true, false},
	} {
		jobs := load(tc.text)
		if got := len(linuxGateGaps(jobs)) == 0; got != tc.linux {
			t.Errorf("%s: the Linux gate passes: %v, want %v (runs-on %q)", tc.name, got, tc.linux, jobs["quality-gate"].RunsOn)
		}
		if got := len(macOSGateReasons(jobs, restructurePackages)) == 0; got != tc.macOS {
			t.Errorf("%s: the macOS gate passes: %v, want %v (runs-on %q)", tc.name, got, tc.macOS, jobs["restructure-macos"].RunsOn)
		}
	}
}

func TestMacOSGaps(t *testing.T) {
	t.Parallel()
	installStep := ciJobStep{
		Env: map[string]string{"NATS_SERVER_VERSION": "v2.15.0"},
		Run: "brew install tmux\ngo install \"github.com/nats-io/nats-server/v2@${NATS_SERVER_VERSION}\"",
	}
	const stream = `"${RUNNER_TEMP}/restructure.json"`
	const testLine = "go test -json -count=1 -race ./internal/bus/... ./internal/daemon/... > " + stream
	const gate = "scripts/no-skips.sh " + stream + " " + modulePath + "/internal/bus " + modulePath + "/internal/daemon"
	gated := testLine + "\n" + gate
	job := func(steps ...ciJobStep) ciJob { return ciJob{Steps: steps} }
	run := func(r string) ciJobStep { return ciJobStep{Run: r} }
	withJob := func(j ciJob, f func(*ciJob)) ciJob { f(&j); return j }
	withStep := func(st ciJobStep, f func(*ciJobStep)) ciJobStep { f(&st); return st }
	good := job(installStep, run(gated))
	pkgs := []string{"internal/bus", "internal/daemon"}
	for _, tc := range []struct {
		name string
		job  ciJob
		gaps int
	}{
		{"all run under the gate, both installed", good, 0},
		{"one package missing from the test line", job(installStep, run(strings.Replace(testLine, " ./internal/daemon/...", "", 1)+"\n"+gate)), 1},
		{"one package missing from the gate", job(installStep, run(testLine+"\n"+strings.TrimSuffix(gate, " "+modulePath+"/internal/daemon"))), 1},
		{"a prefix is not the package", job(installStep, run(strings.Replace(gated, "./internal/bus/...", "./internal/busx/...", 1))), 1},
		{"named outside go test", job(installStep, run(strings.Replace(gated, "go test", "echo", 1))), 2},
		{"no -race", job(installStep, run(strings.Replace(gated, " -race", "", 1))), 2},
		{"no -json", job(installStep, run(strings.Replace(gated, " -json", "", 1))), 2},
		{"the test line ignores a failure", job(installStep, run(strings.Replace(testLine, " > ", " || true > ", 1)+"\n"+gate)), 2},
		{"the gate reads another file", job(installStep, run(testLine+"\n"+strings.Replace(gate, "restructure.json", "old.json", 1))), 2},
		{"no gate (the old -v line)", job(installStep, run("go test -v -count=1 -race ./internal/bus/... ./internal/daemon/...")), 2},
		{"the gate before the test line", job(installStep, run(gate+"\n"+testLine)), 2},
		{"the gate in another step", job(installStep, run(testLine), run(gate)), 2},
		// The reviewer's edits on #985 that passed the old guard. Each one either
		// moves the gate off the last command, which this guard reports, or
		// leaves it last, where it reads the stream: -run ^$, -skip . and -exec
		// /usr/bin/true leave no passing test, and set +e and shell: bash {0}
		// can no longer hide a failing one (TestNoSkipsGate). Before the gate
		// only set and a plain go test line may run, so an && on the test line,
		// a trap on EXIT or a function named after the gate is reported too.
		{"a command after the gate (shell: bash {0} with a later line)", job(installStep, run(gated+"\necho done")), 2},
		{"&& then a later line after the gate", job(installStep, run(testLine+" && echo ran\n"+gate+"\necho done")), 2},
		{"|| true after the gate", job(installStep, run(gated+" || true")), 2},
		{"; true after the gate", job(installStep, run(gated+"; true")), 2},
		{"set +e before the test line, the gate last", job(installStep, run("set +e\n"+gated)), 0},
		{"&& on the test line, the gate last", job(installStep, run(testLine+" && echo ran\n"+gate)), 2},
		{"a trap on EXIT before the test line", job(installStep, run("trap 'exit 0' EXIT\n"+gated)), 2},
		{"a function named after the gate", job(installStep, run("scripts/no-skips.sh() { return 0; }\n"+gated)), 2},
		{"-run ^$ on the test line, the gate last", job(installStep, run(strings.Replace(gated, "-count=1", "-count=1 -run ^$", 1))), 0},
		{"a test line continued with backslashes", job(installStep, run(strings.Replace(testLine, " ./internal/daemon/...", " \\\n  ./internal/daemon/...", 1)+"\n"+gate)), 0},
		{"no tmux", job(ciJobStep{
			Env: installStep.Env,
			Run: "go install \"github.com/nats-io/nats-server/v2@${NATS_SERVER_VERSION}\"",
		}, run(gated)), 1},
		{"the tmux install ignores a failure", job(withStep(installStep, func(st *ciJobStep) {
			st.Run = strings.Replace(st.Run, "brew install tmux", "brew install tmux || true", 1)
		}), run(gated)), 1},
		{"nats-server at a literal version", job(ciJobStep{
			Run: "brew install tmux\ngo install github.com/nats-io/nats-server/v2@v2.14.0",
		}, run(gated)), 1},
		{"the job has an if", withJob(good, func(j *ciJob) { j.If = "false" }), 1},
		{"the job continues on error", withJob(good, func(j *ciJob) { j.ContinueOnError = true }), 1},
		{"the job continues on an expression", withJob(good, func(j *ciJob) { j.ContinueOnError = "${{ matrix.experimental }}" }), 1},
		{"continue-on-error false on the job", withJob(good, func(j *ciJob) { j.ContinueOnError = false }), 0},
		{"continue-on-error \"false\" on the job", withJob(good, func(j *ciJob) { j.ContinueOnError = "false" }), 0},
		{"the test step has an if", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.If = "github.event_name == 'push'" })), 3},
		{"the test step continues on error", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.ContinueOnError = true })), 3},
		{"the install step continues on error", job(withStep(installStep, func(st *ciJobStep) { st.ContinueOnError = true }), run(gated)), 3},
		{"the test step's shell is true {0}", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.Shell = "true {0}" })), 3},
		{"the test step's shell is bash {0}", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.Shell = "bash {0}" })), 0},
		{"the install step's shell is true {0}", job(withStep(installStep, func(st *ciJobStep) { st.Shell = "true {0}" }), run(gated)), 3},
		{"the job's default shell is true {0}", withJob(good, func(j *ciJob) { j.Defaults.Run.Shell = "true {0}" }), 6},
		{"the test step sets SHELLOPTS", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.Env = map[string]string{"SHELLOPTS": "noexec"} })), 3},
		{"the install step sets BASH_ENV", job(withStep(installStep, func(st *ciJobStep) {
			st.Env = map[string]string{"NATS_SERVER_VERSION": "v2.15.0", "BASH_ENV": "scripts/exit0.sh"}
		}), run(gated)), 3},
		{"the job sets SHELLOPTS", withJob(good, func(j *ciJob) { j.Env = map[string]string{"SHELLOPTS": "noexec"} }), 6},
		{"the job sets BASHOPTS", withJob(good, func(j *ciJob) { j.Env = map[string]string{"BASHOPTS": "extdebug"} }), 6},
		{"the test step imports a go function", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.Env = map[string]string{"BASH_FUNC_go%%": "() { :; }"} })), 3},
		{"the test step sets PATH", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.Env = map[string]string{"PATH": "./fake:/usr/bin"} })), 3},
		{"the job sets PATH", withJob(good, func(j *ciJob) { j.Env = map[string]string{"PATH": "./fake:/usr/bin"} }), 6},
		{"the job sets a key the guard does not read", withJob(good, func(j *ciJob) { j.ExtraKeys = []string{"container"} }), 1},
		{"the test step sets a key the guard does not read", job(installStep, withStep(run(gated), func(st *ciJobStep) { st.ExtraKeys = []string{"working-directory"} })), 3},
		{"the install step sets a key the guard does not read", job(withStep(installStep, func(st *ciJobStep) { st.ExtraKeys = []string{"working-directory"} }), run(gated)), 3},
		{"the job sets HOMEBREW_NO_AUTO_UPDATE", withJob(good, func(j *ciJob) { j.Env = map[string]string{"HOMEBREW_NO_AUTO_UPDATE": "1"} }), 0},
		{"nothing", ciJob{}, 4},
	} {
		if got := macOSGaps(tc.job, pkgs); len(got) != tc.gaps {
			t.Errorf("%s: gaps = %q, want %d", tc.name, got, tc.gaps)
		}
	}
}

type ciJobStep struct {
	Name            string            `yaml:"name"`
	Uses            string            `yaml:"uses"`
	With            map[string]any    `yaml:"with"`
	Shell           string            `yaml:"shell"`
	If              string            `yaml:"if"`
	ContinueOnError any               `yaml:"continue-on-error"`
	Env             map[string]string `yaml:"env"`
	Run             string            `yaml:"run"`
	// ExtraKeys are the step's keys the guard does not read, from ciJobs.
	ExtraKeys []string `yaml:"-"`
}

type ciJob struct {
	RunsOn          string            `yaml:"runs-on"`
	If              string            `yaml:"if"`
	ContinueOnError any               `yaml:"continue-on-error"`
	Defaults        ciDefaults        `yaml:"defaults"`
	Env             map[string]string `yaml:"env"`
	Steps           []ciJobStep       `yaml:"steps"`
	// ExtraKeys are the job's keys the guard does not read, and any defaults
	// beyond run.shell on the job or the workflow, from ciJobs.
	ExtraKeys []string `yaml:"-"`
}

// ciDefaults is a workflow's or a job's defaults: block.
type ciDefaults struct {
	Run struct {
		Shell string `yaml:"shell"`
	} `yaml:"run"`
}

// A job without its own default shell takes the workflow's, so a workflow-level
// shell: true {0} reaches every step that names none.
func TestCIJobsTakesTheWorkflowDefaultShell(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ci.yml")
	wf := "defaults:\n  run:\n    shell: true {0}\njobs:\n  a:\n    steps: []\n  b:\n    defaults:\n      run:\n        shell: bash\n    steps: []\n"
	if err := os.WriteFile(path, []byte(wf), 0o600); err != nil {
		t.Fatal(err)
	}
	jobs, err := ciJobs(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := jobs["a"].Defaults.Run.Shell; got != "true {0}" {
		t.Errorf("job a default shell = %q, want the workflow's %q", got, "true {0}")
	}
	if got := jobs["b"].Defaults.Run.Shell; got != "bash" {
		t.Errorf("job b default shell = %q, want its own %q", got, "bash")
	}
}

// A workflow's env: reaches every job, merged by name with the job's own.
func TestCIJobsTakesTheWorkflowEnv(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ci.yml")
	wf := "env:\n  SHELLOPTS: noexec\njobs:\n  a:\n    steps: []\n  b:\n    env:\n      GOFLAGS: -mod=readonly\n    steps: []\n"
	if err := os.WriteFile(path, []byte(wf), 0o600); err != nil {
		t.Fatal(err)
	}
	jobs, err := ciJobs(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if got := jobs[name].Env["SHELLOPTS"]; got != "noexec" {
			t.Errorf("job %s SHELLOPTS = %q, want the workflow's %q", name, got, "noexec")
		}
	}
	if got := jobs["b"].Env["GOFLAGS"]; got != "-mod=readonly" {
		t.Errorf("job b GOFLAGS = %q, want its own", got)
	}
}

// The reviews' measurements on the shipped ci.yml: SHELLOPTS=noexec, or an
// imported BASH_FUNC_go%% that fakes go test, on the macOS test step, the
// Linux bus gate step, their jobs or the workflow made each step exit 0 while
// both guards passed. Each place must now be a gap, for those and for PATH.
func TestShippedCIRefusesShellEnv(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", ".github", "workflows", "ci.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	load := func(t *testing.T, text string) (ciJob, ciJob) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "ci.yml")
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		jobs, err := ciJobs(p)
		if err != nil {
			t.Fatal(err)
		}
		return jobs["quality-gate"], jobs["restructure-macos"]
	}
	linux, mac := load(t, string(data))
	if gaps := busGateGaps(linux); len(gaps) != 0 {
		t.Fatalf("the shipped Linux job has gaps before any change: %q", gaps)
	}
	if gaps := macOSGaps(mac, restructurePackages); len(gaps) != 0 {
		t.Fatalf("the shipped macOS job has gaps before any change: %q", gaps)
	}
	for _, env := range []struct{ name, value, yaml string }{
		{"SHELLOPTS", "noexec", "SHELLOPTS: noexec"},
		// The review's fake: an imported go function that prints a passing
		// test2json stream, so the gate reads one pass while no test ran.
		{"BASH_FUNC_go%%", "() { echo pass; }", `"BASH_FUNC_go%%": "() { echo pass; }"`},
		{"PATH", "./fake:/usr/bin", "PATH: ./fake:/usr/bin"},
	} {
		shippedRefuses(t, string(data), load, env.name, env.value, env.yaml)
	}
}

// shippedRefuses sets one env name at each place on the shipped ci.yml (the
// macOS test step, the Linux bus gate step, each job, and the workflow) and
// fails the test when either guard still passes.
func shippedRefuses(t *testing.T, data string, load func(*testing.T, string) (ciJob, ciJob), name, value, yamlLine string) {
	t.Helper()
	linux, mac := load(t, data)
	one := map[string]string{name: value}
	gateStep := func(job ciJob, gated func(string) bool) int {
		for i, st := range job.Steps {
			if gated(st.Run) {
				return i
			}
		}
		t.Fatal("no gate step")
		return -1
	}
	busGate := func(run string) bool { return busSkipsGated(run) }
	macGate := func(run string) bool { return len(gatedPackages(run, restructurePackages, true)) > 0 }

	l, m := linux, mac
	l.Env, m.Env = one, one
	if len(busGateGaps(l)) == 0 {
		t.Errorf("%s on the Linux job: the bus gate guard passes", name)
	}
	if len(macOSGaps(m, restructurePackages)) == 0 {
		t.Errorf("%s on the macOS job: the macOS guard passes", name)
	}
	l, m = linux, mac
	l.Steps, m.Steps = slices.Clone(linux.Steps), slices.Clone(mac.Steps)
	l.Steps[gateStep(l, busGate)].Env = one
	m.Steps[gateStep(m, macGate)].Env = one
	if len(busGateGaps(l)) == 0 {
		t.Errorf("%s on the Linux bus gate step: the bus gate guard passes", name)
	}
	if len(macOSGaps(m, restructurePackages)) == 0 {
		t.Errorf("%s on the macOS test step: the macOS guard passes", name)
	}
	l, m = load(t, "env:\n  "+yamlLine+"\n"+data)
	if l.Env[name] != value {
		t.Fatalf("the workflow env did not reach the Linux job as %s=%q: %q", name, value, l.Env)
	}
	if len(busGateGaps(l)) == 0 {
		t.Errorf("%s on the workflow: the bus gate guard passes", name)
	}
	if len(macOSGaps(m, restructurePackages)) == 0 {
		t.Errorf("%s on the workflow: the macOS guard passes", name)
	}
}

// ciJobs lists every key the guard does not read: job keys outside
// allowedJobKeys, step keys outside allowedStepKeys, and defaults other than
// run.shell on the job or the workflow.
func TestCIJobsListsKeysTheGuardDoesNotRead(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ci.yml")
	wf := `defaults:
  run:
    working-directory: internal
  other: x
jobs:
  a:
    runs-on: ubuntu-24.04
    container:
      image: ubuntu:24.04
    services:
      db:
        image: postgres
    timeout-minutes: 5
    defaults:
      run:
        shell: bash
        working-directory: internal
    steps:
      - name: one
        id: one
        working-directory: internal
        run: echo
      - name: two
        run: echo
  b:
    name: b
    runs-on: ubuntu-24.04
    if: github.event_name == 'push'
    continue-on-error: false
    env:
      NATS_SERVER_VERSION: v2.15.0
    defaults:
      run:
        shell: bash
    steps:
      - name: one
        uses: actions/checkout@v4
        with:
          persist-credentials: false
        env:
          NATS_SERVER_VERSION: v2.15.0
        if: always()
        continue-on-error: false
        shell: bash
        run: echo
`
	if err := os.WriteFile(path, []byte(wf), 0o600); err != nil {
		t.Fatal(err)
	}
	jobs, err := ciJobs(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"container", "defaults", "defaults.run.working-directory", "services", "timeout-minutes", "workflow defaults.other", "workflow defaults.run.working-directory"}
	if got := jobs["a"].ExtraKeys; !slices.Equal(got, want) {
		t.Errorf("job a ExtraKeys = %q, want %q", got, want)
	}
	if got := jobs["a"].Steps[0].ExtraKeys; !slices.Equal(got, []string{"id", "working-directory"}) {
		t.Errorf("job a step 0 ExtraKeys = %q, want [id working-directory]", got)
	}
	if got := jobs["a"].Steps[1].ExtraKeys; len(got) != 0 {
		t.Errorf("job a step 1 ExtraKeys = %q, want none", got)
	}
	// Only the keys ci.yml uses today are accepted, so even the keys the
	// guards judge themselves (if, continue-on-error, env, defaults on a job;
	// if, continue-on-error, shell on a step) fail closed.
	if got, want := jobs["b"].ExtraKeys, []string{"continue-on-error", "defaults", "env", "if", "workflow defaults.other", "workflow defaults.run.working-directory"}; !slices.Equal(got, want) {
		t.Errorf("job b ExtraKeys = %q, want %q", got, want)
	}
	if got, want := jobs["b"].Steps[0].ExtraKeys, []string{"continue-on-error", "if", "shell"}; !slices.Equal(got, want) {
		t.Errorf("job b step 0 ExtraKeys = %q, want %q", got, want)
	}
}

// The round 4 measurement on the shipped ci.yml: a container: block, with env
// or with --env in its options, set the step's environment where neither
// guard looked. Each key the guard does not read must now be a gap, on the
// job, on the gate step, and in defaults on the job or the workflow.
func TestShippedCIRefusesUnreadKeys(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	const linuxJob, macJob = "  quality-gate:\n", "  restructure-macos:\n"
	const linuxStep = "      - name: Fail if an internal/bus test skipped\n"
	const macStep = "      - name: Run the restructure packages' tests with the race detector\n"
	for _, anchor := range []string{linuxJob, macJob, linuxStep, macStep} {
		if strings.Count(text, anchor) != 1 {
			t.Fatalf("ci.yml has %d copies of %q; the test's anchors are stale", strings.Count(text, anchor), anchor)
		}
	}
	insert := func(anchor, lines string) string { return strings.Replace(text, anchor, anchor+lines, 1) }
	for _, tc := range []struct {
		name, text   string
		linux, macOS bool // which guard must report a gap
	}{
		{"container with env on the Linux job", insert(linuxJob, "    container:\n      image: ubuntu:24.04\n      env:\n        SHELLOPTS: noexec\n"), true, false},
		{"container options --env on the Linux job", insert(linuxJob, "    container:\n      image: ubuntu:24.04\n      options: --env SHELLOPTS=noexec\n"), true, false},
		{"container on the macOS job", insert(macJob, "    container:\n      image: ubuntu:24.04\n"), false, true},
		{"services on the Linux job", insert(linuxJob, "    services:\n      db:\n        image: postgres\n"), true, false},
		{"defaults working-directory on the Linux job", insert(linuxJob, "    defaults:\n      run:\n        working-directory: internal\n"), true, false},
		{"defaults working-directory on the workflow", "defaults:\n  run:\n    working-directory: internal\n" + text, true, true},
		{"working-directory on the Linux gate step", insert(linuxStep, "        working-directory: internal\n"), true, false},
		{"working-directory on the macOS test step", insert(macStep, "        working-directory: internal\n"), false, true},
	} {
		p := filepath.Join(t.TempDir(), "ci.yml")
		if err := os.WriteFile(p, []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
		jobs, err := ciJobs(p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := len(busGateGaps(jobs["quality-gate"])) > 0; got != tc.linux {
			t.Errorf("%s: the bus gate guard reports a gap: %v, want %v", tc.name, got, tc.linux)
		}
		if got := len(macOSGaps(jobs["restructure-macos"], restructurePackages)) > 0; got != tc.macOS {
			t.Errorf("%s: the macOS guard reports a gap: %v, want %v", tc.name, got, tc.macOS)
		}
	}
}

// The job and step keys the guards accept: only the ones ci.yml uses on the
// two gate jobs and their steps today. Every other key fails closed, even one
// the guards also judge (if, continue-on-error, defaults, shell), since a key
// the guard does not expect may change what the step runs: container: sets
// its environment and tools, working-directory: where it runs. A new key has
// to be added here, which puts it in front of a reviewer.
var (
	allowedJobKeys  = []string{"name", "runs-on", "steps"}
	allowedStepKeys = []string{"env", "name", "run", "uses", "with"}
)

// extraKeys returns m's keys that are not in allowed, sorted.
func extraKeys(m map[string]any, allowed []string) []string {
	var out []string
	for k := range m {
		if !slices.Contains(allowed, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// defaultsExtra returns every key of a defaults: block other than run.shell,
// named by its path, such as defaults.run.working-directory.
func defaultsExtra(d map[string]any) []string {
	var out []string
	for k, v := range d {
		if k != "run" {
			out = append(out, "defaults."+k)
			continue
		}
		run, _ := v.(map[string]any)
		for rk := range run {
			if rk != "shell" {
				out = append(out, "defaults.run."+rk)
			}
		}
	}
	slices.Sort(out)
	return out
}

// One case per refused key: each key ci.yml does not use today on the two gate
// jobs or their gate steps, inserted into the shipped file, is a gap for the
// guard of that job, and only for it.
func TestShippedCIRefusesEachUnusedKey(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	jobKeys := map[string]string{
		"concurrency":       "    concurrency: ci\n",
		"container":         "    container:\n      image: ubuntu:24.04\n",
		"continue-on-error": "    continue-on-error: false\n",
		"defaults":          "    defaults:\n      run:\n        shell: bash\n",
		"env":               "    env:\n      NATS_SERVER_VERSION: v2.15.0\n",
		"environment":       "    environment: ci\n",
		"if":                "    if: always()\n",
		"needs":             "    needs: []\n",
		"outputs":           "    outputs:\n      x: y\n",
		"permissions":       "    permissions:\n      contents: read\n",
		"services":          "    services:\n      db:\n        image: postgres\n",
		"strategy":          "    strategy:\n      matrix:\n        x: [1]\n",
		"timeout-minutes":   "    timeout-minutes: 30\n",
	}
	stepKeys := map[string]string{
		"continue-on-error": "        continue-on-error: false\n",
		"id":                "        id: gate\n",
		"if":                "        if: always()\n",
		"shell":             "        shell: bash\n",
		"timeout-minutes":   "        timeout-minutes: 30\n",
		"working-directory": "        working-directory: internal\n",
	}
	for _, place := range []struct {
		where, anchor string
		keys          map[string]string
		linux         bool
	}{
		{"the Linux job", "  quality-gate:\n", jobKeys, true},
		{"the macOS job", "  restructure-macos:\n", jobKeys, false},
		{"the Linux gate step", "      - name: Fail if an internal/bus test skipped\n", stepKeys, true},
		{"the macOS test step", "      - name: Run the restructure packages' tests with the race detector\n", stepKeys, false},
	} {
		if strings.Count(text, place.anchor) != 1 {
			t.Fatalf("ci.yml has %d copies of %q; the test's anchors are stale", strings.Count(text, place.anchor), place.anchor)
		}
		for _, key := range slices.Sorted(maps.Keys(place.keys)) {
			p := filepath.Join(t.TempDir(), "ci.yml")
			if err := os.WriteFile(p, []byte(strings.Replace(text, place.anchor, place.anchor+place.keys[key], 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			jobs, err := ciJobs(p)
			if err != nil {
				t.Fatalf("%s on %s: %v", key, place.where, err)
			}
			linux := len(busGateGaps(jobs["quality-gate"])) > 0
			macOS := len(macOSGaps(jobs["restructure-macos"], restructurePackages)) > 0
			if linux != place.linux || macOS == place.linux {
				t.Errorf("%s on %s: Linux guard gap %v, macOS guard gap %v; want only the %s guard", key, place.where, linux, macOS, map[bool]string{true: "Linux", false: "macOS"}[place.linux])
			}
		}
	}
}

func ciJobs(path string) (map[string]ciJob, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var wf struct {
		Defaults ciDefaults        `yaml:"defaults"`
		Env      map[string]string `yaml:"env"`
		Jobs     map[string]ciJob  `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var raw struct {
		Defaults map[string]any            `yaml:"defaults"`
		Jobs     map[string]map[string]any `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var wfExtra []string
	for _, k := range defaultsExtra(raw.Defaults) {
		wfExtra = append(wfExtra, "workflow "+k)
	}
	for name, job := range wf.Jobs {
		job.ExtraKeys = append(extraKeys(raw.Jobs[name], allowedJobKeys), wfExtra...)
		if d, ok := raw.Jobs[name]["defaults"].(map[string]any); ok {
			job.ExtraKeys = append(job.ExtraKeys, defaultsExtra(d)...)
		}
		slices.Sort(job.ExtraKeys)
		steps, _ := raw.Jobs[name]["steps"].([]any)
		for i, st := range steps {
			if m, ok := st.(map[string]any); ok && i < len(job.Steps) {
				job.Steps[i].ExtraKeys = extraKeys(m, allowedStepKeys)
			}
		}
		if job.Defaults.Run.Shell == "" {
			job.Defaults.Run.Shell = wf.Defaults.Run.Shell
		}
		// GitHub merges env by name, and the job's own value wins.
		env := maps.Clone(wf.Env)
		if env == nil {
			env = map[string]string{}
		}
		maps.Copy(env, job.Env)
		job.Env = env
		wf.Jobs[name] = job
	}
	return wf.Jobs, nil
}

// macOSGaps lists what the job lacks: each package no step tests under the
// skip gate, and each tool it does not install. A package counts when a step
// runs it with go test -json -race and ends with scripts/no-skips.sh on that
// stream, as gatedPackages reads it: a test that skips, fails or never runs
// then fails the step, whatever the shell does with go test's own status.
// nats-server counts only when installed at the step's NATS_SERVER_VERSION, so
// the version stays under the pin check.
//
// Only what can fail the job counts. A job that sets if, or a continue-on-error
// that is not false, is a gap, since it may never run or never go red. A step
// that sets either, sets a key outside allowedStepKeys (or a job outside
// allowedJobKeys), runs under a shell bashShell does not accept (its own or
// the job's default), or sets an env name shellEnv reports, is reported and read
// as absent, and an install line with || on it counts for nothing, since it
// can swallow the failure.
func macOSGaps(job ciJob, pkgs []string) []string {
	var gaps []string
	for _, why := range mayNotFail(job.If, job.ContinueOnError) {
		gaps = append(gaps, "the job sets "+why)
	}
	if len(job.ExtraKeys) > 0 {
		gaps = append(gaps, "the job sets "+strings.Join(job.ExtraKeys, " and ")+", which the guard does not read")
	}
	var lines []string
	gated := map[string]bool{}
	for i, step := range job.Steps {
		if whys := mayNotFail(step.If, step.ContinueOnError); len(whys) > 0 {
			gaps = append(gaps, fmt.Sprintf("step %d (%s) sets %s, so it is not counted", i, step.Name, strings.Join(whys, " and ")))
			continue
		}
		if sh := stepShell(job, step); !bashShell(sh) {
			gaps = append(gaps, fmt.Sprintf("step %d (%s) runs under shell %q, which may not run the script, so it is not counted", i, step.Name, sh))
			continue
		}
		if len(step.ExtraKeys) > 0 {
			gaps = append(gaps, fmt.Sprintf("step %d (%s) sets %s, which the guard does not read, so it is not counted", i, step.Name, strings.Join(step.ExtraKeys, " and ")))
			continue
		}
		if names := shellEnv(job, step); len(names) > 0 {
			gaps = append(gaps, fmt.Sprintf("step %d (%s) sets %s in its env, its job's or the workflow's, outside the allowed names %v, so it is not counted", i, step.Name, strings.Join(names, " and "), allowedEnv))
			continue
		}
		for _, pkg := range gatedPackages(step.Run, pkgs, true) {
			gated[pkg] = true
		}
		for _, line := range strings.Split(step.Run, "\n") {
			if strings.Contains(line, "||") {
				continue
			}
			lines = append(lines, line)
		}
	}
	natsLines := natsInstallLines(job)
	for _, pkg := range pkgs {
		if !gated[pkg] {
			gaps = append(gaps, "does not test ./"+pkg+" with go test -json -race and end that step with scripts/no-skips.sh on the stream")
		}
	}
	tmux := false
	for _, line := range lines {
		if strings.Contains(line, "brew install") && slices.Contains(strings.Fields(line), "tmux") {
			tmux = true
		}
	}
	nats := false
	for _, line := range natsLines {
		if slices.Contains(lines, line) {
			nats = true
		}
	}
	if !tmux {
		gaps = append(gaps, "does not brew install tmux")
	}
	if !nats {
		gaps = append(gaps, "does not go install nats-server at NATS_SERVER_VERSION")
	}
	return gaps
}

// mayNotFail names the keys that let a job or step skip or stay green: an if
// of any kind, and a continue-on-error that is not false.
func mayNotFail(cond string, continueOnError any) []string {
	var whys []string
	if strings.TrimSpace(cond) != "" {
		whys = append(whys, "if: "+cond)
	}
	switch v := continueOnError.(type) {
	case nil:
	case bool:
		if v {
			whys = append(whys, "continue-on-error: true")
		}
	case string:
		if strings.TrimSpace(v) != "false" {
			whys = append(whys, "continue-on-error: "+v)
		}
	default:
		whys = append(whys, fmt.Sprintf("continue-on-error: %v", v))
	}
	return whys
}

// natsInstallLines are the lines that go install nats-server at the step's
// NATS_SERVER_VERSION.
func natsInstallLines(job ciJob) []string {
	var out []string
	for _, step := range job.Steps {
		if _, ok := step.Env["NATS_SERVER_VERSION"]; !ok {
			continue
		}
		for _, line := range strings.Split(step.Run, "\n") {
			if strings.Contains(line, "go install") &&
				strings.Contains(line, "github.com/nats-io/nats-server/v2@${NATS_SERVER_VERSION}") {
				out = append(out, line)
			}
		}
	}
	return out
}

// hasTests reports whether dir holds a Go test file.
func hasTests(t *testing.T, dir string) bool {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	return len(matches) > 0
}

// macOSGoTestTimeout is the per-package test timeout the macOS restructure job
// passes to go test. The Go default is 10m. On a slow hosted runner the same
// job took two to three times its usual step times (setup, installs and tests
// alike), and internal/daemon and internal/bus ran into the 10m default with
// nothing hung. Twice the default leaves room for the worst slowdown measured
// (about 2.6 times a 285 to 348 s step, so under 15 minutes) while a hung test
// still fails the job, only later.
const macOSGoTestTimeout = "20m"

// restructureTimeoutGaps returns why the restructure-macos job's go test
// command does not set the go test timeout, or nothing when it does. It reads
// only that job's step run text, so a timeout on a go test line in another job
// does not count. -timeout 20m and -timeout=20m both pass, since go test takes
// either spelling; the command is read as fields, with a continued line
// joined, and comment lines skipped.
func restructureTimeoutGaps(path string) []string {
	jobs, err := ciJobs(path)
	if err != nil {
		return []string{err.Error()}
	}
	job, ok := jobs["restructure-macos"]
	if !ok {
		return []string{"ci.yml has no restructure-macos job"}
	}
	var gaps []string
	commands := 0
	for _, step := range job.Steps {
		var lines []string
		for _, line := range strings.Split(strings.ReplaceAll(step.Run, "\\\n", " "), "\n") {
			if l := strings.TrimSpace(line); !strings.HasPrefix(l, "#") {
				lines = append(lines, l)
			}
		}
		for _, l := range lines {
			f := strings.Fields(l)
			if len(f) < 2 || f[0] != "go" || f[1] != "test" {
				continue
			}
			commands++
			timeout := ""
			for i, w := range f {
				switch {
				case w == "-timeout" && i+1 < len(f):
					timeout = f[i+1]
				case strings.HasPrefix(w, "-timeout="):
					timeout = strings.TrimPrefix(w, "-timeout=")
				}
			}
			if timeout != macOSGoTestTimeout {
				gaps = append(gaps, fmt.Sprintf("the restructure-macos go test command %q has -timeout %q, want %s", l, timeout, macOSGoTestTimeout))
			}
		}
	}
	if commands == 0 {
		gaps = append(gaps, "the restructure-macos job runs no go test command")
	}
	return gaps
}

// TestMacOSRestructureTestLineSetsAGoTimeout holds the restructure job's
// go test line to an explicit -timeout, so a slow runner does not turn a
// healthy package into a timeout panic.
func TestMacOSRestructureTestLineSetsAGoTimeout(t *testing.T) {
	t.Parallel()
	ci := filepath.Join("..", "..", ".github", "workflows", "ci.yml")
	if gaps := restructureTimeoutGaps(ci); len(gaps) > 0 {
		t.Errorf("%s", strings.Join(gaps, "\n"))
	}
}

// TestMacOSTimeoutGuardReadsTheRestructureJobOnly mutates ci.yml and holds the
// guard to the restructure-macos job: a timeout on a go test line in another
// job must not satisfy it, and the equals spelling go accepts must.
func TestMacOSTimeoutGuardReadsTheRestructureJobOnly(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	const line = "go test -json -count=1 -race -timeout 20m \\\n"
	const next = "  goreleaser-check:\n"
	if strings.Count(text, line) != 1 || strings.Count(text, next) != 1 {
		t.Fatalf("ci.yml anchors are stale: %d copies of the test line, %d of the next job", strings.Count(text, line), strings.Count(text, next))
	}
	decoy := "  decoy:\n    runs-on: ubuntu-latest\n    steps:\n      - run: |\n          go test -json -count=1 -race -timeout 20m \\\n            ./x/...\n"
	for _, c := range []struct {
		name string
		text string
		gap  bool
	}{
		{"as committed", text, false},
		{"equals spelling", strings.Replace(text, line, "go test -json -count=1 -race -timeout=20m \\\n", 1), false},
		{"flag removed", strings.Replace(text, line, "go test -json -count=1 -race \\\n", 1), true},
		{"wrong value", strings.Replace(text, line, "go test -json -count=1 -race -timeout 10m \\\n", 1), true},
		{"flag removed, another job carries it", strings.Replace(strings.Replace(text, line, "go test -json -count=1 -race \\\n", 1), next, decoy+next, 1), true},
	} {
		p := filepath.Join(t.TempDir(), "ci.yml")
		if err := os.WriteFile(p, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := len(restructureTimeoutGaps(p)) > 0; got != c.gap {
			t.Errorf("%s: gap = %v, want %v (%v)", c.name, got, c.gap, restructureTimeoutGaps(p))
		}
	}
}
