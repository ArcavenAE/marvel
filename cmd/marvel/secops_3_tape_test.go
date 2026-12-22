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

// Reel 3, "Seat down" (docs/media/secops3.tape), shows a seat going down and
// its replacement resuming from the journal: reel 1's ten hops, with the
// incident commander killed after the third. Its transcript
// (docs/media/secops3.txt, written by scripts/secops3-transcript.sh in CI) holds
// the same commands and lines. These tests hold the three together as
// secops_2_tape_test.go does for reel 2, and reuse the readers of
// secops_1_tape_test.go and secops_2_tape_test.go, which do not depend on the
// reel. A file that is missing is reported as a failed check of its own, and the
// checks that read it then run on empty text.
//
// Reel 3 differs from reel 1 in these places, and each is named by a test below
// and not loosened into a general equality:
//   - the tape types two more commands in view, marvel capture and marvel events,
//     and each has its own pane deadline;
//   - the transcript holds a "killed" line in the driver's output, a captured
//     pane of two lines and one event record;
//   - the transcript script has two more lines, the two calls that print them.
// The hidden setup and teardown of the tape, the ten log lines and the rest of
// the script are reel 1's.

const (
	secops3Commander = "secops/incident-response-commander-g1-0"
	secops3Resume    = "[incident-response/commander] resuming: INC-0042 opened, owner commander"
)

// secops3Typed are the commands the tape types in view, in order. The capture
// reads two lines, -S 0 -E 1, so the output is the replacement's "ready" and its
// "resuming" line and nothing else (the pane holds the later hops and blank
// rows after them). The events call keeps the kill record only: the replacement's
// own record carries the host's free memory and a scratch path, which no
// transcript can hold.
var secops3Typed = []string{
	"marvel work examples/secops.toml",
	"scripts/secops-reel.sh 3",
	"marvel capture " + secops3Commander + " -S 0 -E 1",
	"marvel events --kind session.deleted",
}

// secops3Pane is what the capture shows: the replacement's own two lines.
var secops3Pane = []string{
	"[incident-response/commander] ready",
	secops3Resume,
}

// secops3Block returns the lines that follow the transcript line "$ <cmd>" up to
// the next "$ " line, and false when the transcript has no such line.
func secops3Block(transcript, cmd string) ([]string, bool) {
	lines := strings.Split(strings.TrimSuffix(transcript, "\n"), "\n")
	for i, l := range lines {
		if strings.TrimRight(l, " ") != "$ "+cmd {
			continue
		}
		var out []string
		for _, next := range lines[i+1:] {
			if strings.HasPrefix(next, "$ ") {
				break
			}
			out = append(out, strings.TrimRight(next, " "))
		}
		return out, true
	}
	return nil, false
}

// secops3KilledLine is what the driver prints for the kill: the shown line of
// marvel kill, without the socket text the script cuts.
const secops3KilledLine = "session/" + secops3Commander + " killed"

func TestSecops3FilesExist(t *testing.T) {
	for _, f := range []string{
		"docs/media/secops3.tape",
		"docs/media/secops3.txt",
		"scripts/secops3-transcript.sh",
	} {
		if text := secops1Read(t, strings.Split(f, "/")...); text == "" {
			t.Errorf("reel 3 has no %s", f)
		}
	}
}

func TestSecopsTapeCommandsResolveForReel3(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops3.tape")
	m, mErr := loadSecopsManifest()
	if err := resolveSecopsTape(tape, m, mErr); err != nil {
		t.Errorf("secops3.tape: %v", err)
	}
	if len(e1TapeCommands(tape)) == 0 {
		t.Error("secops3.tape shows no marvel command, so the resolver had nothing to check")
	}
}

func TestSecops3TapeTypesTheFourCommands(t *testing.T) {
	got := secops1TypedLines(secops1Read(t, "docs", "media", "secops3.tape"))
	if !slices.Equal(got, secops3Typed) {
		t.Errorf("secops3.tape types %q in view, want %q", got, secops3Typed)
	}
}

