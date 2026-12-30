package main

import (
	"strconv"
	"testing"
)

// The first frame of a render can be a paint from before the hidden `clear`
// finished. Tapes run 46361122651 failed C3 twice at "Check the first frames for
// hidden setup": attempt 1 recorded one stale cursor block on a cleared screen,
// attempt 2 recorded the whole hidden setup and a half typed `clear`. vhs
// v0.12.1 explains how both can happen. Wait+Screen reads xterm.js's text buffer
// (testing.go, Buffer), and a frame is read from two canvases, the cursor layer
// and then the text layer, on the next 20 ms tick after Show (vhs.go, Record).
// Nothing makes Wait or Show wait for the canvases to paint. A hidden Sleep
// between the wait and the first Show is wall-clock time for them to catch up,
// and it is not recorded because the recording is paused.
//
// The lag is in xterm.js under headless Chrome and nothing in vhs bounds it, so
// 500 ms is a margin chosen from two failing frames, not a measured limit.

const settleSleepLine = "Sleep 500ms"

// tapeSettleProblems reports a first Show that does not come right after the
// settle Sleep. The shape before it (clear, then the wait) is held for every
// Show by hiddenSettleProblems.
func tapeSettleProblems(tape string) []string {
	cmds := hiddenCommands(tape)
	for i, c := range cmds {
		if c.text != "Show" {
			continue
		}
		if i == 0 || cmds[i-1].text != settleSleepLine {
			return []string{"line " + strconv.Itoa(c.line) + ": the first Show is not right after `" + settleSleepLine + "`, so the first recorded frame can be a paint from before the clear finished"}
		}
		return nil
	}
	return nil
}

func TestTapesSettleBeforeTheFirstShow(t *testing.T) {
	for _, name := range hiddenTapes {
		t.Run(name, func(t *testing.T) {
			for _, p := range tapeSettleProblems(readHiddenTape(t, name)) {
				t.Errorf("%s.tape %s", name, p)
			}
		})
	}
}

func TestTapeSettleReaderReadsWhatItClaims(t *testing.T) {
	good := "Hide\n" + hiddenClearLine + "\n" + hiddenSettleLine + "\n" + settleSleepLine + "\nShow\n"
	cases := []struct {
		name string
		tape string
		want int
	}{
		{"wait, settle Sleep, Show", good, 0},
		{"later Shows need no Sleep", good + "Hide\n" + hiddenClearLine + "\n" + hiddenSettleLine + "\nShow\n", 0},
		{"no Sleep", "Hide\n" + hiddenClearLine + "\n" + hiddenSettleLine + "\nShow\n", 1},
		{"a longer Sleep", "Hide\n" + hiddenClearLine + "\n" + hiddenSettleLine + "\nSleep 1s\nShow\n", 1},
		{"the Sleep before the wait", "Hide\n" + hiddenClearLine + "\nSleep 500ms\n" + hiddenSettleLine + "\nShow\n", 1},
		{"the first Show bare and a later one with the Sleep", "Hide\n" + hiddenClearLine + "\n" + hiddenSettleLine + "\nShow\n" + good, 1},
		{"a tape with no Show", "Hide\nType `x` Enter\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := tapeSettleProblems(c.tape); len(got) != c.want {
				t.Errorf("got %d problems, want %d: %v", len(got), c.want, got)
			}
		})
	}
}
