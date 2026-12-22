package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Reel 2, "New threat" (docs/media/secops2.tape), holds the learning reel:
// seven hops, from threat-intel posting an advisory to the lesson landing back
// at threat-intel. Its transcript (docs/media/secops2.txt, written by
// scripts/secops2-transcript.sh in CI) holds the same commands and the same
// log lines. These tests hold the three together, as secops_1_tape_test.go does
// for reel 1, and they reuse that file's readers (secops1Read,
// secops1TypedLines, secops1LogLines, secops1ShownProblems and the rest), which
// do not depend on the reel. A file that is missing is reported as a failed
// check of its own, and the checks that read it then run on empty text, so each
// failure names the behavior it is about.

// secops2Hop is one hop of the ratified hops table
// (docs/design/secops-demo-reels-hops.md, "Reel 2, New threat"): the seat the
// driver injects into, and the line it types.
type secops2Hop struct {
	seat string
	tag  string
	line string
}

var secops2HopTable = []secops2Hop{
	{"secops/threat-intel-analyst-g1-0", "threat-intel/analyst", "advisory beacon indicator seen against dock-gw-02"},
	{"secops/detection-engineering-writer-g1-0", "detection-engineering/writer", "write beacon.rule"},
	{"secops/detection-engineering-tester-g1-0", "detection-engineering/tester", "PASS beacon.rule canned event"},
	{"secops/monitoring-triager-g1-0", "monitoring/triager", "alert beacon.rule matched canned event on dock-gw-02"},
	{"secops/incident-response-commander-g1-0", "incident-response/commander", "INC-0043 opened advisory attached"},
	{"secops/incident-response-scribe-g1-0", "incident-response/scribe", "lesson for threat-intel: add the beacon indicator to the watchlist"},
	{"secops/threat-intel-analyst-g1-0", "threat-intel/analyst", "lesson landed: add the beacon indicator to the watchlist"},
}

// secops2Hops are the log lines of reel 2 in order: "[<team>/<role>] <line>".
func secops2Hops() []string {
	var out []string
	for _, h := range secops2HopTable {
		out = append(out, "["+h.tag+"] "+h.line)
	}
	return out
}

// secops2Typed are the commands the tape types in view, in order: the cluster
// comes up, then the driver runs the reel.
var secops2Typed = []string{
	"marvel work examples/secops.toml",
	"scripts/secops-reel.sh 2",
}

func TestSecops2FilesExist(t *testing.T) {
	for _, f := range []string{
		"docs/media/secops2.tape",
		"docs/media/secops2.txt",
		"scripts/secops2-transcript.sh",
	} {
		if text := secops1Read(t, strings.Split(f, "/")...); text == "" {
			t.Errorf("reel 2 has no %s", f)
		}
	}
}

func TestSecopsTapeCommandsResolveForReel2(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops2.tape")
	m, mErr := loadSecopsManifest()
	if err := resolveSecopsTape(tape, m, mErr); err != nil {
		t.Errorf("secops2.tape: %v", err)
	}
	if len(e1TapeCommands(tape)) == 0 {
		t.Error("secops2.tape shows no marvel command, so the resolver had nothing to check")
	}
}

func TestSecops2TapeTypesTheDriverAndTheCluster(t *testing.T) {
	got := secops1TypedLines(secops1Read(t, "docs", "media", "secops2.tape"))
	if !slices.Equal(got, secops2Typed) {
		t.Errorf("secops2.tape types %q in view, want %q", got, secops2Typed)
	}
}

func TestSecops2TapeLayoutHasThreePanes(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops2.tape")
	for _, want := range []string{secops1WatchCmd, secops1TailCmd, "split-window", "Output out/secops2.mp4", "Output out/secops2.gif"} {
		if !strings.Contains(tape, want) {
			t.Errorf("secops2.tape does not hold %q: the frame is the top watch pane, the middle log pane and the bottom typing pane, and the media goes under out/", want)
		}
	}
	if n := strings.Count(tape, "split-window -v"); n != 2 {
		t.Errorf("secops2.tape stacks %d panes with split-window -v, want 2 (three panes)", n)
	}
	if strings.Contains(tape, "split-window -h") || strings.Contains(tape, "split-window -fh") {
		t.Error("secops2.tape splits a pane side by side, which narrows the log pane; the three panes are stacked")
	}
}

func TestSecops2TapeGuardsAndTearsDown(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops2.tape")
	for _, want := range []string{"grep -q '^MARVEL_'", "mktemp -d", "TMUX_TMPDIR", "SECOPS_DIR", "SECOPS_LOG", "marvel stop --teardown", "kill-server"} {
		if !strings.Contains(tape, want) {
			t.Errorf("secops2.tape does not hold %q (the guard, the scratch directories and the teardown of the tape conventions)", want)
		}
	}
	i, j := strings.Index(tape, "marvel stop --teardown"), strings.LastIndex(tape, "kill-server")
	if i < 0 || j < 0 || i > j {
		t.Error("secops2.tape must run marvel stop --teardown and then kill the scratch tmux server with kill-server")
	}
}

