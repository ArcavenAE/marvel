package main

import (
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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
// shows nothing but the prompt is the thing to prove. Row 1 is not checked: the
// wait before every Show already proves it holds a bare prompt, and the tape
// starts typing its first command there in the first frames.
//
// The terminal geometry is the same in all three tapes (the Set lines that
// TestTapesPinTheFrameGeometry holds), measured on the run 46328936295 and c3
// renders: the window bar dots end at y=19, the first text row spans y=46 to
// 63 and the next starts at y=66.
//
// Residual: ink is the mean of R, G and B above 8-bit 80, over a background
// near 23. Text in a dark colour (a dark blue is 79) would pass. The tapes set
// no Theme, and the default theme's text is bright. A solid cell of the cursor's
// size is skipped once per frame, so a leaked full-block glyph on its own would
// pass; the leaks seen so far are lines of text.
const (
	hiddenInkLuma     = 80 // 8-bit luma above which a pixel counts as ink; the background is about 23
	hiddenBelowRowY   = 66 // everything from here down is below the first text row
	hiddenCheckFrames = 12 // frames checked, about half a second

	// The first frame can hold the terminal cursor where it stood before the
	// screen was cleared, for one frame, below the first row (Tapes run
	// 46361122651, C3: 171 ink pixels, frames 02 to 12 clean). A block cursor is
	// one terminal cell, and the cell size follows from the tapes' font settings,
	// which TestTapesPinTheFrameGeometry holds (Set FontSize 14): 9 pixels wide
	// and 19 tall, measured on that frame. Change the font size and these two
	// numbers are measured again.
	hiddenCursorW = 9
	hiddenCursorH = 19
)

// hiddenFrameProblems reports ink below the first text row, where a clean
// first frame has none. One fully filled block of exactly one cell, the cursor,
// is not counted. Text is never a solid cell, so a character, a cell that is
// not full, a block of another size or a second block still counts.
func hiddenFrameProblems(img image.Image) []string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()-hiddenBelowRowY
	if h <= 0 {
		return nil
	}
	ink := make([]bool, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+hiddenBelowRowY+y).RGBA()
			ink[y*w+x] = (r+g+bl)/3>>8 > hiddenInkLuma
		}
	}
	below := 0
	skipped := false
	seen := make([]bool, len(ink))
	for start := range ink {
		if !ink[start] || seen[start] {
			continue
		}
		// One connected piece of ink (eight neighbours), with its bounding box.
		stack := []int{start}
		seen[start] = true
		size, x0, y0, x1, y1 := 0, w, h, -1, -1
		for len(stack) > 0 {
			p := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			px, py := p%w, p/w
			size++
			x0, y0, x1, y1 = min(x0, px), min(y0, py), max(x1, px), max(y1, py)
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					nx, ny := px+dx, py+dy
					if nx < 0 || ny < 0 || nx >= w || ny >= h {
						continue
					}
					if q := ny*w + nx; ink[q] && !seen[q] {
						seen[q] = true
						stack = append(stack, q)
					}
				}
			}
		}
		cursor := x1-x0+1 == hiddenCursorW && y1-y0+1 == hiddenCursorH && size == hiddenCursorW*hiddenCursorH
		if cursor && !skipped {
			skipped = true
			continue
		}
		below += size
	}
	if below == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d ink pixels below the first text row", below)}
}

func readHiddenFrame(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open frame: %w", err)
	}
	defer func() { _ = f.Close() }()
	img, err := png.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode frame %s: %w", path, err)
	}
	return img, nil
}

// hiddenDirProblems checks the first hiddenCheckFrames PNGs of dir, in name
// order. The workflow names them zero-padded (frame-01.png and on), so the name
// order is the frame order. A directory with fewer frames is an error.
func hiddenDirProblems(dir string) ([]string, error) {
	frames, err := filepath.Glob(filepath.Join(dir, "*.png"))
	if err != nil {
		return nil, fmt.Errorf("glob frames: %w", err)
	}
	if len(frames) < hiddenCheckFrames {
		return nil, fmt.Errorf("%s holds %d frames, want at least %d", dir, len(frames), hiddenCheckFrames)
	}
	sort.Strings(frames)
	var problems []string
	for i, path := range frames[:hiddenCheckFrames] {
		img, err := readHiddenFrame(path)
		if err != nil {
			return nil, err
		}
		for _, p := range hiddenFrameProblems(img) {
			problems = append(problems, fmt.Sprintf("frame %d (%s): %s; a hidden setup line is on screen", i, filepath.Base(path), p))
		}
	}
	return problems, nil
}

