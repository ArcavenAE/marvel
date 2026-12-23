package daemon

import (
	"bytes"
	"io"
	"slices"
	"strings"
)

// This file tells a user what to type when tmux on the daemon's host refuses
// their terminal (docs/design/attach-client-terminfo.md, section 6). The
// daemon does not swap the terminal itself.

// attachRefusalLimit bounds the output a refusal can be found in. A refusal is
// one short line; an attach that got further has usually written more.
const attachRefusalLimit = 4096

// attachRefusal passes the attach command's output through and remembers
// enough of it to tell whether tmux refused the client's terminal.
type attachRefusal struct {
	out  io.Writer
	seen []byte
	long bool
}

func (r *attachRefusal) Write(p []byte) (int, error) {
	if !r.long {
		if len(r.seen)+len(p) >= attachRefusalLimit {
			r.long, r.seen = true, nil
		} else {
			r.seen = append(r.seen, p...)
		}
	}
	return r.out.Write(p)
}

// hint returns the lines to add when the command exits with an error, or ""
// when its output was not a refusal of term.
//
// A pane can show a refusal's text, so it counts only as a whole line, in
// output under the limit that holds no escape byte: tmux draws a screen with
// escape sequences and prints a refusal without any.
func (r *attachRefusal) hint(term string) string {
	if r.long || bytes.IndexByte(r.seen, 0x1b) >= 0 {
		return ""
	}
	// The first three come from the tmux client as they are, the last two
	// from the server.
	refusals := []string{
		"missing or unsuitable terminal: " + term,
		"can't use hardcopy terminal: " + term,
		"can't find terminfo database",
		"open terminal failed: terminal does not support clear",
		"open terminal failed: terminal does not support cup",
	}
	lines := strings.Split(string(r.seen), "\n")
	// What follows the last newline is not a whole line.
	for _, line := range lines[:len(lines)-1] {
		if slices.Contains(refusals, strings.TrimSuffix(line, "\r")) {
			// The client's terminal is in raw mode.
			return "marvel: tmux on this host could not use terminal " + term + ".\r\n" +
				"marvel: to attach with a generic terminal: TERM=xterm-256color marvel attach ...\r\n"
		}
	}
	return ""
}
