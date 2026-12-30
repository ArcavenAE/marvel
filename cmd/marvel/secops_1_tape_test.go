package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Reel 1, "Night shift" (docs/media/secops1.tape), holds the main secops reel:
// ten hops, from the triager's alert to the commander closing the incident.
// Its transcript (docs/media/secops1.txt, written by scripts/secops1-transcript.sh
// in CI) holds the same commands and the same log lines. These tests hold the
// three together. A file that is missing is reported as a failed check of its
// own, and the checks that read it then run on empty text, so each failure
// names the behavior it is about.

// secops1Hops are the log lines of reel 1 in order, from the ratified hops
// table: "[<team>/<role>] <line>".
var secops1Hops = []string{
	"[monitoring/triager] escalate alert dock-gw-02 to incident-response/commander",
	"[incident-response/commander] INC-0042 opened, owner commander",
	"[incident-response/scribe] stamp INC-0042 opened",
	"[incident-response/commander] root cause outdated package handed to vuln-management",
	"[vuln-management/analyst] VULN-114 filed owner security-engineering due 2026-12-31",
	"[security-engineering/fixer] write dock-gw-02.conf",
	"[security-engineering/reviewer] PASS dock-gw-02.conf",
	"[vuln-management/clerk] VULN-114 closed",
	"[monitoring/tuner] source dock-gw-02 marked quiet",
	"[incident-response/commander] INC-0042 closed, timeline stamped",
}

// secops1Typed are the commands the tape types in view, in order: the cluster
// comes up, then the driver runs the reel.
var secops1Typed = []string{
	"marvel work examples/secops.toml",
	"scripts/secops-reel.sh 1",
}

const (
	secops1WatchCmd = "marvel get sessions -w 1 --columns team,role,name,state,age"
	secops1TailCmd  = `tail -f "$SECOPS_LOG"`
)

// secops1Read reads a file of the reel. A missing file fails the test that
// asked for it, and the caller goes on with empty text.
func secops1Read(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
	if err != nil {
		t.Errorf("%s is missing, so the checks of it read an empty file: %v", filepath.Join(parts...), err)
		return ""
	}
	return string(data)
}

// secops1TypedLines returns every line the tape types in view (not between
// Hide and Show) and enters, whatever the command.
func secops1TypedLines(tape string) []string {
	var out []string
	hidden := false
	for _, line := range strings.Split(tape, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "Hide":
			hidden = true
		case line == "Show":
			hidden = false
		case !hidden && strings.HasPrefix(line, "Type"):
			_, rest, _ := strings.Cut(line, " ")
			rest = strings.TrimSpace(rest)
			if rest == "" || !strings.ContainsRune("\"'`", rune(rest[0])) {
				continue
			}
			end := strings.LastIndexByte(rest, rest[0])
			if end <= 0 || !strings.Contains(rest[end+1:], "Enter") {
				continue
			}
			out = append(out, rest[1:end])
		}
	}
	return out
}

// secops1SleepTotal adds up the Sleep lines of the tape.
func secops1SleepTotal(tape string) time.Duration {
	var total time.Duration
	for _, line := range strings.Split(tape, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "Sleep" {
			if d, err := time.ParseDuration(f[1]); err == nil {
				total += d
			} else if n, err := strconv.ParseFloat(f[1], 64); err == nil {
				total += time.Duration(n * float64(time.Second))
			}
		}
	}
	return total
}

// secops1LogLines returns the transcript lines that are hop lines.
func secops1LogLines(transcript string) []string {
	re := regexp.MustCompile(`^\[[a-z-]+/[a-z-]+\] `)
	var out []string
	for _, line := range strings.Split(transcript, "\n") {
		if re.MatchString(line) {
			out = append(out, strings.TrimRight(line, " "))
		}
	}
	return out
}

func TestSecops1FilesExist(t *testing.T) {
	for _, f := range [][]string{
		{"docs", "media", "secops1.tape"},
		{"docs", "media", "secops1.txt"},
		{"scripts", "secops1-transcript.sh"},
	} {
		if _, err := os.Stat(filepath.Join(append([]string{"..", ".."}, f...)...)); err != nil {
			t.Errorf("reel 1 has no %s: %v", filepath.Join(f...), err)
		}
	}
}