func TestSecops3TapeLayoutHasThreePanes(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops3.tape")
	for _, want := range []string{secops1WatchCmd, secops1TailCmd, "split-window", "Output out/secops3.mp4", "Output out/secops3.gif"} {
		if !strings.Contains(tape, want) {
			t.Errorf("secops3.tape does not hold %q: the frame is the top watch pane, the middle log pane and the bottom typing pane, and the media goes under out/", want)
		}
	}
	if n := strings.Count(tape, "split-window -v"); n != 2 {
		t.Errorf("secops3.tape stacks %d panes with split-window -v, want 2 (three panes)", n)
	}
	if strings.Contains(tape, "split-window -h") || strings.Contains(tape, "split-window -fh") {
		t.Error("secops3.tape splits a pane side by side, which narrows the log pane; the three panes are stacked")
	}
}

func TestSecops3TapeGuardsAndTearsDown(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops3.tape")
	for _, want := range []string{"grep -q '^MARVEL_'", "mktemp -d", "TMUX_TMPDIR", "SECOPS_DIR", "SECOPS_LOG", "marvel stop --teardown", "kill-server"} {
		if !strings.Contains(tape, want) {
			t.Errorf("secops3.tape does not hold %q (the guard, the scratch directories and the teardown of the tape conventions)", want)
		}
	}
	i, j := strings.Index(tape, "marvel stop --teardown"), strings.LastIndex(tape, "kill-server")
	if i < 0 || j < 0 || i > j {
		t.Error("secops3.tape must run marvel stop --teardown and then kill the scratch tmux server with kill-server")
	}
}

func TestSecops3TapeRunsUnderSixtySeconds(t *testing.T) {
	total := secops1SleepTotal(secops1Read(t, "docs", "media", "secops3.tape"))
	if total == 0 {
		t.Error("secops3.tape has no Sleep, so its run time cannot be read")
	}
	if total >= 60*time.Second {
		t.Errorf("secops3.tape sleeps %s in all, and the reel runs under 60 s", total)
	}
}

// Reel 3 needs no hidden-block difference from reel 1: the seat goes down inside
// the driver, not in the tape's setup or teardown. So its hidden setup and
// teardown must equal reel 1's up to the reel's name, which carries every
// property the reel 1 tests hold, as for reel 2.
func TestSecops3TapeSharesReel1Harness(t *testing.T) {
	s1, e1 := secops2HarnessBlocks(secops1Read(t, "docs", "media", "secops1.tape"), 1)
	s3, e3 := secops2HarnessBlocks(secops1Read(t, "docs", "media", "secops3.tape"), 3)
	if s1 == "" || e1 == "" {
		t.Fatal("secops1.tape has no hidden setup and teardown to compare against")
	}
	if s3 == "" || e3 == "" {
		t.Error("secops3.tape has no hidden setup, Show and hidden teardown to hold against reel 1's")
		return
	}
	if s1 != s3 {
		t.Errorf("the hidden setup of secops3.tape differs from reel 1's:\nreel 1:\n%s\nreel 3:\n%s", s1, s3)
	}
	if e1 != e3 {
		t.Errorf("the hidden teardown of secops3.tape differs from reel 1's:\nreel 1:\n%s\nreel 3:\n%s", e1, e3)
	}
}

func TestSecops3TranscriptMatchesTape(t *testing.T) {
	transcript := secops1Read(t, "docs", "media", "secops3.txt")
	var shown []string
	for _, line := range strings.Split(transcript, "\n") {
		if cmd, ok := strings.CutPrefix(line, "$ "); ok {
			shown = append(shown, strings.TrimRight(cmd, " "))
		}
	}
	if !slices.Equal(shown, secops3Typed) {
		t.Errorf("secops3.txt shows the commands %q, want the tape's %q", shown, secops3Typed)
	}
}

