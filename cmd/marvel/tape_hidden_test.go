package main

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The tapes type their setup between Hide and Show. VHS stops recording at
// Hide and does not stop the shell, so the typed lines are still on the
// terminal screen when Show starts recording again, unless the screen was
// cleared and the clear has finished. A `Type "clear" Enter` right before Show
// does not wait for the clear: the first frames of the M3 render showed the
// guard, the exports, the mkdir and the daemon start (Tapes run 46328936295).
// These tests hold the cure: every Show comes after a clear and a wait on the
// cleared screen, and the rendered first frames are checked for ink.

const (
	hiddenClearLine = `Type "clear" Enter`
	// hiddenSettleRegex is what the wait matches. VHS reads the screen as the
	// terminal's rows, each with its trailing spaces cut, joined by newlines
	// (vhs v0.12.1 testing.go, Buffer), so a cleared screen under a "$ " prompt
	// is "$" and then only newlines. A line that still holds a typed command
	// does not match, and neither does a prompt that is not on the first row.
	hiddenSettleRegex = `\A\$\n*\z`
	hiddenSettleLine  = `Wait+Screen@2m /` + hiddenSettleRegex + `/`
)

var hiddenTapes = []string{"m3", "e1", "c3"}

// hiddenCommands returns the tape's command lines, without blank lines and
// comments, each with its line number in the file.
type hiddenCmd struct {
	line int
	text string
}

func hiddenCommands(tape string) []hiddenCmd {
	var out []hiddenCmd
	for i, raw := range strings.Split(tape, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, hiddenCmd{line: i + 1, text: line})
	}
	return out
}

// hiddenSettleProblems names every Show that does not come right after the
// clear and the wait on the cleared screen.
func hiddenSettleProblems(tape string) []string {
	var problems []string
	cmds := hiddenCommands(tape)
	for i, c := range cmds {
		if c.text != "Show" {
			continue
		}
		switch {
		case i < 2:
			problems = append(problems, fmt.Sprintf("line %d: Show with no clear and wait before it", c.line))
		case cmds[i-1].text != hiddenSettleLine:
			problems = append(problems, fmt.Sprintf("line %d: Show is not right after %s, got %q", c.line, hiddenSettleLine, cmds[i-1].text))
		case cmds[i-2].text != hiddenClearLine:
			problems = append(problems, fmt.Sprintf("line %d: the wait is not right after %s, got %q", cmds[i-1].line, hiddenClearLine, cmds[i-2].text))
		}
	}
	return problems
}

func readHiddenTape(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "media", name+".tape"))
	if err != nil {
		t.Fatalf("read tape %s: %v", name, err)
	}
	return string(data)
}

func TestTapesClearAndWaitBeforeEveryShow(t *testing.T) {
	for _, name := range hiddenTapes {
		t.Run(name, func(t *testing.T) {
			tape := readHiddenTape(t, name)
			if !strings.Contains(tape, "\nShow\n") {
				t.Fatalf("%s.tape has no Show line; the check would pass on nothing", name)
			}
			for _, p := range hiddenSettleProblems(tape) {
				t.Errorf("%s.tape %s: typed setup can still be on screen when recording starts", name, p)
			}
		})
	}
}

func TestHiddenSettleGuardReadsWhatItClaims(t *testing.T) {
	good := "Hide\nType `x` Enter\n" + hiddenClearLine + "\n" + hiddenSettleLine + "\nShow\n"
	cases := []struct {
		name string
		tape string
		want int
	}{
		{"clear then wait then Show", good, 0},
		{"two good blocks", good + "Type \"a\" Enter\n" + good, 0},
		{"comments and blanks between are not commands", "Hide\n" + hiddenClearLine + "\n# why\n\n" + hiddenSettleLine + "\n\nShow\n", 0},
		{"no clear", "Hide\nType `x` Enter\nShow\n", 1},
		{"clear but no wait", "Hide\n" + hiddenClearLine + "\nShow\n", 1},
		{"wait before the clear", "Hide\n" + hiddenSettleLine + "\n" + hiddenClearLine + "\nShow\n", 1},
		{"a sleep is not a wait", "Hide\n" + hiddenClearLine + "\nSleep 1s\nShow\n", 1},
		{"another regex", "Hide\n" + hiddenClearLine + "\nWait+Screen@2m /\\$/\nShow\n", 1},
		{"one good block and one bad", good + "Hide\n" + hiddenClearLine + "\nShow\n", 1},
		{"a tape with no Show", "Hide\nType `x` Enter\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := hiddenSettleProblems(c.tape); len(got) != c.want {
				t.Errorf("got %d problems, want %d: %v", len(got), c.want, got)
			}
		})
	}
}

