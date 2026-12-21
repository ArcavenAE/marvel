package main

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The hero tape (docs/media/hero.tape) is the README's recording: a team of
// simulator sessions in a watch view, one session killed and replaced, then the
// team shifted to a new generation. It renders and publishes like the other
// tapes, so these tests hold what they hold: media under out/, the commands
// shown in order, a committed transcript written by scripts/hero-transcript.sh
// that runs the same commands, and a place in the Tapes workflow's lists. The
// readers are e1_tape_test.go's.

const (
	heroKilled = "demo/crew-worker-g1-1"
	heroTeam   = "demo/crew"
)

// heroBeats are the marvel commands the viewer sees typed, in order. The
// daemon and the clears are typed hidden; the watch view's own command is typed
// shown, after the first Show.
var heroBeats = []string{
	"marvel work examples/tour.toml",
	"marvel kill " + heroKilled,
	"marvel shift " + heroTeam,
}

// heroSnapshot is the command the transcript uses to show the watch view at a
// moment: the same listing and columns as the tape's watch pane.
const heroSnapshot = "marvel get sessions --columns role,generation,name,state,health,context,age"

func TestHeroTapeWritesOnlyIgnoredMedia(t *testing.T) {
	outputs := 0
	var mp4, gif bool
	for _, line := range strings.Split(readE1File(t, "hero.tape"), "\n") {
		target, ok := strings.CutPrefix(strings.TrimSpace(line), "Output ")
		if !ok {
			continue
		}
		outputs++
		target = strings.Trim(strings.TrimSpace(target), "\"'`")
		if ext := path.Ext(target); ext == ".txt" || ext == ".ascii" {
			t.Errorf("hero.tape declares the text output %q; the transcript is written by scripts/hero-transcript.sh", target)
		}
		if !strings.HasPrefix(target, "out/") {
			t.Errorf("hero.tape writes %q; its media goes under out/", target)
		}
		mp4 = mp4 || target == "out/hero.mp4"
		gif = gif || target == "out/hero.gif"
	}
	if outputs == 0 {
		t.Error("hero.tape declares no Output, so a render records nothing")
	}
	if !mp4 || !gif {
		t.Errorf("hero.tape must write out/hero.mp4 (the workflow cuts its first frames from it) and out/hero.gif; mp4=%v gif=%v", mp4, gif)
	}
}

func TestHeroTapeShowsTheBeatsInOrder(t *testing.T) {
	shown := e1TapeCommands(readE1File(t, "hero.tape"))
	if !slices.Equal(shown, heroBeats) {
		t.Errorf("hero.tape shows %q, want %q", shown, heroBeats)
	}
}

// heroTypes splits the tape's Type lines into those typed behind Hide
// and those typed in view, each with its index among the tape's command lines,
// and returns the index of the first Show.
func heroTypes(tape string) (hidden, shown []heroType, firstShow int) {
	firstShow = -1
	hide := false
	i := 0
	for _, raw := range strings.Split(tape, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch {
		case line == "Hide":
			hide = true
		case line == "Show":
			hide = false
			if firstShow < 0 {
				firstShow = i
			}
		case strings.HasPrefix(line, "Type"):
			if hide {
				hidden = append(hidden, heroType{i, line})
			} else {
				shown = append(shown, heroType{i, line})
			}
		}
		i++
	}
	return hidden, shown, firstShow
}

type heroType struct {
	at   int
	line string
}

