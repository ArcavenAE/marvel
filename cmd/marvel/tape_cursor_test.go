package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// The first frame of a render can show the terminal cursor where it stood
// before the screen was cleared, one frame before it is repainted next to the
// prompt. Tapes run 46361122651 (C3, macOS) failed on exactly that: frame-01.png
// held a prompt on the first row and one solid block lower down, 171 ink pixels
// from nothing else, and frames 02 to 12 were clean. A block cursor at the
// tapes' pinned font size (Set FontSize 14, held by TestTapesPinTheFrameGeometry)
// is one terminal cell, 9 pixels wide and 19 tall in that render, and 9 * 19 = 171.
// Text is never a solid cell, so the frame check skips one fully filled block of
// that size below the first row and still fails on text, a cell that is not full
// and a second block.

const (
	cursorTestW = 9  // cell width in pixels at FontSize 14, measured on frame-01.png of run 46361122651
	cursorTestH = 19 // cell height, same frame
)

// cursorFrame is a terminal-coloured frame with no ink.
func cursorFrame() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 1300, 900))
	bg := color.RGBA{R: 23, G: 23, B: 23, A: 255}
	for y := 0; y < 900; y++ {
		for x := 0; x < 1300; x++ {
			img.SetRGBA(x, y, bg)
		}
	}
	return img
}

func cursorInk(img *image.RGBA, x, y int) {
	img.SetRGBA(x, y, color.RGBA{R: 220, G: 220, B: 220, A: 255})
}

// cursorBlock paints a filled w x h block of ink with its top left at x, y.
func cursorBlock(img *image.RGBA, x, y, w, h int) {
	for j := 0; j < h; j++ {
		for i := 0; i < w; i++ {
			cursorInk(img, x+i, y+j)
		}
	}
}

func TestHiddenFrameCheckSkipsAStaleCursorBlock(t *testing.T) {
	stale := mustReadHiddenFrame(t, filepath.Join("testdata", "tapes", "c3-first-frame-stale-cursor.png"))
	if got := hiddenFrameProblems(stale); len(got) != 0 {
		t.Errorf("frame-01.png of run 46361122651 (a prompt and one cursor block): want no problem, got %v", got)
	}

	one := cursorFrame()
	cursorBlock(one, 93, 173, cursorTestW, cursorTestH)
	if got := hiddenFrameProblems(one); len(got) != 0 {
		t.Errorf("one filled %dx%d block below the first row: want no problem, got %v", cursorTestW, cursorTestH, got)
	}
}

func TestHiddenFrameCheckStillFailsOnWhatIsNotACursor(t *testing.T) {
	// A one-character stand-in for text: the outline of a cell, a ring and not a
	// solid block, with a stroke through it.
	text := cursorFrame()
	for i := 0; i < cursorTestW; i++ {
		cursorInk(text, 93+i, 173)
		cursorInk(text, 93+i, 173+cursorTestH-1)
	}
	for j := 0; j < cursorTestH; j++ {
		cursorInk(text, 93, 173+j)
		cursorInk(text, 93+cursorTestW-1, 173+j)
	}

	holed := cursorFrame()
	cursorBlock(holed, 93, 173, cursorTestW, cursorTestH)
	holed.SetRGBA(97, 180, color.RGBA{R: 23, G: 23, B: 23, A: 255})

	narrow := cursorFrame()
	cursorBlock(narrow, 93, 173, cursorTestW-1, cursorTestH)

	short := cursorFrame()
	cursorBlock(short, 93, 173, cursorTestW, cursorTestH-1)

	wide := cursorFrame()
	cursorBlock(wide, 93, 173, cursorTestW+1, cursorTestH)

	touching := cursorFrame()
	cursorBlock(touching, 93, 173, cursorTestW, cursorTestH)
	cursorInk(touching, 93+cursorTestW, 173)

	twoBlocks := cursorFrame()
	cursorBlock(twoBlocks, 93, 173, cursorTestW, cursorTestH)
	cursorBlock(twoBlocks, 400, 300, cursorTestW, cursorTestH)

	blockAndText := cursorFrame()
	cursorBlock(blockAndText, 93, 173, cursorTestW, cursorTestH)
	cursorInk(blockAndText, 600, 500)

	cases := []struct {
		name string
		img  image.Image
		want int // ink pixels the problem line reports
	}{
		{"a cell-sized outline, as one character of text", text, 2*cursorTestW + 2*(cursorTestH-2)},
		{"a block with one pixel missing", holed, cursorTestW*cursorTestH - 1},
		{"a block one pixel too narrow", narrow, (cursorTestW - 1) * cursorTestH},
		{"a block one pixel too short", short, cursorTestW * (cursorTestH - 1)},
		{"a block one pixel too wide", wide, (cursorTestW + 1) * cursorTestH},
		{"a block with one ink pixel touching it", touching, cursorTestW*cursorTestH + 1},
		{"two blocks, only one of which is skipped", twoBlocks, cursorTestW * cursorTestH},
		{"a block and a separate ink pixel", blockAndText, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := hiddenFrameProblems(c.img)
			want := fmt.Sprintf("%d ink pixels below the first text row", c.want)
			if len(got) != 1 || got[0] != want {
				t.Errorf("want [%q], got %v", want, got)
			}
		})
	}
}

// A block on the first text row is not below it, so it never counted; the check
// is unchanged there.
func TestHiddenFrameCheckIgnoresInkOnTheFirstRow(t *testing.T) {
	img := cursorFrame()
	cursorBlock(img, 40, 46, cursorTestW, cursorTestH)
	if got := hiddenFrameProblems(img); len(got) != 0 {
		t.Errorf("a block on the first text row: want no problem, got %v", got)
	}
}

// The workflow checks twelve frames; twelve copies of the stale frame pass, and
// the leaked M3 frame still fails in all twelve (TestHiddenDirCheckReadsADirectoryOfFrames).
func TestHiddenDirCheckPassesTheStaleCursorFrame(t *testing.T) {
	dir := t.TempDir()
	for i := range hiddenCheckFrames {
		img := cursorFrame()
		cursorBlock(img, 93, 173, cursorTestW, cursorTestH)
		path := filepath.Join(dir, fmt.Sprintf("frame-%02d.png", i+1))
		if err := writeCursorPNG(path, img); err != nil {
			t.Fatal(err)
		}
	}
	got, err := hiddenDirProblems(dir)
	if err != nil || len(got) != 0 {
		t.Errorf("twelve frames with one cursor block: want no problem and no error, got %v, err %v", got, err)
	}
}

func writeCursorPNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create frame: %w", err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		return fmt.Errorf("encode frame: %w", err)
	}
	return f.Close()
}
