package tmux

import (
	"path/filepath"
	"strings"

	"github.com/arcavenae/marvel/internal/proctable"
)

// foregroundOf names the program in the foreground process group of the
// terminal tty, from a kernel process list. It takes the group leader, or
// failing that any member, of the foreground group, and drops a login shell's
// leading dash. Empty when no process of the terminal is in its foreground
// group.
func foregroundOf(procs []proctable.Proc, tty uint64) string {
	member := ""
	for _, p := range procs {
		if p.Tty != tty || p.Pgid != p.Tpgid || p.Tpgid == 0 || p.Tpgid == -1 {
			continue
		}
		name := strings.TrimPrefix(filepath.Base(p.Comm), "-")
		if p.Pid == p.Tpgid {
			return name
		}
		if member == "" {
			member = name
		}
	}
	return member
}