// The daemon's start is typed behind Hide, so no frame shows it. It refuses a
// MARVEL_ variable that is set, and runs under a HOME and a TMUX_TMPDIR that
// are each a fresh mktemp directory, as e2.tape does.
func TestHeroTapeStartsItsDaemonHiddenUnderAScratchHome(t *testing.T) {
	tape := readE1File(t, "hero.tape")
	hidden, shown, _ := heroTypes(tape)
	var setup []string
	for _, h := range hidden {
		setup = append(setup, h.line)
	}
	joined := strings.Join(setup, "\n")
	if !strings.Contains(joined, "marvel daemon") {
		t.Errorf("the hidden setup of hero.tape never starts the daemon")
	}
	for _, c := range []struct{ name, re string }{
		{"refuses a set MARVEL_ variable (grep for ^MARVEL_ and exit)", `grep[^\n]*\^MARVEL[^\n]*exit 1`},
		{"sets HOME to a fresh mktemp directory", `HOME="?\$\(mktemp -d [^)]*\)"?`},
		{"sets TMUX_TMPDIR to a fresh mktemp directory", `TMUX_TMPDIR="?\$\(mktemp -d [^)]*\)"?`},
	} {
		if !regexp.MustCompile(c.re).MatchString(joined) {
			t.Errorf("the hidden setup of hero.tape does not hold the line that %s", c.name)
		}
	}
	if regexp.MustCompile(`HOME="?\$HOME`).MatchString(joined) {
		t.Errorf("the hidden setup of hero.tape sets HOME to the caller's HOME")
	}
	for _, s := range shown {
		if strings.Contains(s.line, "marvel daemon") {
			t.Errorf("hero.tape types the daemon start in view: %s", s.line)
		}
	}
}

// The watch view is the tape's centre: a split pane that runs
// "marvel get sessions -w" with these columns, opened in view after the first
// Show. Opened before it, an attached split could never match the settle wait
// and its border would be ink in the first frames, which the workflow's
// first-frames check refuses. No exemption from that rule is given.
const heroWatchColumns = "--columns role,generation,name,state,health,context,age"

func TestHeroTapeOpensItsWatchViewAfterTheFirstShow(t *testing.T) {
	hidden, shown, firstShow := heroTypes(readE1File(t, "hero.tape"))
	if firstShow < 0 {
		t.Fatal("hero.tape has no Show")
	}
	found := false
	for _, s := range shown {
		if strings.Contains(s.line, "marvel get sessions -w") && strings.Contains(s.line, heroWatchColumns) {
			found = true
			if s.at < firstShow {
				t.Errorf("the watch view is typed before the first Show: %s", s.line)
			}
		}
	}
	if !found {
		t.Errorf("hero.tape types no watch view in view: a Type line holding \"marvel get sessions -w\" and %q", heroWatchColumns)
	}
	for _, h := range hidden {
		if h.at > firstShow {
			continue
		}
		for _, bad := range []string{"attach", "split-window", "new-session", "marvel get sessions -w"} {
			if strings.Contains(h.line, bad) {
				t.Errorf("hero.tape types %q behind Hide before its first Show, which leaves a screen the settle wait never matches: %s", bad, h.line)
			}
		}
	}
}