func TestSecopsTapeCommandsResolveForReel1(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	m, mErr := loadSecopsManifest()
	if err := resolveSecopsTape(tape, m, mErr); err != nil {
		t.Errorf("secops1.tape: %v", err)
	}
	if len(e1TapeCommands(tape)) == 0 {
		t.Error("secops1.tape shows no marvel command, so the resolver had nothing to check")
	}
}

func TestSecops1TapeTypesTheDriverAndTheCluster(t *testing.T) {
	got := secops1TypedLines(secops1Read(t, "docs", "media", "secops1.tape"))
	if !slices.Equal(got, secops1Typed) {
		t.Errorf("secops1.tape types %q in view, want %q", got, secops1Typed)
	}
}

func TestSecops1TapeLayoutHasThreePanes(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	for _, want := range []string{secops1WatchCmd, secops1TailCmd, "split-window", "Output out/secops1.mp4", "Output out/secops1.gif"} {
		if !strings.Contains(tape, want) {
			t.Errorf("secops1.tape does not hold %q: the frame is the top watch pane, the middle log pane and the bottom typing pane, and the media goes under out/", want)
		}
	}
	if n := strings.Count(tape, "split-window"); n != 2 {
		t.Errorf("secops1.tape splits the window %d times, want 2 (three panes)", n)
	}
}

func TestSecops1TapeGuardsAndTearsDown(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	for _, want := range []string{"grep -q '^MARVEL_'", "mktemp -d", "TMUX_TMPDIR", "SECOPS_DIR", "SECOPS_LOG", "marvel stop --teardown", "kill-server"} {
		if !strings.Contains(tape, want) {
			t.Errorf("secops1.tape does not hold %q (the guard, the scratch directories and the teardown of the tape conventions)", want)
		}
	}
	i, j := strings.Index(tape, "marvel stop --teardown"), strings.LastIndex(tape, "kill-server")
	if i < 0 || j < 0 || i > j {
		t.Error("secops1.tape must run marvel stop --teardown and then kill the scratch tmux server with kill-server")
	}
}

func TestSecops1TapeRunsUnderSixtySeconds(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	total := secops1SleepTotal(tape)
	if total == 0 {
		t.Error("secops1.tape has no Sleep, so its run time cannot be read")
	}
	if total >= 60*time.Second {
		t.Errorf("secops1.tape sleeps %s in all, and the reel runs under 60 s", total)
	}
}

func TestSecops1TranscriptMatchesTape(t *testing.T) {
	transcript := secops1Read(t, "docs", "media", "secops1.txt")
	var shown []string
	for _, line := range strings.Split(transcript, "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok {
			shown = append(shown, strings.TrimRight(cmd, " "))
		}
	}
	if !slices.Equal(shown, secops1Typed) {
		t.Errorf("secops1.txt shows the commands %q, want the tape's %q", shown, secops1Typed)
	}
	if got := secops1LogLines(transcript); !slices.Equal(got, secops1Hops) {
		t.Errorf("secops1.txt holds the log lines %q, want the ten hops %q", got, secops1Hops)
	}
}

func TestSecops1TranscriptEndsOnTheLastFourHops(t *testing.T) {
	got := secops1LogLines(secops1Read(t, "docs", "media", "secops1.txt"))
	want := secops1Hops[6:]
	if len(got) < 4 || !slices.Equal(got[len(got)-4:], want) {
		t.Errorf("the last log lines of secops1.txt are %q, want PASS, VULN-114 closed, source quiet, INC-0042 closed: %q", got, want)
	}
}

func TestSecops1TranscriptIsPlainASCII(t *testing.T) {
	text := secops1Read(t, "docs", "media", "secops1.txt")
	if text == "" {
		t.Error("secops1.txt is empty")
	}
	for i, line := range strings.Split(text, "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("secops1.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		if strings.Contains(line, "/tmp/") || strings.Contains(line, "/Users/") {
			t.Errorf("secops1.txt line %d shows a host path: %q", i+1, line)
		}
	}
}