// The driver prints one "injected" line per hop, and reel 3 is reel 1 with the
// kill after the third hop, so its driver block is reel 1's with the killed line
// after the third injection.
func TestSecops3TranscriptDriverBlockIsReel1sWithTheKill(t *testing.T) {
	one, ok := secops3Block(secops1Read(t, "docs", "media", "secops1.txt"), "scripts/secops-reel.sh 1")
	if !ok {
		t.Fatal("secops1.txt has no driver block to compare against")
	}
	var want []string
	for _, l := range one {
		if strings.HasPrefix(l, "injected ") {
			want = append(want, l)
		}
	}
	if len(want) != 10 {
		t.Fatalf("reel 1's driver block holds %d injected lines, want 10", len(want))
	}
	want = slices.Insert(want, 3, secops3KilledLine)
	got, ok := secops3Block(secops1Read(t, "docs", "media", "secops3.txt"), "scripts/secops-reel.sh 3")
	if !ok {
		t.Error("secops3.txt has no driver block, the lines after \"$ scripts/secops-reel.sh 3\"")
		return
	}
	if !slices.Equal(got, want) {
		t.Errorf("the driver block of secops3.txt is %q, want reel 1's ten injections with %q after the third: %q", got, secops3KilledLine, want)
	}
}

func TestSecops3TranscriptShowsTheResume(t *testing.T) {
	got, ok := secops3Block(secops1Read(t, "docs", "media", "secops3.txt"), secops3Typed[2])
	if !ok {
		t.Error("secops3.txt has no capture block, the lines after the capture command")
		return
	}
	if !slices.Equal(got, secops3Pane) {
		t.Errorf("the capture block of secops3.txt is %q, want the replacement's own two lines %q", got, secops3Pane)
	}
}

var secops3EventHeader = regexp.MustCompile(`^TIME\s+SEV\s+KIND\s+SESSION\s+MESSAGE$`)

var secops3EventRow = regexp.MustCompile(`^<time>\s+info\s+session\.deleted\s+` + regexp.QuoteMeta(secops3Commander) + `\s+session deleted$`)

// The events block is the header and the one kill record, with the clock in the
// TIME column replaced by <time>. The ten log lines follow it, byte for byte
// reel 1's.
func TestSecops3TranscriptEndsOnTheKillRecordAndTheTenHops(t *testing.T) {
	block, ok := secops3Block(secops1Read(t, "docs", "media", "secops3.txt"), secops3Typed[3])
	if !ok {
		t.Error("secops3.txt has no events block, the lines after the events command")
		return
	}
	if len(block) != 2+len(secops1Hops) {
		t.Errorf("the events block and the log after it hold %d lines, want the header, the kill record and the %d hops: %q", len(block), len(secops1Hops), block)
		return
	}
	if !secops3EventHeader.MatchString(block[0]) {
		t.Errorf("the first line after the events command is %q, want the table header TIME, SEV, KIND, SESSION, MESSAGE", block[0])
	}
	if !secops3EventRow.MatchString(block[1]) {
		t.Errorf("the kill record is %q, want <time>, info, session.deleted, %s and \"session deleted\"", block[1], secops3Commander)
	}
	if got := block[2:]; !slices.Equal(got, secops1Hops) {
		t.Errorf("the log lines after the events block are %q, want reel 1's ten hops %q", got, secops1Hops)
	}
}