func TestHeroTranscriptShowsTheTapesCommandsInOrder(t *testing.T) {
	var got []string
	for _, c := range e1TranscriptCommands(readE1File(t, "hero.txt")) {
		if c != heroSnapshot {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, heroBeats) {
		t.Errorf("hero.txt runs %q besides its listings, want %q", got, heroBeats)
	}
}

func TestHeroTranscriptIsPlainASCIIWithNoHostPath(t *testing.T) {
	for i, line := range strings.Split(readE1File(t, "hero.txt"), "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("hero.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, root := range []string{"/Users/", "/home/", "/private/tmp/", "/var/folders/", "/tmp/"} {
			if strings.Contains(line, root) {
				t.Errorf("hero.txt line %d holds a %s path from the recording host", i+1, root)
				break
			}
		}
	}
}

// heroListings returns, for each listing in the transcript, the generation and
// name of every running session, as "<gen> <name>".
func heroListings(transcript string) [][]string {
	var out [][]string
	var cur []string
	in := false
	flush := func() {
		if in {
			out = append(out, cur)
		}
		in, cur = false, nil
	}
	for _, line := range strings.Split(transcript, "\n") {
		switch {
		case line == "$ "+heroSnapshot:
			flush()
			in = true
		case strings.HasPrefix(line, "$ ") || strings.HasPrefix(line, "# "):
			flush()
		case in:
			f := strings.Fields(line)
			for i, w := range f {
				if i > 0 && strings.HasPrefix(w, "crew-") && slices.Contains(f[i:], "running") {
					cur = append(cur, f[i-1]+" "+w)
				}
			}
		}
	}
	flush()
	return out
}

// The story: four sessions, one killed and replaced, then every session
// replaced by a generation-2 one.
func TestHeroTranscriptShowsTheKillAndTheShift(t *testing.T) {
	lists := heroListings(readE1File(t, "hero.txt"))
	if len(lists) != 3 {
		t.Fatalf("hero.txt holds %d session listings, want 3 (up, after the kill, after the shift)", len(lists))
	}
	up, killed, shifted := lists[0], lists[1], lists[2]
	if len(up) != 4 {
		t.Errorf("the first listing has %d running sessions, want 4 (three workers and a supervisor): %q", len(up), up)
	}
	name := strings.TrimPrefix(heroKilled, "demo/")
	if !slices.Contains(up, "1 "+name) {
		t.Errorf("the first listing does not hold %s: %q", name, up)
	}
	if slices.Contains(killed, "1 "+name) {
		t.Errorf("the second listing still holds the killed %s: %q", name, killed)
	}
	if len(killed) != 4 {
		t.Errorf("the second listing has %d running sessions, want 4 (the killed one replaced): %q", len(killed), killed)
	}
	if len(shifted) != 4 {
		t.Errorf("the third listing has %d running sessions, want 4: %q", len(shifted), shifted)
	}
	for _, s := range shifted {
		if !strings.HasPrefix(s, "2 ") {
			t.Errorf("the third listing holds %q, want every session at generation 2 after the shift", s)
		}
	}
}

// The script is what the drift job runs to write the transcript, so it must be
// runnable and well formed: executable, a bash script that stops on an error,
// and one bash parses. Its name does not start with TestHeroTranscript, so it
// cannot satisfy the drift step's pass marker for the transcript tests.
func TestHeroScriptIsExecutableAndParses(t *testing.T) {
	path := filepath.Join("..", "..", "scripts", "hero-transcript.sh")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("scripts/hero-transcript.sh is missing, and the workflow's drift job runs it: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("scripts/hero-transcript.sh is not executable (mode %v)", info.Mode())
	}
	text := heroScriptText(t)
	if !strings.HasPrefix(text, "#!/usr/bin/env bash\n") {
		t.Errorf("scripts/hero-transcript.sh does not start with a bash shebang: %q", strings.SplitN(text, "\n", 2)[0])
	}
	if !strings.Contains(text, "\nset -euo pipefail\n") {
		t.Error("scripts/hero-transcript.sh does not set -euo pipefail")
	}
	if out, err := exec.Command("bash", "-n", path).CombinedOutput(); err != nil {
		t.Errorf("bash -n scripts/hero-transcript.sh: %v\n%s", err, out)
	}
}

// The Tapes workflow renders the tape and reports its drift on ubuntu, and
// leaves the macOS lists to the tape that needs them.
func TestTapesWorkflowListsHeroOnUbuntuOnly(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tapes.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var lists [][]string
	re := regexp.MustCompile(`(?m)^\s+tape: \[([^\]]*)\]\s*$`)
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		var names []string
		for _, n := range strings.Split(m[1], ",") {
			names = append(names, strings.TrimSpace(n))
		}
		lists = append(lists, names)
	}
	if len(lists) != 4 {
		t.Fatalf("tapes.yml holds %d tape matrix lists, want 4 (render, drift, render-macos, drift-macos): %q", len(lists), lists)
	}
	for i, which := range []string{"render", "drift"} {
		if !slices.Contains(lists[i], "hero") {
			t.Errorf("the %s matrix of tapes.yml is %q, and it must list hero", which, lists[i])
		}
	}
	for i, which := range []string{"render-macos", "drift-macos"} {
		if !slices.Equal(lists[i+2], []string{"c3"}) {
			t.Errorf("the %s matrix of tapes.yml is %q, and it must stay [c3]", which, lists[i+2])
		}
	}
}