// secops1ShownProblems reads the transcript script for the hero rule: a shown
// marvel line is printed by one helper, from the arguments of the bounded call
// it then runs, so the line cannot differ from the call. The text "$ marvel"
// appears once outside comments, in that helper, and no line spells a dollar
// sign by an escape or an ANSI-C string.
func secops1ShownProblems(text string) []string {
	var p []string
	var seen []string
	escape := regexp.MustCompile(`\\0{0,2}44|\\x24|\\u0*24|\\U0*24|\$'`)
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for range strings.Count(line, "$ marvel") {
			seen = append(seen, "script line "+strconv.Itoa(i+1)+": "+strings.TrimSpace(line))
		}
		if escape.MatchString(line) {
			p = append(p, "script line "+strconv.Itoa(i+1)+" spells a dollar sign by an escape or an ANSI-C string: "+strings.TrimSpace(line))
		}
	}
	if len(seen) != 1 {
		p = append(p, "the text \"$ marvel\" appears "+strconv.Itoa(len(seen))+" times outside comments, want once, in the helper that prints the argv it runs: "+strings.Join(seen, "; "))
	}
	start := strings.Index("\n"+text, "\nshown() {")
	if start < 0 {
		return append(p, "the script has no shown helper")
	}
	rest := ("\n" + text)[start+1:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		return append(p, "the shown helper has no closing brace")
	}
	body := rest[:end]
	if !regexp.MustCompile(`(?m)^\s*echo "\\\$ marvel \$[*@]"\s*$`).MatchString(body) {
		p = append(p, `the shown helper does not print exactly "$ marvel $*"`)
	}
	calls := regexp.MustCompile(`(?m)^\s*bounded\s.*$`).FindAllString(body, -1)
	if len(calls) != 1 || !regexp.MustCompile(`^\s*bounded\s+"\$limit"\s+m\s+"\$@"\s*$`).MatchString(calls[0]) {
		p = append(p, `the shown helper must run exactly one call, bounded "$limit" m "$@", and it runs: `+strings.Join(calls, "; "))
	}
	if regexp.MustCompile(`(?m)^\s*((builtin|command)\s+)?set(\s|$)`).MatchString(body) {
		p = append(p, "the shown helper rewrites its arguments with set")
	}
	if n := len(regexp.MustCompile(`(?m)^\s*shift\b`).FindAllString(body, -1)); n != 1 {
		p = append(p, "the shown helper must shift once, to take its limit, and it shifts "+strconv.Itoa(n)+" times")
	}
	return p
}

func TestSecops1ScriptShowsTheArgvThatRan(t *testing.T) {
	text := secops1Read(t, "scripts", "secops1-transcript.sh")
	if text == "" {
		t.Error("scripts/secops1-transcript.sh is empty, so it shows no command")
	}
	for _, p := range secops1ShownProblems(text) {
		t.Error(p)
	}
}

func TestSecops1ShownReaderReadsWhatItClaims(t *testing.T) {
	good := "shown() {\n  local limit=$1\n  shift\n  echo \"\\$ marvel $*\"\n  bounded \"$limit\" m \"$@\"\n}\nshown 30 work x\n"
	for _, c := range []struct {
		name string
		text string
		bad  bool
	}{
		{"a helper that prints the argv it runs", good, false},
		{"a literal echo of a shown line", good + "echo '$ marvel work x'\n", true},
		{"an octal escape", good + "printf '\\044 marvel work x\\n'\n", true},
		{"a helper that joins its arguments", strings.Replace(good, "  bounded", "  set -- \"$*\"\n  bounded", 1), true},
		{"a helper that shifts twice", strings.Replace(good, "  shift\n", "  shift\n  shift\n", 1), true},
		{"a helper that shifts after the echo", strings.Replace(good, "\n  bounded", "\n  shift\n  bounded", 1), true},
		{"a helper that runs other arguments", strings.Replace(good, `m "$@"`, "m work y", 1), true},
		{"no helper", "bounded 30 m work x\n", true},
	} {
		if got := secops1ShownProblems(c.text); (len(got) > 0) != c.bad {
			t.Errorf("%s: problems %q, bad = %v", c.name, got, c.bad)
		}
	}
}