func TestSecops3TranscriptHoldsNoClockHostOrPath(t *testing.T) {
	text := secops1Read(t, "docs", "media", "secops3.txt")
	if text == "" {
		t.Error("secops3.txt is empty")
	}
	clock := regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}\b`)
	for i, line := range strings.Split(text, "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("secops3.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		if strings.Contains(line, "/tmp/") || strings.Contains(line, "/Users/") || strings.Contains(line, "(socket ") {
			t.Errorf("secops3.txt line %d shows a host path or a socket: %q", i+1, line)
		}
		if clock.MatchString(line) {
			t.Errorf("secops3.txt line %d shows a clock time, which differs on every run: %q", i+1, line)
		}
	}
}

// The two lines reel 3's script has beyond reel 1's: the calls that print the
// capture and the kill record. The kill record's clock is replaced by <time> in
// the transcript, by this filter and no other.
const (
	secops3CaptureLine = `  shown 30 capture ` + secops3Commander + ` -S 0 -E 1 || die "marvel capture failed"`
	secops3EventsLine  = `  shown 30 events --kind session.deleted | sed -E 's/^[0-9]{2}:[0-9]{2}:[0-9]{2}/<time>/' || die "marvel events failed"`
)

// secops3ScriptProblems holds reel 3's script to reel 1's: with the reel's own
// tokens replaced, its code lines are reel 1's plus the two named lines, once
// each, in this order, right after the driver call and before the log is
// written. Whole-line comments and blank lines are left out of the comparison.
func secops3ScriptProblems(one, three []string) []string {
	var p []string
	driver := slices.IndexFunc(three, func(l string) bool { return strings.Contains(l, "shown_driver 120 <n>") })
	if driver < 0 {
		return []string{"the script has no driver call, shown_driver 120 3"}
	}
	if driver+2 >= len(three) || three[driver+1] != secops3CaptureLine || three[driver+2] != secops3EventsLine {
		return []string{"the two lines after the driver call must be, in order, the capture call and the events call:\n" + secops3CaptureLine + "\n" + secops3EventsLine}
	}
	rest := slices.Concat(three[:driver+1], three[driver+3:])
	for _, d := range secops2ScriptDiffs(one, rest) {
		p = append(p, "beyond the two named lines, "+d)
	}
	return p
}

func TestSecops3ScriptIsReel1sScriptPlusTwoLines(t *testing.T) {
	one := secops2ScriptLines(secops1Read(t, "scripts", "secops1-transcript.sh"), 1, 10)
	three := secops2ScriptLines(secops1Read(t, "scripts", "secops3-transcript.sh"), 3, 10)
	if len(one) == 0 {
		t.Fatal("scripts/secops1-transcript.sh holds no code to compare against")
	}
	if len(three) == 0 {
		t.Error("scripts/secops3-transcript.sh holds no code, so it cannot be held to reel 1's")
		return
	}
	for _, p := range secops3ScriptProblems(one, three) {
		t.Errorf("scripts/secops3-transcript.sh: %s", p)
	}
}

func TestSecops3ScriptComparisonReadsWhatItClaims(t *testing.T) {
	base := []string{`echo "secops<n>-transcript: x"`, `  shown_driver 120 <n> | sed "s# (socket .*)\$##" || die "the reel driver failed"`, `  cat "$log"`}
	good := slices.Insert(slices.Clone(base), 2, secops3CaptureLine, secops3EventsLine)
	if p := secops3ScriptProblems(base, good); len(p) != 0 {
		t.Errorf("reel 1's lines plus the two named lines read as different: %q", p)
	}
	for name, bad := range map[string][]string{
		"no extra lines":      base,
		"the lines swapped":   slices.Insert(slices.Clone(base), 2, secops3EventsLine, secops3CaptureLine),
		"a changed filter":    slices.Insert(slices.Clone(base), 2, secops3CaptureLine, strings.Replace(secops3EventsLine, "<time>", "<t>", 1)),
		"a third extra line":  slices.Insert(slices.Clone(base), 2, secops3CaptureLine, secops3EventsLine, `  printf '%s\n' forged`),
		"a line before them":  slices.Insert(slices.Clone(base), 1, `  printf '%s\n' forged`, secops3CaptureLine, secops3EventsLine),
		"the lines after cat": slices.Concat(base, []string{secops3CaptureLine, secops3EventsLine}),
	} {
		if p := secops3ScriptProblems(base, bad); len(p) == 0 {
			t.Errorf("%s reads as reel 1's script plus the two named lines", name)
		}
	}
}

func TestSecops3ScriptShowsTheArgvThatRan(t *testing.T) {
	text := secops1Read(t, "scripts", "secops3-transcript.sh")
	if text == "" {
		t.Error("scripts/secops3-transcript.sh is empty, so it shows no command")
	}
	for _, p := range secops1ShownProblems(text) {
		t.Error(p)
	}
	if !strings.Contains(text, `secops3-transcript:`) || strings.Contains(text, "secops1-transcript:") {
		t.Error("scripts/secops3-transcript.sh does not speak as secops3-transcript, or still speaks as secops1-transcript")
	}
	fn := secops1ShownText(text)
	if fn == "" {
		t.Error("scripts/secops3-transcript.sh has no shown function to run")
		return
	}
	for _, args := range [][]string{
		{"capture", secops3Commander, "-S", "0", "-E", "1"},
		{"events", "--kind", "session.deleted"},
	} {
		for _, p := range secops1ShownRunProblems(t, fn, args) {
			t.Errorf("shown %q: %s", args, p)
		}
	}
}

// secops3SeatDownScript runs reel 3 on a live scratch daemon and prints the
// commander seats by name and the replacement's two top pane lines.
func secops3SeatDownScript() string {
	return secopsDriverUp + `
