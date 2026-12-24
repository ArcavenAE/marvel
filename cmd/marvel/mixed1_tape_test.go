package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// mixed1TypeLine is a Type line whose text is entered.
var mixed1TypeLine = regexp.MustCompile("^Type(?:@\\S+)? (?:\"(.*)\"|`(.*)`) Enter$")

const (
	mixed1Sup  = "mixed/crew-supervisor-g1-0"
	mixed1Seat = "mixed/crew-opencode-g1-0"
)

// mixed1Read returns a repo file, or "" after marking the test failed, so each
// check that follows fails with its own message.
func mixed1Read(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
	if err != nil {
		t.Errorf("the mixed1 reel needs %s: %v", filepath.Join(parts...), err)
	}
	return string(b)
}

// mixed1Shown returns the commands the tape types and enters in view: the Type
// lines between a Show and the next Hide. A Type line in view that cannot be
// read this way fails the test.
func mixed1Shown(t *testing.T) []string {
	t.Helper()
	var shown []string
	visible := false
	for i, line := range strings.Split(mixed1Read(t, "docs", "media", "mixed1.tape"), "\n") {
		switch line = strings.TrimSpace(line); {
		case line == "Show":
			visible = true
		case line == "Hide":
			visible = false
		case visible && strings.HasPrefix(line, "Type"):
			m := mixed1TypeLine.FindStringSubmatch(line)
			if m == nil {
				t.Errorf("mixed1.tape line %d is typed in view and is not `Type \"...\" Enter`: %s", i+1, line)
			} else if m[1]+m[2] != "clear" {
				shown = append(shown, m[1]+m[2])
			}
		}
	}
	return shown
}