// secopsOldReelName matches the dashed names the design used before the names
// ruling, with a digit or the placeholder <n>.
var secopsOldReelName = regexp.MustCompile(`secops-(?:[123]|<n>)(?:-[a-z-]+)?\.(?:tape|txt)|secops-(?:[123]|<n>)-transcript`)

func TestSecopsOldNameReaderReadsWhatItClaims(t *testing.T) {
	for _, c := range []struct {
		text string
		bad  bool
	}{
		{"docs/media/secops-1-night-shift.tape", true},
		{"`scripts/secops-<n>-transcript.sh`", true},
		{"`docs/media/secops-<n>.txt`", true},
		{"scripts/secops-2-transcript.sh", true},
		{"docs/media/secops1.tape and scripts/secopsN-transcript.sh", false},
		{"scripts/secops-reel.sh and examples/secops.toml", false},
	} {
		if got := secopsOldReelName.MatchString(c.text); got != c.bad {
			t.Errorf("%q: matched = %v, want %v", c.text, got, c.bad)
		}
	}
}

// The design and the plan name reel 1's files as secops1, and the reels 2 and
// 3 as secops2 and secops3, in one scheme.
func TestSecopsDocsNameTheReelsByTheirFiles(t *testing.T) {
	for _, name := range []string{"secops-demo-reels.md", "secops-demo-reels-plan.md"} {
		text := secops1Read(t, "docs", "design", name)
		if m := secopsOldReelName.FindString(text); m != "" {
			t.Errorf("docs/design/%s still names a reel file %q; the names are secopsN.tape, secopsN.txt and scripts/secopsN-transcript.sh", name, m)
		}
	}
	if !strings.Contains(secops1Read(t, "docs", "design", "secops-demo-reels.md"), "docs/media/secops1.tape") {
		t.Error("docs/design/secops-demo-reels.md does not name docs/media/secops1.tape for reel 1")
	}
}

func TestSecops1ReadersReadWhatTheyClaim(t *testing.T) {
	tape := "Hide\nType `source x` Enter\nShow\nType \"marvel work examples/secops.toml\" Enter\nSleep 12s\nType \"scripts/secops-reel.sh 1\" Enter\nSleep 500ms\nSleep 1.5\n"
	if got := secops1TypedLines(tape); !slices.Equal(got, secops1Typed) {
		t.Errorf("typed lines of a fixture: %q", got)
	}
	if got := secops1SleepTotal(tape); got != 14*time.Second {
		t.Errorf("sleep total of a fixture: %s, want 14s", got)
	}
	log := "$ x\n[monitoring/triager] escalate alert dock-gw-02 to incident-response/commander \nnot [a/b] a line\n"
	if got := secops1LogLines(log); len(got) != 1 || got[0] != secops1Hops[0] {
		t.Errorf("log lines of a fixture: %q", got)
	}
}

// secops1ShownRun runs a shown helper with a stand-in bounded that writes each
// argument it gets on a line of its own, and returns what the helper printed
// and the arguments bounded received after the limit.
func secops1ShownRun(t *testing.T, fn string, args []string) (printed string, argv []string) {
	t.Helper()
	lib := filepath.Join(t.TempDir(), "shown.sh")
	if err := os.WriteFile(lib, []byte(fn), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{"-c", `bounded() { shift; printf '%s\n' "$@" >&2; }; . "$1"; shift; shown 30 "$@"`, "x", lib}, args...)...)
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("shown %q: %v\n%s", args, err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
}

// secops1ShownText returns the text of the script's shown function.
func secops1ShownText(text string) string {
	start := strings.Index("\n"+text, "\nshown() {")
	if start < 0 {
		return ""
	}
	rest := ("\n" + text)[start+1:]
	if end := strings.Index(rest, "\n}\n"); end >= 0 {
		return rest[:end+3] + "\n"
	}
	return ""
}