// The drift step is a structural check: the committed transcript must be what
// the tape's script produces, and the fresh file must pass the tape's own
// transcript tests (aae-orc rule diagnostic-not-gate.md: schema checks,
// linters, compilers and test suites may gate), so a faked transcript does not
// publish. The step reads like the render job's own frame check: a -run built
// from the tape name, -v into a log, and a grep of that log for a pass marker,
// since `go test -run <a name nothing matches>` prints "no tests to run" and
// exits 0. The byte-for-byte diff against the committed copy stays a report.

// driftJobIf is the condition the drift job has today. A different one, such as
// `false`, would skip the job and so skip the check.
const driftJobIf = "inputs.transcript == ''"

type tapesStep struct {
	Name            string `yaml:"name"`
	If              string `yaml:"if"`
	Run             string `yaml:"run"`
	ContinueOnError any    `yaml:"continue-on-error"`
}

type tapesJob struct {
	If              string      `yaml:"if"`
	ContinueOnError any         `yaml:"continue-on-error"`
	Steps           []tapesStep `yaml:"steps"`
}

// driftStep returns the step of the drift job that runs the transcript script,
// parsed from the workflow as YAML, so a pinned line cannot sit in a comment,
// an `if: false` step or a heredoc.
func driftStep(t *testing.T) (tapesJob, tapesStep) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tapes.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]tapesJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("tapes.yml does not parse: %v", err)
	}
	job, ok := wf.Jobs["drift"]
	if !ok {
		t.Fatal("tapes.yml has no drift job")
	}
	for _, s := range job.Steps {
		if strings.Contains(s.Run, `"scripts/${TAPE}-transcript.sh"`) {
			return job, s
		}
	}
	t.Fatal("no step of the drift job runs scripts/${TAPE}-transcript.sh")
	return job, tapesStep{}
}