func mustReadHiddenFrame(t *testing.T, path string) image.Image {
	t.Helper()
	img, err := readHiddenFrame(path)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// TestHiddenFrameCheckFlagsTheLeakedSetup runs the frame check on a real frame
// of each kind: the first frame of the M3 render that leaked its setup (Tapes
// run 46328936295, converted to grey to keep the file small), and the first
// frame of a C3 render that shows the prompt and the first typed letter only.
func TestHiddenFrameCheckFlagsTheLeakedSetup(t *testing.T) {
	leak := mustReadHiddenFrame(t, filepath.Join("testdata", "tapes", "m3-first-frame-leak.png"))
	clean := mustReadHiddenFrame(t, filepath.Join("testdata", "tapes", "c3-first-frame-clean.png"))

	if got := hiddenFrameProblems(leak); len(got) != 1 {
		t.Errorf("the leaked M3 frame: want ink below the first row, got %v", got)
	}
	if got := hiddenFrameProblems(clean); len(got) != 0 {
		t.Errorf("the clean C3 frame: want no problem, got %v", got)
	}
}

// TestHiddenDirCheckReadsADirectoryOfFrames runs the directory check the way
// the workflow does, on twelve copies of each real frame under the workflow's
// frame names, and on too few frames.
func TestHiddenDirCheckReadsADirectoryOfFrames(t *testing.T) {
	fill := func(t *testing.T, fixture string, n int) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", "tapes", fixture))
		if err != nil {
			t.Fatalf("read %s: %v", fixture, err)
		}
		dir := t.TempDir()
		for i := range n {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("frame-%02d.png", i)), data, 0o600); err != nil {
				t.Fatalf("write frame %d: %v", i, err)
			}
		}
		return dir
	}

	got, err := hiddenDirProblems(fill(t, "m3-first-frame-leak.png", hiddenCheckFrames))
	if err != nil || len(got) != hiddenCheckFrames {
		t.Errorf("twelve leaked frames: want %d problems and no error, got %d problems, err %v", hiddenCheckFrames, len(got), err)
	}
	got, err = hiddenDirProblems(fill(t, "c3-first-frame-clean.png", hiddenCheckFrames))
	if err != nil || len(got) != 0 {
		t.Errorf("twelve clean frames: want no problem and no error, got %v, err %v", got, err)
	}
	if _, err = hiddenDirProblems(fill(t, "c3-first-frame-clean.png", hiddenCheckFrames-1)); err == nil {
		t.Errorf("eleven frames: want an error, got none")
	}
}

// hiddenFramesDir is a flag and not a variable because the package's TestMain
// scrubs the environment down to a short list (internal/homeguard).
var hiddenFramesDir = flag.String("tape-frames-dir", "", "directory of the first frames of a rendered tape, for TestRenderedFirstFramesShowNoHiddenSetup")

// TestRenderedFirstFramesShowNoHiddenSetup is the check the Tapes workflow runs
// after each render. -tape-frames-dir names a directory with the first frames
// of one render as PNGs, cut out with ffmpeg and named frame-01.png and on. Run
// by hand it skips; in the workflow the flag is always set, and a directory
// with too few frames fails.
func TestRenderedFirstFramesShowNoHiddenSetup(t *testing.T) {
	dir := *hiddenFramesDir
	if dir == "" {
		t.Skip("-tape-frames-dir is not set; the Tapes workflow sets it after each render")
	}
	problems, err := hiddenDirProblems(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// The frame check's pixel bands were measured on tapes that set these four
// values and no Theme. A tape that changes one moves the first text row or the
// text colour, and the bands must be measured again.
func TestTapesPinTheFrameGeometry(t *testing.T) {
	pinned := []string{"Set Width 1300", "Set Height 900", "Set FontSize 14", "Set Padding 16"}
	for _, name := range hiddenTapes {
		t.Run(name, func(t *testing.T) {
			have := map[string]bool{}
			for _, c := range hiddenCommands(readHiddenTape(t, name)) {
				have[c.text] = true
				if strings.HasPrefix(c.text, "Set Theme") {
					t.Errorf("%s.tape line %d sets a Theme; measure the frame check's bands again, then update this test", name, c.line)
				}
			}
			for _, want := range pinned {
				if !have[want] {
					t.Errorf("%s.tape has no %q; measure the frame check's bands again, then update this test", name, want)
				}
			}
		})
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
			order := []string{
				"- name: Render the tape",
				"- name: Cut the first frames out of the render",
				"- name: Keep the media",
				"- name: Keep the first frames",
				"- name: Check the first frames for hidden setup",
			}
			at := make([]int, len(order))
			for i, name := range order {
				at[i] = strings.Index(body, name)
				if at[i] < 0 {
					t.Fatalf("%s has no step %q", job, name)
				}
				if i > 0 && at[i] <= at[i-1] {
					t.Errorf("%s: step %q must come after %q, so a failing check keeps the media and the frames", job, name, order[i-1])
				}
			}
			stepText := func(i int) string {
				end := len(body)
				if i+1 < len(order) {
					end = at[i+1]
				}
				return body[at[i]:end]
			}
			for _, want := range []string{"ffmpeg", "out/${TAPE}.mp4", "frame-%02d.png"} {
				if !strings.Contains(stepText(1), want) {
					t.Errorf("%s: the cut step does not mention %q", job, want)
				}
			}
			for _, want := range []string{"-tape-frames-dir", "TestRenderedFirstFramesShowNoHiddenSetup"} {
				if !strings.Contains(body[at[4]:], want) {
					t.Errorf("%s: the check step does not mention %q", job, want)
				}
			}
		})
	}
}
