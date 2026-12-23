package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A codex launch under a write rule (docs/design/seat-write-scope.md section
// 6). macOS refuses a sandbox inside a sandbox, so codex's own is turned off
// only when marvel says the staged profile holds both the write rule and the
// privacy deny (LaunchContext.WriteScoped).

// codexNoDaemon keeps the terminal form from attaching to a server left in its
// home.
const codexNoDaemon = "--no-daemon"

// codexScopedArgs is the posture of a write-scoped launch, in place of the
// flags a role's permissions map to.
func codexScopedArgs(ctx *LaunchContext, binary string, headless bool) []string {
	args := []string{"-s", "danger-full-access"}
	if headless {
		return append(args, "-c", `approval_policy="never"`)
	}
	args = append(args, "-a", "never")
	if !slices.Contains(ctx.Session.Runtime.Args, codexNoDaemon) && codexListsFlag(binary, ctx.HarnessHomePath, codexNoDaemon) {
		args = append(args, codexNoDaemon)
	}
	return args
}

// codexListsFlag reports whether codex's --help names flag. It is asked in a
// new home beside the seat's, never in the seat's own. A codex that cannot be
// asked counts as one without the flag: starting without it is safe, since a
// home belongs to one write scope and holds no server from another.
func codexListsFlag(binary, seatHome, flag string) bool {
	if seatHome == "" {
		return false
	}
	resolved, err := filepath.EvalSymlinks(seatHome)
	if err != nil {
		logLaunch("codex is not asked for %s: %v", flag, err)
		return false
	}
	fresh, err := os.MkdirTemp(filepath.Dir(resolved), "flagq-*")
	if err != nil {
		logLaunch("codex is not asked for %s: %v", flag, err)
		return false
	}
	defer func() { _ = os.RemoveAll(fresh) }()
	ctx, cancel := context.WithTimeout(context.Background(), codexTrustTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--help")
	cmd.Env = []string{
		"HOME=" + os.Getenv("HOME"),
		"PATH=" + os.Getenv("PATH"),
		codexHomeEnv + "=" + fresh,
	}
	cmd.Dir = fresh
	// A child of codex that keeps the pipe open must not hold the launch.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		logLaunch("codex --help failed, starting without %s: %v", flag, err)
		return false
	}
	return strings.Contains(string(out), flag)
}
