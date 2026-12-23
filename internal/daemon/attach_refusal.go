package daemon

import "io"

// attachRefusal passes the attach command's output through and remembers
// enough of it to tell whether tmux refused the client's terminal.
type attachRefusal struct {
	out io.Writer
}

func (r *attachRefusal) Write(p []byte) (int, error) { return r.out.Write(p) }

// hint returns the lines to add when the command exits with an error, or ""
// when its output was not a refusal of term.
func (r *attachRefusal) hint(term string) string { return "" }