func TestSecops2TapeRunsUnderSixtySeconds(t *testing.T) {
	total := secops1SleepTotal(secops1Read(t, "docs", "media", "secops2.tape"))
	if total == 0 {
		t.Error("secops2.tape has no Sleep, so its run time cannot be read")
	}
	if total >= 60*time.Second {
		t.Errorf("secops2.tape sleeps %s in all, and the reel runs under 60 s", total)
	}
}

// secops2HarnessBlocks returns the two hidden blocks of a reel's tape: the
// setup, from the first Hide to the first Show, and the teardown, from the last
// Hide to the end. The reel's own name is replaced by "<reel>" so reel 1's
// blocks and reel 2's can be compared.
func secops2HarnessBlocks(tape string, n int) (setup, teardown string) {
	lines := strings.Split(tape, "\n")
	first, show, last := -1, -1, -1
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case "Hide":
			if first < 0 {
				first = i
			}
			last = i
		case "Show":
			if show < 0 {
				show = i
			}
		}
	}
	if first < 0 || show < first || last <= show {
		return "", ""
	}
	norm := strings.NewReplacer(
		"secops"+strconv.Itoa(n)+"_cleanup", "<reel>_cleanup",
		"/s"+strconv.Itoa(n)+".XXXXXX", "/<reel>.XXXXXX",
	)
	return norm.Replace(strings.Join(lines[first:show+1], "\n")), norm.Replace(strings.Join(lines[last:], "\n"))
}

// Reel 2 runs under the harness reel 1 settled on: the guard, the scratch
// directories, the cleanup function with its bounded calls and its EXIT trap,
// the daemon start under a deadline, the pane that runs each typed command under
// a deadline, and the bounded typed teardown. Reel 1's own tests (secops_1_r2_test.go
// to secops_1_r4_test.go) hold those properties for reel 1, so reel 2 holds that
// its hidden blocks are reel 1's, up to the reel's own name, and the properties
// follow without a second copy of the tests.
func TestSecops2TapeSharesReel1Harness(t *testing.T) {
	s1, e1 := secops2HarnessBlocks(secops1Read(t, "docs", "media", "secops1.tape"), 1)
	s2, e2 := secops2HarnessBlocks(secops1Read(t, "docs", "media", "secops2.tape"), 2)
	if s1 == "" || e1 == "" {
		t.Fatal("secops1.tape has no hidden setup and teardown to compare against")
	}
	if s2 == "" || e2 == "" {
		t.Error("secops2.tape has no hidden setup, Show and hidden teardown to hold against reel 1's")
		return
	}
	if s1 != s2 {
		t.Errorf("the hidden setup of secops2.tape differs from reel 1's, which is the harness the reel 1 tests hold:\nreel 1:\n%s\nreel 2:\n%s", s1, s2)
	}
	if e1 != e2 {
		t.Errorf("the hidden teardown of secops2.tape differs from reel 1's, which is the teardown the reel 1 tests hold:\nreel 1:\n%s\nreel 2:\n%s", e1, e2)
	}
}

func TestSecops2TranscriptMatchesTape(t *testing.T) {
	transcript := secops1Read(t, "docs", "media", "secops2.txt")
	var shown []string
	for _, line := range strings.Split(transcript, "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok {
			shown = append(shown, strings.TrimRight(cmd, " "))
		}
	}
	if !slices.Equal(shown, secops2Typed) {
		t.Errorf("secops2.txt shows the commands %q, want the tape's %q", shown, secops2Typed)
	}
	if got := secops1LogLines(transcript); !slices.Equal(got, secops2Hops()) {
		t.Errorf("secops2.txt holds the log lines %q, want the seven hops %q", got, secops2Hops())
	}
}