// hiddenScreen builds the text VHS matches a Wait+Screen regex against: the
// terminal's rows, each with trailing spaces cut, joined by newlines.
func hiddenScreen(rows ...string) string {
	const termRows = 50
	lines := make([]string, termRows)
	for i := range lines {
		if i < len(rows) {
			lines[i] = strings.TrimRight(rows[i], " ")
		}
	}
	return strings.Join(lines, "\n")
}

func TestHiddenSettleRegexMatchesOnlyAClearedScreen(t *testing.T) {
	rx, err := regexp.Compile(hiddenSettleRegex)
	if err != nil {
		t.Fatalf("compile %q: %v", hiddenSettleRegex, err)
	}
	cases := []struct {
		name   string
		screen string
		want   bool
	}{
		{"prompt alone on the first row", hiddenScreen("$ "), true},
		{"prompt with no trailing space", hiddenScreen("$"), true},
		{"the typed clear still on screen", hiddenScreen("$ clear"), false},
		{"setup lines above the prompt", hiddenScreen("> export PS1=x", "$ "), false},
		{"setup output left behind", hiddenScreen("$ ", "[1] 5998"), false},
		{"prompt on the second row", hiddenScreen("", "$ "), false},
		{"an empty screen", hiddenScreen(), false},
		{"a different prompt", hiddenScreen("> "), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := rx.MatchString(c.screen); got != c.want {
				t.Errorf("%q matched = %v, want %v", c.screen[:min(len(c.screen), 40)], got, c.want)
			}
		})
	}
}

// The rendered media is checked by its first frames. vhs-action installs
// ffmpeg, which cuts the frames out of the mp4; this test reads the frames as
// images. It reads ink, not text: a pixel clearly lighter than the terminal
// background. Reading the text of a frame would need OCR, and a frame that
// shows nothing but the prompt is the thing to prove. The terminal geometry is
// the same in all three tapes (Width 1300, Height 900, FontSize 14, Padding 16,
// Colorful window bar), measured on the run 46328936295 and c3 renders: the
// window bar dots end at y=19, the first text row spans y=46 to 63 and the next
// starts at y=66, and the prompt and its cursor end before x=48.
const (
	hiddenInkLuma     = 80 // 8-bit luma above which a pixel counts as ink; the background is about 23
	hiddenBelowRowY   = 66 // everything from here down is below the first text row
	hiddenFirstRowTop = 40 // the first text row, under the window bar
	hiddenPromptEndX  = 60 // right of the prompt and its cursor, where a typed line would show
	hiddenCheckFrames = 12 // frames checked below the first row, about half a second
)

// hiddenFrameProblems reports ink where a clean first frame has none. Frame 0
// is also checked on the first row right of the prompt; later frames are not,
// since the tape starts typing its first command there.
func hiddenFrameProblems(img image.Image, first bool) []string {
	b := img.Bounds()
	ink := func(x, y int) bool {
		r, g, bl, _ := img.At(x, y).RGBA()
		return (r+g+bl)/3>>8 > hiddenInkLuma
	}
	var problems []string
	below := 0
	for y := b.Min.Y + hiddenBelowRowY; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if ink(x, y) {
				below++
			}
		}
	}
	if below > 0 {
		problems = append(problems, fmt.Sprintf("%d ink pixels below the first text row", below))
	}
	if first {
		row := 0
		for y := b.Min.Y + hiddenFirstRowTop; y < b.Min.Y+hiddenBelowRowY; y++ {
			for x := b.Min.X + hiddenPromptEndX; x < b.Max.X; x++ {
				if ink(x, y) {
					row++
				}
			}
		}
		if row > 0 {
			problems = append(problems, fmt.Sprintf("%d ink pixels on the first text row right of the prompt", row))
		}
	}
	return problems
}

