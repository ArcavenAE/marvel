package daemon

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

const xtermHint = "marvel: tmux on this host could not use terminal xterm.\r\n" +
	"marvel: to attach with a generic terminal: TERM=xterm-256color marvel attach ...\r\n"

// tmuxRefusals are the five lines tmux prints when it cannot use a terminal,
// as they arrive from the pty.
var tmuxRefusals = []string{
	"missing or unsuitable terminal: xterm\r\n",
	"can't use hardcopy terminal: xterm\r\n",
	"can't find terminfo database\r\n",
	"open terminal failed: terminal does not support clear\r\n",
	"open terminal failed: terminal does not support cup\r\n",
}

// hintFor feeds the chunks to a matcher, checks that every byte passed through
// and returns what the matcher would add.
func hintFor(t *testing.T, chunks ...string) string {
	t.Helper()
	var through bytes.Buffer
	m := &attachRefusal{out: &through}
	for _, c := range chunks {
		if n, err := m.Write([]byte(c)); err != nil || n != len(c) {
			t.Fatalf("Write = %d, %v, want %d, nil", n, err, len(c))
		}
	}
	if through.String() != strings.Join(chunks, "") {
		t.Fatalf("passed through %q, want the input unchanged", through.String())
	}
	return m.hint("xterm")
}

// Each of tmux's five refusals is recognized however the reads split it.
func TestAttachRefusalRecognizesTmuxsFiveHoweverSplit(t *testing.T) {
	for _, line := range tmuxRefusals {
		for i := 0; i <= len(line); i++ {
			if got := hintFor(t, line[:i], line[i:]); got != xtermHint {
				t.Errorf("%q split at %d: hint = %q, want %q", line, i, got, xtermHint)
				break
			}
		}
	}
}

// A refusal's text inside anything else is not a refusal.
func TestAttachRefusalIgnoresTheTextInOtherOutput(t *testing.T) {
	line := tmuxRefusals[0]
	if got := hintFor(t, line); got != xtermHint {
		t.Fatalf("control: hint for the bare line = %q, want %q", got, xtermHint)
	}
	// The longest output that still counts is 4095 bytes.
	pad := strings.Repeat("x", 4095-len(line)-2) + "\r\n"
	if got := hintFor(t, pad, line); got != xtermHint {
		t.Errorf("4095 bytes of output: hint = %q, want %q", got, xtermHint)
	}
	for name, chunks := range map[string][]string{
		"other text":              {"can't find pane: %9999\r\n"},
		"in the middle of a line": {"log: " + line},
		"more text on the line":   {"missing or unsuitable terminal: xterm, it said\r\n"},
		"another terminal's name": {"missing or unsuitable terminal: vt100\r\n"},
		"no end of line":          {strings.TrimSuffix(line, "\r\n")},
		"on a drawn screen":       {"\x1b[H\x1b[2Jpane\r\n" + line},
		"before a drawn screen":   {line, "\x1b[H\x1b[2J"},
		"4096 bytes of output":    {"x", pad, line},
		"ahead of long output":    {line, strings.Repeat("y\r\n", 2000)},
	} {
		if got := hintFor(t, chunks...); got != "" {
			t.Errorf("%s: hint = %q, want none", name, got)
		}
	}
}

// channelOutput runs script as the attach command and returns all the channel
// carried before it closed.
func channelOutput(t *testing.T, script string) string {
	t.Helper()
	r := newAttachRigGate(t, ScopeAdmin, true, shellCommand(script))
	ch := startAttach(t, r)
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(ch)
		done <- string(b)
	}()
	select {
	case out := <-done:
		return out
	case <-time.After(10 * time.Second):
		t.Fatalf("channel of %q did not close within 10s", script)
		return ""
	}
}

const refusalScript = `printf 'missing or unsuitable terminal: xterm\n'; `

// The lines follow tmux's own, and only when the command failed.
func TestAttachChannelSaysWhatToTypeAfterARefusal(t *testing.T) {
	want := tmuxRefusals[0] + xtermHint
	if got := channelOutput(t, refusalScript+"exit 1"); got != want {
		t.Errorf("after a refusal the channel carried %q, want %q", got, want)
	}
	if got := channelOutput(t, refusalScript+"exit 0"); got != tmuxRefusals[0] {
		t.Errorf("after a clean exit the channel carried %q, want %q", got, tmuxRefusals[0])
	}
}
