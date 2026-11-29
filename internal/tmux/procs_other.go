//go:build !darwin

package tmux

import (
	"context"
	"strings"

	"github.com/arcavenae/marvel/internal/proctable"
)

// defaultProcList lists this user's tmux processes as `ps -axo pid,args` would,
// read from the kernel with no ps. carriesSocket, the one reader of the list,
// ignores every other program. tmux renames its kernel name to "tmux: server"
// or "tmux: client", so the match is by prefix, as tmuxtest/sweep.go does.
func defaultProcList(ctx context.Context) ([]byte, error) {
	return proctable.ArgsLines(ctx, func(comm string) bool { return strings.HasPrefix(comm, "tmux") })
}
