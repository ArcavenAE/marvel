package tmux

import "github.com/arcavenae/marvel/internal/proctable"

// foregroundOf names the program in the foreground process group of the
// terminal tty, from a kernel process list.
func foregroundOf(procs []proctable.Proc, tty uint64) string {
	return ""
}
