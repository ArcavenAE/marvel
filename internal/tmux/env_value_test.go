package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loggingDriver is a tmux that records each call's arguments and answers every
// show-environment with out.
func loggingDriver(t *testing.T, out string) (*Driver, func() []string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "out"), []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "tmux")
	writeExecutable(t, script, []byte("#!/bin/sh\nd=$(dirname \"$0\")\necho \"$@\" >> \"$d/calls\"\ncat \"$d/out\"\n"))
	return &Driver{binary: script, socket: "unit"}, func() []string {
		data, err := os.ReadFile(calls)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	}
}

// EnvValue reads the one allowed name, and names it in the call, so tmux never
// prints another variable.
func TestEnvValueAsksForTheOneAllowedName(t *testing.T) {
	d, calls := loggingDriver(t, "CLAUDE_CONFIG_DIR=/logins/x\n")
	value, state := d.EnvValue("s", "CLAUDE_CONFIG_DIR")
	if value != "/logins/x" || state != BearerPresent {
		t.Errorf("EnvValue = (%q, %v), want (/logins/x, present)", value, state)
	}
	got := calls()
	if len(got) == 0 {
		t.Fatal("tmux was not asked")
	}
	for _, c := range got {
		if !strings.Contains(c, "show-environment") || !strings.HasSuffix(c, " CLAUDE_CONFIG_DIR") {
			t.Errorf("call %q does not ask for the one name", c)
		}
	}
}

func TestEnvValueRefusesOtherNamesWithoutRunningTmux(t *testing.T) {
	d, calls := loggingDriver(t, "ANTHROPIC_API_KEY="+sentinel+"\n")
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_PROFILE", ""} {
		if value, state := d.EnvValue("s", name); value != "" || state != BearerUnknown {
			t.Errorf("EnvValue(%q) = (%q, %v), want (empty, unknown)", name, value, state)
		}
	}
	if got := calls(); len(got) != 0 {
		t.Errorf("tmux ran for a refused name: %v", got)
	}
}