// driftStepProblems names what is missing from the step. The order it holds is
// copy aside, empty, script, tests, pass marker.
func driftStepProblems(job tapesJob, s tapesStep) []string {
	var p []string
	if job.If != driftJobIf {
		p = append(p, "the drift job's if is `"+job.If+"`, and it must be `"+driftJobIf+"`, so the job runs on a normal run and is skipped on a bootstrap run only")
	}
	if s.If != "" && s.If != "true" {
		p = append(p, "the step runs only under `if: "+s.If+"`")
	}
	if job.ContinueOnError != nil || s.ContinueOnError != nil {
		p = append(p, "continue-on-error is set, so a failed step does not fail the job")
	}
	run := s.Run
	if strings.Contains(run, "<<") {
		p = append(p, "the step holds a heredoc, where a pinned line can sit as text and never run")
	}
	if !strings.Contains(run, "set -euo pipefail") {
		p = append(p, "the step does not run under set -euo pipefail")
	}
	idx := func(re string) int {
		loc := regexp.MustCompile(re).FindStringIndex(run)
		if loc == nil {
			return -1
		}
		return loc[0]
	}
	cp := idx(`(?m)^\s*cp "docs/media/\$\{TAPE\}\.txt" "\$\{RUNNER_TEMP\}/\$\{TAPE\}\.txt"`)
	empty := idx(`(?m)^\s*(:\s*>|truncate -s 0|>)\s*"?docs/media/\$\{TAPE\}\.txt"?\s*$`)
	script := idx(`(?m)^\s*"scripts/\$\{TAPE\}-transcript\.sh"`)
	// The tape name is capitalised without ${TAPE^}, which is bash 4 syntax:
	// macOS runs bash 3.2, and the drift step is run there by the toolchain tests.
	// So the -run is built from a variable the step sets, as ${name} below.
	if regexp.MustCompile(`\$\{[A-Za-z_]+(\^\^?|,,?)\}`).MatchString(run) {
		p = append(p, "the step uses a bash 4 case modifier such as ${TAPE^}, which bash 3.2 on macOS cannot run (bad substitution)")
	}
	nameRe := regexp.MustCompile(`(?m)^\s*go test \./cmd/marvel -run "\^Test\$\{([A-Za-z_]+)\}Transcript[^"]*"[^\n]*`)
	name := ""
	if m := nameRe.FindStringSubmatch(run); m != nil {
		name = m[1]
	}
	test := idx(nameRe.String())
	def := -1
	pass := -1
	if name != "" && name != "TAPE" {
		def = idx(`(?m)^\s*` + regexp.QuoteMeta(name) + `=\S`)
		pass = idx(`(?m)^\s*grep -q -- "--- PASS: Test\$\{` + regexp.QuoteMeta(name) + `\}Transcript`)
	}
	fail := idx(`(?m)^\s*if grep -q -- '--- FAIL' [^;\n]*; then exit 1; fi\s*$`)
	switch {
	case cp < 0 || script < 0:
		p = append(p, "the step no longer copies the committed transcript aside and runs the script, which this test reads")
	case empty < cp || empty > script:
		p = append(p, "the step must empty docs/media/${TAPE}.txt after the copy-aside and before the script, so a script that writes nothing shows as drift")
	}
	if test < 0 || test < script {
		p = append(p, `the step must run go test ./cmd/marvel -run "^Test${name}Transcript..." after the script, with ${name} the tape name capitalised by a variable the step sets, since a pattern that matches no test exits 0`)
	} else {
		if def < 0 || def > test {
			p = append(p, "the step must set "+name+" (the capitalised tape name, for example with tr) before the go test line")
		}
		line := nameRe.FindString(run)
		for _, want := range []string{" -v", "-count=1", ">"} {
			if !strings.Contains(line, want) {
				p = append(p, "the go test line lacks "+strings.TrimSpace(want)+" (-v and a log are what the pass marker is read from)")
			}
		}
		for _, bad := range []string{"|| true", "|| :", "||true"} {
			if strings.Contains(line, bad) {
				p = append(p, "the go test line cannot fail the step: "+bad)
			}
		}
	}
	if pass < 0 || pass < test {
		p = append(p, "the step must grep the log of the tests for \"--- PASS: Test${name}Transcript\" in double quotes, with the same ${name} as the go test line, since in single quotes the name never expands and the step fails on every run")
	}
	if fail < 0 || fail < test {
		p = append(p, "the step must fail when the log holds `--- FAIL`, written `if grep -q -- '--- FAIL' \"${log}\"; then exit 1; fi`, since a `!` pipeline does not stop a shell run under set -e unless it is the last command and the drift report follows")
	}
	if test < 0 || !strings.Contains(run[test:], "GITHUB_STEP_SUMMARY") || strings.Index(run[test:], "GITHUB_STEP_SUMMARY") > strings.Index(run[test:], "--- PASS: Test") {
		p = append(p, "the log of the tests is not written to the run summary before the pass marker is read")
	}
	return p
}

func TestTapesDriftStepEmptiesTheTranscriptAndChecksTheFreshOne(t *testing.T) {
	job, step := driftStep(t)
	for _, p := range driftStepProblems(job, step) {
		t.Error(p)
	}
}