func TestSecops2TranscriptShowsEachInjection(t *testing.T) {
	var want []string
	for _, h := range secops2HopTable {
		want = append(want, fmt.Sprintf("injected %d bytes and Enter into %s", len(h.line), h.seat))
	}
	var got []string
	for _, line := range strings.Split(secops1Read(t, "docs", "media", "secops2.txt"), "\n") {
		if strings.HasPrefix(line, "injected ") {
			got = append(got, strings.TrimRight(line, " "))
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("secops2.txt shows the injections %q, want one per hop, in order: %q", got, want)
	}
}

func TestSecops2TranscriptEndsOnTheLesson(t *testing.T) {
	got := secops1LogLines(secops1Read(t, "docs", "media", "secops2.txt"))
	want := secops2Hops()
	if len(got) == 0 || got[len(got)-1] != want[len(want)-1] {
		t.Errorf("the last log line of secops2.txt is %q, want the lesson landing at threat-intel: %q", got, want[len(want)-1])
	}
}

func TestSecops2TranscriptIsPlainASCII(t *testing.T) {
	text := secops1Read(t, "docs", "media", "secops2.txt")
	if text == "" {
		t.Error("secops2.txt is empty")
	}
	for i, line := range strings.Split(text, "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("secops2.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		if strings.Contains(line, "/tmp/") || strings.Contains(line, "/Users/") {
			t.Errorf("secops2.txt line %d shows a host path: %q", i+1, line)
		}
	}
}

func TestSecops2ScriptShowsTheArgvThatRan(t *testing.T) {
	text := secops1Read(t, "scripts", "secops2-transcript.sh")
	if text == "" {
		t.Error("scripts/secops2-transcript.sh is empty, so it shows no command")
	}
	for _, p := range secops1ShownProblems(text) {
		t.Error(p)
	}
	if !strings.Contains(text, `secops2-transcript:`) || strings.Contains(text, "secops1-transcript:") {
		t.Error("scripts/secops2-transcript.sh does not speak as secops2-transcript, or still speaks as secops1-transcript")
	}
}

func TestSecops2ShownPassesEachArgumentOnItsOwn(t *testing.T) {
	fn := secops1ShownText(secops1Read(t, "scripts", "secops2-transcript.sh"))
	if fn == "" {
		t.Error("scripts/secops2-transcript.sh has no shown function to run")
		return
	}
	for _, args := range [][]string{
		{"work", "examples/secops.toml"},
		{"kill", "an argument with spaces"},
	} {
		for _, p := range secops1ShownRunProblems(t, fn, args) {
			t.Errorf("shown %q: %s", args, p)
		}
	}
}

func TestSecops2TranscriptScriptRunsReel2(t *testing.T) {
	text := secops1Read(t, "scripts", "secops2-transcript.sh")
	if !regexp.MustCompile(`(?m)^\s*shown_driver\s+\d+\s+2\b`).MatchString(text) {
		t.Error("scripts/secops2-transcript.sh does not run the driver for reel 2 (shown_driver <limit> 2)")
	}
	if !regexp.MustCompile(`(?m)^\s*expected=7\s*$`).MatchString(text) {
		t.Error("scripts/secops2-transcript.sh does not expect the seven hop lines of reel 2 (expected=7)")
	}
	if !strings.Contains(text, "docs/media/secops2.txt") {
		t.Error("scripts/secops2-transcript.sh does not write docs/media/secops2.txt")
	}
}

// The log pane's longest hop line must fit unclipped. As for reel 1, this is a
// proxy, not a measurement: the frame read from the render run is the measure.
func TestSecops2LongestHopFitsTheLogPane(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops2.tape")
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
		t.Errorf("secops2.tape does not set its Width and FontSize (got %d, %d), so the log pane's width cannot be computed", width, font)
		return
	}
	cols := int(float64(width-2*pad) / (0.6 * float64(font)))
	longest := 0
	for _, l := range secops2Hops() {
		longest = max(longest, len(l))
	}
	if longest > cols {
		t.Errorf("the longest hop line is %d characters and the log pane holds %d columns at %dx%d pt %d", longest, cols, width, font, pad)
	}
}

func TestSecops2ReadersReadWhatTheyClaim(t *testing.T) {
	tape := "Hide\nType `x` Enter\nShow\nType \"marvel work examples/secops.toml\" Enter\nSleep 6s\nType \"scripts/secops-reel.sh 2\" Enter\nSleep 1s\nHide\nType `y` Enter\n"
	if got := secops1TypedLines(tape); !slices.Equal(got, secops2Typed) {
		t.Errorf("typed lines of a fixture: %q", got)
	}
	setup, teardown := secops2HarnessBlocks("Hide\nType `secops2_cleanup /tmp/s2.XXXXXX` Enter\nShow\nHide\nType `secops2_cleanup` Enter\n", 2)
	s1, t1 := secops2HarnessBlocks("Hide\nType `secops1_cleanup /tmp/s1.XXXXXX` Enter\nShow\nHide\nType `secops1_cleanup` Enter\n", 1)
	if setup == "" || setup != s1 || teardown == "" || teardown != t1 {
		t.Errorf("the harness blocks of two fixtures differ after the reel name is replaced: %q %q against %q %q", setup, teardown, s1, t1)
	}
	if other, _ := secops2HarnessBlocks("Hide\nType `secops2_cleanup /tmp/s2.XXXXXX; extra` Enter\nShow\nHide\nType `x` Enter\n", 2); other == s1 {
		t.Error("a setup block with an extra command reads as reel 1's")
	}
	if got := fmt.Sprintf("injected %d bytes and Enter into %s", len(secops2HopTable[1].line), secops2HopTable[1].seat); got != "injected 17 bytes and Enter into secops/detection-engineering-writer-g1-0" {
		t.Errorf("injection line of hop 2: %q", got)
	}
}