func secops1ShownRunProblems(t *testing.T, fn string, args []string) []string {
	t.Helper()
	var p []string
	printed, argv := secops1ShownRun(t, fn, args)
	if want := "$ marvel " + strings.Join(args, " "); printed != want {
		p = append(p, "printed "+strconv.Quote(printed)+", want "+strconv.Quote(want))
	}
	if want := append([]string{"m"}, args...); !slices.Equal(argv, want) {
		p = append(p, "ran arguments "+strconv.Quote(strings.Join(argv, "|"))+", want "+strconv.Quote(strings.Join(want, "|")))
	}
	return p
}

// The helper runs with a stand-in bounded, so the argument count and each
// boundary are compared and not only the text.
func TestSecops1ShownPassesEachArgumentOnItsOwn(t *testing.T) {
	fn := secops1ShownText(secops1Read(t, "scripts", "secops1-transcript.sh"))
	if fn == "" {
		t.Error("scripts/secops1-transcript.sh has no shown function to run")
		return
	}
	for _, args := range [][]string{
		{"work", "examples/secops.toml"},
		{"get", "sessions", "--columns", "team,role,name,state,age"},
		{"kill", "an argument with spaces"},
	} {
		for _, p := range secops1ShownRunProblems(t, fn, args) {
			t.Errorf("shown %q: %s", args, p)
		}
	}
}

func TestSecops1ShownRunReaderReadsWhatItClaims(t *testing.T) {
	good := "shown() {\n  local limit=$1\n  shift\n  echo \"\\$ marvel $*\"\n  bounded \"$limit\" m \"$@\"\n}\n"
	args := []string{"get", "sessions", "--columns", "role,name"}
	if p := secops1ShownRunProblems(t, good, args); len(p) != 0 {
		t.Errorf("a helper that passes \"$@\" reads as wrong: %q", p)
	}
	for name, fn := range map[string]string{
		"joined in the call": strings.Replace(good, `m "$@"`, `m "$*"`, 1),
		"joined by set --":   strings.Replace(good, "  bounded", "  set -- \"$*\"\n  bounded", 1),
		"a second shift":     strings.Replace(good, "\n  bounded", "\n  shift\n  bounded", 1),
	} {
		if p := secops1ShownRunProblems(t, fn, args); len(p) == 0 {
			t.Errorf("a helper with %s reads as right", name)
		}
	}
}

// R2: the log pane's longest hop line must fit unclipped. This is a proxy, not
// a measurement. The tape's frame is 1300 px wide with 16 px of padding on each
// side, and a cell of a monospaced font is about 0.6 of its size wide (8.4 px at
// 14 pt, an estimate that depends on the font the renderer picks), so the pane
// holds about (1300-32)/8.4 columns, and the panes are stacked, so each is that
// wide. The frame read from the render run is the measure.
func TestSecops1LongestHopFitsTheLogPane(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops1.tape")
	set := func(key string) int {
		m := regexp.MustCompile(`(?m)^Set ` + key + ` (\d+)\s*$`).FindStringSubmatch(tape)
		if m == nil {
			return 0
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	width, font, pad := set("Width"), set("FontSize"), set("Padding")
	if width == 0 || font == 0 {
		t.Errorf("secops1.tape does not set its Width and FontSize (got %d, %d), so the log pane's width cannot be computed", width, font)
		return
	}
	cols := int(float64(width-2*pad) / (0.6 * float64(font)))
	longest := 0
	for _, l := range secops1Hops {
		longest = max(longest, len(l))
	}
	if longest > cols {
		t.Errorf("the longest hop line is %d characters and the log pane holds %d columns at %dx%d pt %d", longest, cols, width, font, pad)
	}
	if strings.Contains(tape, "split-window -h") || strings.Contains(tape, "split-window -fh") {
		t.Error("secops1.tape splits a pane side by side, which narrows the log pane; the three panes are stacked")
	}
	if n := strings.Count(tape, "split-window -v"); n != 2 {
		t.Errorf("secops1.tape stacks %d panes with split-window -v, want 2", n)
	}
}