func readHiddenFrame(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open frame: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode frame %s: %v", path, err)
	}
	return img
}

// TestHiddenFrameCheckFlagsTheLeakedSetup runs the frame check on a real frame
// of each kind: the first frame of the M3 render that leaked its setup (Tapes
// run 46328936295, converted to grey to keep the file small), and the first
// frame of a C3 render that shows the prompt alone.
func TestHiddenFrameCheckFlagsTheLeakedSetup(t *testing.T) {
	leak := readHiddenFrame(t, filepath.Join("testdata", "tapes", "m3-first-frame-leak.png"))
	clean := readHiddenFrame(t, filepath.Join("testdata", "tapes", "c3-first-frame-clean.png"))

	if got := hiddenFrameProblems(leak, true); len(got) != 2 {
		t.Errorf("the leaked M3 frame: want ink below the first row and on it, got %v", got)
	}
	if got := hiddenFrameProblems(leak, false); len(got) != 1 {
		t.Errorf("the leaked M3 frame, as a later frame: want ink below the first row, got %v", got)
	}
	if got := hiddenFrameProblems(clean, true); len(got) != 0 {
		t.Errorf("the clean C3 frame: want no problem, got %v", got)
	}
}

// TestRenderedFirstFramesShowNoHiddenSetup is the check the Tapes workflow runs
// after each render. TAPE_FRAMES_DIR holds the first frames of one render as
// PNGs, in order, cut out with ffmpeg. Run by hand it skips; in the workflow the
// variable is always set, and a directory with too few frames fails.
func TestRenderedFirstFramesShowNoHiddenSetup(t *testing.T) {
	dir := os.Getenv("TAPE_FRAMES_DIR")
	if dir == "" {
		t.Skip("TAPE_FRAMES_DIR is not set; the Tapes workflow sets it after each render")
	}
	frames, err := filepath.Glob(filepath.Join(dir, "*.png"))
	if err != nil {
		t.Fatalf("glob frames: %v", err)
	}
	if len(frames) < hiddenCheckFrames {
		t.Fatalf("%s holds %d frames, want at least %d", dir, len(frames), hiddenCheckFrames)
	}
	for i, path := range frames[:hiddenCheckFrames] {
		for _, p := range hiddenFrameProblems(readHiddenFrame(t, path), i == 0) {
			t.Errorf("frame %d (%s): %s; a hidden setup line is on screen", i, filepath.Base(path), p)
		}
	}
}

// The Tapes workflow cuts the first frames out of each render and runs the
// check above, in the Ubuntu job and the macOS job alike.
func TestTapesWorkflowChecksTheFirstFramesOfEveryRender(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "tapes.yml"))
	if err != nil {
		t.Fatalf("read tapes.yml: %v", err)
	}
	wf := string(data)
	for _, job := range []string{"render", "render-macos"} {
		t.Run(job, func(t *testing.T) {
			start := strings.Index(wf, "\n  "+job+":\n")
			if start < 0 {
				t.Fatalf("no %s job in tapes.yml", job)
			}
			body := wf[start+1:]
			if next := regexp.MustCompile(`\n  [a-z-]+:\n`).FindStringIndex(body[1:]); next != nil {
				body = body[:next[0]+1]
			}
			render := strings.Index(body, "- name: Render the tape")
			check := strings.Index(body, "- name: Check the first frames for hidden setup")
			keep := strings.Index(body, "- name: Keep the media")
			if check < 0 {
				t.Fatalf("%s has no step named %q", job, "Check the first frames for hidden setup")
			}
			if render < 0 || keep < 0 || check <= render || keep <= check {
				t.Errorf("%s: the check step must sit between Render the tape and Keep the media (render %d, check %d, keep %d)", job, render, check, keep)
			}
			step := body[check:keep]
			for _, want := range []string{"ffmpeg", "TAPE_FRAMES_DIR", "TestRenderedFirstFramesShowNoHiddenSetup", "out/${TAPE}.mp4"} {
				if !strings.Contains(step, want) {
					t.Errorf("%s: the check step does not mention %q", job, want)
				}
			}
		})
	}
}