scripts/secops-reel.sh 3
echo "driver-status=$?"
echo "names-begin"
marvel get sessions --columns role,name 2>&1 | grep -i ' incident-response-commander'
echo "names-end"
echo "pane-begin"
marvel capture ` + secops3Commander + ` -S 0 -E 1 2>&1
echo "pane-end"
if declare -F secops_teardown >/dev/null; then secops_teardown; else tape_teardown; fi
sleep 1
`
}

// TestSecopsSeatDownResumes is the plan's test for reel 3. The premise comes
// first: the one-replica commander comes back under the name the premise check
// found, incident-response-commander-g1-0, and the test fails with the name it
// saw if that changed. Then the replacement's pane must print the journal line,
// and the transcript's capture block must show the same lines as the live pane.
func TestSecopsSeatDownResumes(t *testing.T) {
	t.Parallel()
	r := runSecopsReel(t, secops3SeatDownScript())
	text := r.output()
	// The premise comes before the driver's status: the driver's kill step waits
	// on the pane of the seat under its known name, so a replacement that comes
	// back under another name makes it exit nonzero, and the name the replacement
	// has must be reported in that case, not hidden behind the driver's timeout.
	names, ok := between(text, "names")
	if !ok {
		t.Fatalf("the run never listed the commander seats; output:\n%s", text)
	}
	var seen []string
	for _, line := range strings.Split(names, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			seen = append(seen, f[len(f)-1])
		}
	}
	if want := []string{"incident-response-commander-g1-0"}; !slices.Equal(seen, want) {
		t.Fatalf("premise: the replacement comes back as %q, but the premise check found %q; the reel's kill, wait and capture name that seat, so they need the name it has now", seen, want)
	}
	if !strings.Contains(text, "driver-status=0\n") {
		t.Fatalf("driver-status: scripts/secops-reel.sh 3 must run the reel and exit 0; output:\n%s", text)
	}
	pane, ok := between(text, "pane")
	if !ok {
		t.Fatalf("the run never printed the replacement's pane; output:\n%s", text)
	}
	var live []string
	for _, l := range strings.Split(strings.TrimSuffix(pane, "\n"), "\n") {
		live = append(live, strings.TrimRight(l, " "))
	}
	if !slices.Equal(live, secops3Pane) {
		t.Errorf("the replacement's pane starts %q, want its own \"ready\" and the journal line %q", live, secops3Pane)
	}
	shown, ok := secops3Block(secops1Read(t, "docs", "media", "secops3.txt"), secops3Typed[2])
	if !ok || !slices.Equal(shown, live) {
		t.Errorf("secops3.txt shows the replacement's pane as %q (found: %v), want the live pane's lines %q", shown, ok, live)
	}
}

// The pane's deadline (scripts/secops1-pane-deadline.sh, shared by the reels)
// ends a hung command within the Sleep the tape gives it. Reel 3 holds that for
// each of the four commands it types in view, by the same run as reel 1's: a
// stand-in that ignores TERM, with a child that does too, in a pane started as
// the tape starts it.
// secops3SleepAfter adds up the Sleep lines that follow the line typing cmd in
// view, up to the next Type or Hide. A tape that does not type cmd fails the
// test.
func secops3SleepAfter(t *testing.T, tape, cmd string) time.Duration {
	t.Helper()
	_, rest, ok := strings.Cut(tape, `Type "`+cmd+`" Enter`)
	if !ok {
		t.Fatalf("secops3.tape does not type %q in view", cmd)
	}
	var block []string
	for _, line := range strings.Split(rest, "\n") {
		if line == "Hide" || strings.HasPrefix(line, "Type") {
			break
		}
		block = append(block, line)
	}
	return secops1SleepTotal(strings.Join(block, "\n"))
}

func secops3Deadline(t *testing.T, name, cmd, hung string, files map[string]string) {
	t.Helper()
	limit := secops3SleepAfter(t, secops1Read(t, "docs", "media", "secops3.tape"), cmd)
	out, took, dir := secops1Pane(t, files, hung)
	if !strings.Contains(out, "went-on-42") || took > limit+2*time.Second {
		t.Errorf("%s-deadline: a %q that never returns held the pane for %s; it must be ended within the %s secops3.tape sleeps after it, output %q", name, cmd, took.Round(time.Second), limit, out)
	}
	if took < limit/2 {
		t.Errorf("%s-waits: %q was ended after %s of a %s slot; a healthy call needs time to answer", name, cmd, took.Round(time.Second), limit)
	}
	recorded, alive := secops1Alive(t, filepath.Join(dir, "pids"))
	if recorded != 2 || len(alive) != 0 {
		t.Errorf("%s-gone: want the hung stand-in and its child both ended with KILL; recorded %d, still running %v", name, recorded, alive)
	}
}

func TestSecops3TapeWorkRunsUnderADeadline(t *testing.T) {
	t.Parallel()
	const cmd = "marvel work examples/secops.toml"
	secops3Deadline(t, "work", cmd, cmd+"\necho went-on-$((40+2))\nexit\n", map[string]string{
		"bin/marvel": secops1HangWithChild,
		"bin/hang":   secops1Hang,
	})
}

func TestSecops3TapeDriverRunsUnderADeadline(t *testing.T) {
	t.Parallel()
	const cmd = "scripts/secops-reel.sh 3"
	secops3Deadline(t, "driver", cmd, "marvel work examples/secops.toml\n"+cmd+"\necho went-on-$((40+2))\nexit\n", map[string]string{
		"bin/marvel":     "#!/bin/bash\nexit 0\n",
		"bin/hang":       secops1Hang,
		cmd[:len(cmd)-2]: secops1HangWithChild,
	})
}

func TestSecops3TapeCaptureRunsUnderADeadline(t *testing.T) {
	t.Parallel()
	cmd := secops3Typed[2]
	secops3Deadline(t, "capture", cmd, cmd+"\necho went-on-$((40+2))\nexit\n", map[string]string{
		"bin/marvel": secops1HangWithChild,
		"bin/hang":   secops1Hang,
	})
}

func TestSecops3TapeEventsRunsUnderADeadline(t *testing.T) {
	t.Parallel()
	cmd := secops3Typed[3]
	secops3Deadline(t, "events", cmd, cmd+"\necho went-on-$((40+2))\nexit\n", map[string]string{
		"bin/marvel": secops1HangWithChild,
		"bin/hang":   secops1Hang,
	})
}

// The log pane's longest hop line must fit unclipped: reel 3's log lines are
// reel 1's, in a frame of the same size, so this reads the tape's own geometry.
func TestSecops3LongestHopFitsTheLogPane(t *testing.T) {
	tape := secops1Read(t, "docs", "media", "secops3.tape")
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
		t.Errorf("secops3.tape does not set its Width and FontSize (got %d, %d), so the log pane's width cannot be computed", width, font)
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
}

// reel3DesignSection returns the text of the design's "Reel 3" section, up to
// the next section, and false when there is none.
func reel3DesignSection(design string) (string, bool) {
	_, rest, ok := strings.Cut(design, "\nReel 3, \"Seat down\"")
	if !ok {
		return "", false
	}
	end := strings.Index(rest, "\nEach reel runs under 60 seconds.")
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

// Director ruled (2026-12-22) that the design says what the reel shows: beat 3
// is the capture of the replacement's pane, and beat 5 closes on the kill record
// with the spawn shown by the watch row.
func TestSecops3DesignMatchesTheReel(t *testing.T) {
	section, ok := reel3DesignSection(secops1Read(t, "docs", "design", "secops-demo-reels.md"))
	if !ok {
		t.Fatal("docs/design/secops-demo-reels.md has no Reel 3 section ending at \"Each reel runs under 60 seconds.\"")
	}
	for _, want := range []string{
		"marvel capture " + secops3Commander + " -S 0 -E 1",
		"marvel events --kind session.deleted",
		"watch row",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the Reel 3 section of docs/design/secops-demo-reels.md does not hold %q", want)
		}
	}
	if strings.Contains(section, "closes the reel on the kill and spawn records") {
		t.Error("the Reel 3 section still says marvel events closes the reel on the kill and spawn records; the reel closes on the kill record, and the watch row shows the spawn")
	}
}

// The helpers of scripts/secops-reel.sh run in the caller's shell, which may be
// a shell with set -u. macOS ships bash 3.2, where expanding an empty array
// under set -u is an error, and a teardown with no seat and no tmux server left
// reads three empty arrays. This runs the teardown under /bin/bash where that
// bash is older than 4.4; where it is not, the test is skipped and says so. CI
// runs it on macOS, where /bin/bash is 3.2, in its own step of the
// restructure-macos job in .github/workflows/ci.yml, through scripts/no-skips.sh,
// so a skip there fails the job.
func TestSecopsReelHelpersSurviveSetUOnBash32(t *testing.T) {
	const bash = "/bin/bash"
	out, err := exec.Command(bash, "-c", `echo "${BASH_VERSINFO[0]}.${BASH_VERSINFO[1]}"`).Output()
	if err != nil {
		t.Skipf("%s cannot run: %v", bash, err)
	}
	ver := strings.TrimSpace(string(out))
	if major, minor, _ := strings.Cut(ver, "."); major != "3" && major != "4" || major == "4" && minor != "0" && minor != "1" && minor != "2" && minor != "3" {
		t.Skipf("%s is bash %s, which expands an empty array under set -u; the check needs bash 3.2 to 4.3", bash, ver)
	}
	scratch := t.TempDir()
	tmux := filepath.Join(scratch, "t")
	if err := os.MkdirAll(tmux, 0o700); err != nil {
		t.Fatal(err)
	}
	script := `set -u; source scripts/secops-reel.sh; secops_teardown; echo "teardown-status=$?"`
	cmd := exec.Command(bash, "-c", script)
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + scratch, "TAPE_SCRATCH=" + scratch, "TMUX_TMPDIR=" + tmux}
	cmd.WaitDelay = 5 * time.Second
	b, _ := cmd.CombinedOutput()
	if strings.Contains(string(b), "unbound variable") || !strings.Contains(string(b), "teardown-status=0\n") {
		t.Errorf("secops_teardown under set -u on bash %s with no seat and no tmux server left must end with status 0 and no error; it printed:\n%s", ver, b)
	}
}

func TestSecops3ReadersReadWhatTheyClaim(t *testing.T) {
	transcript := "$ marvel work examples/secops.toml\nworkspace/secops ready\n$ scripts/secops-reel.sh 3\ninjected 1 bytes\n$ marvel events --kind session.deleted\nTIME  SEV\n<time> info\n"
	block, ok := secops3Block(transcript, "scripts/secops-reel.sh 3")
	if !ok || !slices.Equal(block, []string{"injected 1 bytes"}) {
		t.Errorf("driver block of a fixture: %q, %v", block, ok)
	}
	if _, ok := secops3Block(transcript, "marvel capture x"); ok {
		t.Error("a command the transcript does not show has a block")
	}
	row := "<time>    info  session.deleted  " + secops3Commander + "  session deleted"
	if !secops3EventRow.MatchString(row) || secops3EventRow.MatchString("10:03:35  info  session.deleted  "+secops3Commander+"  session deleted") {
		t.Error("the kill record reader does not read <time> as right and a clock as wrong")
	}
}