// The reader above is what stands between a faked transcript and a published
// one, so it is held to its claims: a step that does what the note asks passes,
// and each loose form, each of which exits 0 with nothing run, is named.
func TestTapesDriftStepReaderReadsWhatItClaims(t *testing.T) {
	good := `set -euo pipefail
cp "docs/media/${TAPE}.txt" "${RUNNER_TEMP}/${TAPE}.txt"
: > "docs/media/${TAPE}.txt"
"scripts/${TAPE}-transcript.sh"
log="${RUNNER_TEMP}/${TAPE}-transcript-tests.log"
name=$(printf '%s' "${TAPE}" | cut -c1 | tr '[:lower:]' '[:upper:]')${TAPE#?}
go test ./cmd/marvel -run "^Test${name}Transcript" -count=1 -v >"${log}" 2>&1 || { cat "${log}"; exit 1; }
cat "${log}" >>"${GITHUB_STEP_SUMMARY}"
grep -q -- "--- PASS: Test${name}Transcript" "${log}"
if grep -q -- '--- FAIL' "${log}"; then exit 1; fi
`
	cases := []struct {
		name string
		job  tapesJob
		step tapesStep
		want int // problems; -1 means at least one
	}{
		{"the step as the note asks", tapesJob{If: driftJobIf}, tapesStep{Run: good}, 0},
		{"a -run that matches no test", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, `"^Test${name}Transcript"`, `'^TestNoTranscript$'`, 1)}, -1},
		{"no pass marker", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, "grep -q -- \"--- PASS: Test${name}Transcript\" \"${log}\"\n", "", 1)}, -1},
		{"the bash 4 spelling ${TAPE^}", tapesJob{If: driftJobIf}, tapesStep{Run: strings.NewReplacer("${name}", "${TAPE^}", "name=$(printf '%s' \"${TAPE}\" | cut -c1 | tr '[:lower:]' '[:upper:]')${TAPE#?}\n", "").Replace(good)}, -1},
		{"a name that is never set", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, "name=$(printf '%s' \"${TAPE}\" | cut -c1 | tr '[:lower:]' '[:upper:]')${TAPE#?}\n", "", 1)}, -1},
		{"a pass marker for another name", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, "\"--- PASS: Test${name}Transcript\"", "\"--- PASS: Test${TAPE}Transcript\"", 1)}, -1},
		{"a pass marker in single quotes", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, "\"--- PASS: Test${name}Transcript\"", "'--- PASS: Test${name}Transcript'", 1)}, -1},
		{"a fail check that a set -e shell skips", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, "if grep -q -- '--- FAIL' \"${log}\"; then exit 1; fi\n", "! grep -q -- '--- FAIL' \"${log}\"\n", 1)}, -1},
		{"a job under if: false", tapesJob{If: "false"}, tapesStep{Run: good}, -1},
		{"a job with no if", tapesJob{}, tapesStep{Run: good}, -1},
		{"no fail check", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, "if grep -q -- '--- FAIL' \"${log}\"; then exit 1; fi\n", "", 1)}, -1},
		{"no emptying line", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, ": > \"docs/media/${TAPE}.txt\"\n", "", 1)}, -1},
		{"a step under if: false", tapesJob{If: driftJobIf}, tapesStep{If: "false", Run: good}, -1},
		{"a heredoc", tapesJob{If: driftJobIf}, tapesStep{Run: good + "cat <<EOF\nEOF\n"}, -1},
		{"continue-on-error on the job", tapesJob{If: driftJobIf, ContinueOnError: true}, tapesStep{Run: good}, -1},
		{"a test line that cannot fail", tapesJob{If: driftJobIf}, tapesStep{Run: strings.Replace(good, " || { cat \"${log}\"; exit 1; }", " || true", 1)}, -1},
	}
	for _, c := range cases {
		got := driftStepProblems(c.job, c.step)
		if (c.want == 0 && len(got) != 0) || (c.want < 0 && len(got) == 0) {
			t.Errorf("%s: %d problems %q, want %d", c.name, len(got), got, c.want)
		}
	}
}

