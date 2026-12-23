package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// flagCodex is a stand-in codex. Its --help lists --no-daemon when listed is
// true, and it notes the CODEX_HOME it was asked under.
func flagCodex(t *testing.T, listed bool, exit string) (binary, asked string) {
	t.Helper()
	dir := t.TempDir()
	binary, asked = filepath.Join(dir, "codex"), filepath.Join(dir, "asked")
	line := "      --search"
	if listed {
		line = "      --no-daemon"
	}
	script := "#!/bin/sh\n[ \"$1\" = --help ] || exit 1\necho \"$CODEX_HOME\" >> '" + asked + "'\necho '" + line + "'\nexit " + exit + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binary, asked
}

// A write-scoped codex launch turns codex's own sandbox off and never asks.
// The terminal form also starts with no daemon on a codex that has the flag,
// asked in a home that is not the seat's.
func TestCodexScopedHeadlessAndTerminal(t *testing.T) {
	t.Parallel()
	terminal := "'-s' 'danger-full-access' '-a' 'never'"
	exec := `'-s' 'danger-full-access' '-c' 'approval_policy="never"'`
	for _, tc := range []struct {
		name     string
		headless bool
		scoped   bool
		listed   bool
		exit     string
		args     []string
		flags    string
		noDaemon int
	}{
		{"terminal", false, true, false, "0", nil, terminal, 0},
		{"terminal with the flag", false, true, true, "0", nil, terminal, 1},
		{"terminal, help fails", false, true, true, "1", nil, terminal, 0},
		{"terminal, role already passes it", false, true, true, "0", []string{"--no-daemon"}, terminal, 1},
		{"headless", true, true, true, "0", nil, exec, 0},
		{"terminal, not scoped", false, false, true, "0", nil, "", 0},
		{"headless, not scoped", true, false, true, "0", nil, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			binary, asked := flagCodex(t, tc.listed, tc.exit)
			ctx := codexPermCtx("", tc.headless)
			ctx.Session.Runtime.Command = binary
			ctx.Session.Runtime.Args = append(ctx.Session.Runtime.Args, tc.args...)
			ctx.HarnessHomePath = filepath.Join(t.TempDir(), "home")
			if err := os.Mkdir(ctx.HarnessHomePath, 0o700); err != nil {
				t.Fatal(err)
			}
			ctx.WriteScoped = tc.scoped
			res, err := (&Codex{}).Prepare(ctx)
			if err != nil {
				t.Fatal(err)
			}
			line := res.Command
			if tc.scoped && !strings.Contains(unquoted(line), unquoted(tc.flags)) {
				t.Errorf("command lacks %s: %s", tc.flags, res.Command)
			}
			if !tc.scoped && strings.Contains(line, "danger-full-access") {
				t.Errorf("sandbox off without the write rule: %s", res.Command)
			}
			if got := strings.Count(line, "--no-daemon"); got != tc.noDaemon {
				t.Errorf("--no-daemon appears %d times, want %d: %s", got, tc.noDaemon, res.Command)
			}
			homes, err := os.ReadFile(asked)
			if err == nil && slices.Contains(strings.Split(string(homes), "\n"), ctx.HarnessHomePath) {
				t.Errorf("codex was asked in the seat's own home")
			}
			if (tc.headless || !tc.scoped) && err == nil {
				t.Errorf("codex was asked for its flags when nothing needs them")
			}
		})
	}
}

// unquoted drops shell quotes, so a flag list matches however the command is
// rendered.
func unquoted(s string) string { return strings.ReplaceAll(s, "'", "") }