// mixed1Index returns the first index of a shown command with the prefix, or -1.
func mixed1Index(shown []string, prefix string) int {
	return slices.IndexFunc(shown, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// A viewer must not take a simulated seat for a model.
func TestMixed1TapeSaysOnScreenThatTheHarnessesAreSimulated(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	said := slices.IndexFunc(shown, func(c string) bool { return strings.Contains(c, "SIMULATED") })
	if said < 0 || said > mixed1Index(shown, "marvel work ") {
		t.Errorf("no command before the first marvel work says SIMULATED; typed in view: %q", shown)
	}
}

// The reel shows one team, the same verbs reaching each seat, and marvel
// replacing a seat.
func TestMixed1TapeRunsTheBeatsInOrder(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	beats := []string{
		"marvel work ",
		"marvel get sessions",
		"marvel inject " + mixed1Sup + " ",
		"marvel capture " + mixed1Sup,
		"marvel inject " + mixed1Seat + " ",
		"marvel capture " + mixed1Seat,
		"marvel kill " + mixed1Seat,
		"marvel get sessions",
		"marvel inject " + mixed1Seat + " ",
		"marvel capture " + mixed1Seat,
	}
	next := 0
	for _, cmd := range shown {
		if next < len(beats) && strings.HasPrefix(cmd, beats[next]) {
			next++
		}
		if strings.HasPrefix(cmd, "marvel kill ") && cmd != "marvel kill "+mixed1Seat {
			t.Errorf("the tape runs %q; only %s is replaced", cmd, mixed1Seat)
		}
	}
	if next != len(beats) {
		t.Errorf("the tape does not run beat %d, %q, in order; typed in view: %q", next+1, beats[next], shown)
	}
}

func TestMixed1TapeRunsTheRealManifestThroughTheSwap(t *testing.T) {
	t.Parallel()
	mixed1Read(t, "examples", "mixed-team.toml")
	swap := regexp.MustCompile(`scripts/mixed1-swap\.sh +[^ ]*examples/mixed-team\.toml"? +([^ ;&|]+)`)
	out := ""
	for _, line := range strings.Split(mixed1Read(t, "docs", "media", "mixed1.tape"), "\n") {
		if m := swap.FindStringSubmatch(line); m != nil && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			out = strings.Trim(m[1], "\"'`")
		}
	}
	if out == "" {
		t.Error("the tape does not make its manifest with scripts/mixed1-swap.sh from examples/mixed-team.toml")
		return
	}
	shown := mixed1Shown(t)
	i := mixed1Index(shown, "marvel work ")
	if i < 0 || strings.Trim(strings.TrimPrefix(shown[i], "marvel work "), `"'`) != out {
		t.Errorf("marvel work does not use the swapped manifest %s; typed in view: %q", out, shown)
	}
}

var (
	mixed1Guard    = regexp.MustCompile(`^if env \| grep -qE? '\^\(?MARVEL_[^']*'; then .*\bexit 1; fi$`)
	mixed1Scratch  = regexp.MustCompile(`\b(\w+)="?\$\(mktemp -d`)
	mixed1Function = regexp.MustCompile(`^(\w+)\(\) *\{`)
	mixed1Marvel   = regexp.MustCompile(`\bmarvel `)
)

// mixed1GuardProblems reads the tape's command lines, comments dropped, and
// names each way it could reach a live fleet or leave its own daemon behind.
func mixed1GuardProblems(tape string) []string {
	var problems []string
	cmds := hiddenCommands(tape)
	// typed[i] is the text line i types and enters, or "".
	typed := make([]string, len(cmds))
	first, lastShow := -1, -1
	for i, c := range cmds {
		if m := mixed1TypeLine.FindStringSubmatch(c.text); m != nil {
			typed[i] = m[1] + m[2]
		} else if strings.HasPrefix(c.text, "Type") {
			// Unread, it could start anything: hidden or in view, refuse it.
			problems = append(problems, fmt.Sprintf("line %d is not `Type \"...\" Enter`: %s", c.line, c.text))
		}
		if first < 0 && strings.HasPrefix(c.text, "Type") {
			first = i
		}
		if c.text == "Show" {
			lastShow = i
		}
	}
	if first < 0 || !mixed1Guard.MatchString(typed[first]) {
		problems = append(problems, "the first typed line is not the MARVEL_ guard that exits 1")
	}

	scratch, home, tmux, marvel := "", -1, -1, -1
	for i, line := range typed {
		// scratch comes from an earlier line: bash expands a whole export
		// before it assigns any of it.
		if scratch != "" && strings.HasPrefix(line, "export ") {
			if home < 0 && strings.Contains(line, ` HOME="$`+scratch+`/`) {
				home = i
			}
			if tmux < 0 && strings.Contains(line, ` TMUX_TMPDIR="$`+scratch+`/`) {
				tmux = i
			}
		}
		if m := mixed1Scratch.FindStringSubmatch(line); m != nil && scratch == "" {
			scratch = m[1]
		}
		if marvel < 0 && mixed1Marvel.MatchString(line) {
			marvel = i
		}
	}
	for name, at := range map[string]int{"HOME": home, "TMUX_TMPDIR": tmux} {
		if at <= first || marvel < 0 || at >= marvel {
			problems = append(problems, "no scratch "+name+" is exported after the guard and before the first marvel command")
		}
	}

	// What the lines after the last Hide run, with a called function's body
	// standing for its name and a mere definition standing for nothing.
	bodies := map[string]string{}
	for _, line := range typed {
		if m := mixed1Function.FindStringSubmatch(line); m != nil {
			bodies[m[1]] = line
		}
	}
	hide := -1
	for i := lastShow + 1; lastShow >= 0 && i < len(cmds); i++ {
		if cmds[i].text == "Hide" {
			hide = i
			break
		}
	}
	var ran strings.Builder
	for i := hide + 1; hide >= 0 && i < len(cmds); i++ {
		if typed[i] == "" || mixed1Function.MatchString(typed[i]) {
			continue
		}
		name, _, _ := strings.Cut(typed[i], " ")
		if body, ok := bodies[name]; ok {
			ran.WriteString(body + "\n")
		} else {
			ran.WriteString(typed[i] + "\n")
		}
	}
	stop, kill := strings.Index(ran.String(), "marvel stop --teardown"), strings.LastIndex(ran.String(), "kill-server")
	if stop < 0 || kill < stop {
		problems = append(problems, "after the last Show there is no Hide followed by typed lines that run marvel stop --teardown and then kill-server")
	}
	return problems
}

// The reel runs on hosts that also run a live fleet.
func TestMixed1TapeGuardsAndTearsDown(t *testing.T) {
	t.Parallel()
	for _, p := range mixed1GuardProblems(mixed1Read(t, "docs", "media", "mixed1.tape")) {
		t.Errorf("mixed1.tape: %s", p)
	}
}

// The committed transcript tells the tape's story: the Tapes workflow runs
// every TestMixed1Transcript test on a freshly written one. Its "$ " lines are
// the tape's commands, and each inject is followed by that seat printing it.
func TestMixed1TranscriptHoldsTheShownCommandsAndTheSeatsReplies(t *testing.T) {
	t.Parallel()
	shown := mixed1Shown(t)
	// blocks[i] is the output under the i-th "$ " line.
	var commands, blocks []string
	for _, line := range strings.Split(mixed1Read(t, "docs", "media", "mixed1.txt"), "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok {
			commands = append(commands, strings.TrimRight(cmd, " "))
			blocks = append(blocks, "")
		} else if len(blocks) > 0 {
			blocks[len(blocks)-1] += line + "\n"
		}
	}
	if len(shown) == 0 {
		t.Error("the tape types no command in view, so the transcript has nothing to match")
	}
	if !slices.Equal(commands, shown) {
		t.Errorf("the transcript shows the commands %q, want the tape's %q", commands, shown)
	}
	inject := regexp.MustCompile(`^marvel inject (\S+) (?:"([^"]*)"|'([^']*)')`)
	injects := 0
	for i, cmd := range commands {
		m := inject.FindStringSubmatch(cmd)
		if m == nil {
			continue
		}
		injects++
		_, name, _ := strings.Cut(m[1], "/")
		want := "[agent " + name + "] received: " + m[2] + m[3]
		j := i + 1
		for j < len(commands) && commands[j] != "marvel capture "+m[1] {
			j++
		}
		if j == len(commands) || !strings.Contains(blocks[j], want) {
			t.Errorf("after %q the next capture of %s does not show %q", cmd, m[1], want)
		}
	}
	want := 0
	for _, cmd := range commands {
		if strings.HasPrefix(cmd, "marvel inject ") {
			want++
		}
	}
	if injects == 0 || injects != want {
		t.Errorf("the transcript has %d marvel inject lines and %d with a readable quoted task; every one needs one, and there must be some", want, injects)
	}
}

// Plan section 6: the example is findable.
func TestMixed1ExampleIsNamedInTheReadmeAndTheDemoPage(t *testing.T) {
	t.Parallel()
	if !strings.Contains(mixed1Read(t, "examples", "README.md"), "`mixed-team`") {
		t.Error("examples/README.md has no row for `mixed-team`")
	}
	if !strings.Contains(mixed1Read(t, "docs", "demo.md"), "examples/mixed-team.toml") {
		t.Error("docs/demo.md does not name examples/mixed-team.toml")
	}
}