// The script is the tape's own recording of what the commands print, so it
// must produce the transcript, and not copy one. A script that copies the file
// the step set aside (in RUNNER_TEMP) or reads the committed docs/media copy
// would write a transcript nobody recorded and pass every other check.
func heroScriptProblems(text string) []string {
	var p []string
	if strings.Contains(text, "RUNNER_TEMP") {
		p = append(p, "the script reads RUNNER_TEMP, where the drift step sets the committed copy aside")
	}
	write := regexp.MustCompile(`^\s*(cp|mv)\s+\S+\s+"?[^\s"]*docs/media/hero\.txt"?\s*$|>\s*"?[^\s"]*docs/media/hero\.txt"?`)
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") || !strings.Contains(line, "hero.txt") {
			continue
		}
		if !write.MatchString(line) {
			p = append(p, "line "+strconv.Itoa(i+1)+" names hero.txt other than as the file it writes: "+strings.TrimSpace(line))
		}
	}
	// A literal line that prints a command is not a call that runs it.
	literal := regexp.MustCompile(`^\s*(echo|printf)\s`)
	var calls []string
	for _, line := range strings.Split(text, "\n") {
		if !literal.MatchString(line) {
			calls = append(calls, line)
		}
	}
	text = strings.Join(calls, "\n")
	for _, want := range []struct{ re, what string }{
		{`marvel"?\s+daemon`, "starts a marvel daemon"},
		{`get sessions --columns role,generation,name,state,health,context,age`, "runs the snapshot listing the tape's watch pane shows"},
		{`kill ` + heroKilled, "kills " + heroKilled},
		{`shift ` + heroTeam, "shifts " + heroTeam},
		{`work (examples/)?tour\.toml`, "applies examples/tour.toml"},
	} {
		if !regexp.MustCompile(want.re).MatchString(text) {
			p = append(p, "the script never "+want.what)
		}
	}
	return p
}

func TestHeroTranscriptScriptRunsTheCommandsAndCopiesNothing(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "hero-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/hero-transcript.sh is missing: %v", err)
	}
	for _, p := range heroScriptProblems(string(data)) {
		t.Error(p)
	}
}

func TestHeroScriptReaderReadsWhatItClaims(t *testing.T) {
	good := `repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
(cd "$scratch/w" && exec "$scratch/bin/marvel" daemon --socket "$sock") &
m work examples/tour.toml
m get sessions --columns role,generation,name,state,health,context,age
m kill demo/crew-worker-g1-1
m shift demo/crew
cp "$out" "$repo/docs/media/hero.txt"
`
	cases := []struct {
		name string
		text string
		bad  bool
	}{
		{"a script that records the commands", good, false},
		{"a copy of the file the step set aside", good + "cp \"$RUNNER_TEMP/hero.txt\" \"$out\"\n", true},
		{"a copy of the committed file", good + "cp \"$repo/docs/media/hero.txt\" \"$out\"\n", true},
		{"a cat of the committed file", good + "cat docs/media/hero.txt > \"$out\"\n", true},
		{"no daemon", strings.Replace(good, "daemon", "version", 1), true},
		{"no snapshot listing", strings.Replace(good, "get sessions --columns role,generation,name,state,health,context,age", "get sessions", 1), true},
		{"no shift", strings.Replace(good, "m shift demo/crew\n", "", 1), true},
		{"a shift that is only a printed line", strings.Replace(good, "m shift demo/crew\n", "echo '$ marvel shift demo/crew'\n", 1), true},
		{"a kill that is only a printed line", strings.Replace(good, "m kill demo/crew-worker-g1-1\n", "printf '%s\\n' '$ marvel kill demo/crew-worker-g1-1'\n", 1), true},
	}
	for _, c := range cases {
		got := heroScriptProblems(c.text)
		if (c.bad && len(got) == 0) || (!c.bad && len(got) != 0) {
			t.Errorf("%s: %d problems %q, bad = %v", c.name, len(got), got, c.bad)
		}
	}
}
