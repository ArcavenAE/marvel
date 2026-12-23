package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

const freshHookCommand = "marvel codex-ctx"

// fakeCodex stands in for `codex app-server`. It records the home it was
// asked in, then answers hooks/list with marvel's three hooks, each keyed
// "<keyBase>:<event>:0:0". keyBase is shell text and may use $home, the
// resolved CODEX_HOME.
func fakeCodex(t *testing.T, keyBase string) (bin, record string) {
	t.Helper()
	dir := t.TempDir()
	bin = filepath.Join(dir, "codex")
	record = filepath.Join(dir, "asked")
	script := `#!/bin/sh
home=$(cd "$CODEX_HOME" && pwd -P)
{
  printf '%s\n' "$home"
  pwd -P
  ls -A "$CODEX_HOME" | tr '\n' ' '
  printf '\n'
  ls -ld "$home" | cut -c1-10
} > '` + record + `'
read -r line
printf '{"id":1,"result":{}}\n'
read -r line
read -r line
base="` + keyBase + `"
h() { printf '{"key":"%s:%s:0:0","command":"` + freshHookCommand + `","currentHash":"sha256:%s"}' "$base" "$1" "$1"; }
printf '{"id":2,"result":{"data":[{"hooks":[%s,%s,%s]}]}}\n' "$(h session_start)" "$(h stop)" "$(h post_tool_use)"
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}
	return bin, record
}

// linkedSeatHome makes a seat home reached through a link, so a resolved
// path and the path marvel holds differ.
func linkedSeatHome(t *testing.T) (dir, resolved string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "real", "seat"), 0o700); err != nil {
		t.Fatalf("make seat home: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Fatalf("link: %v", err)
	}
	return filepath.Join(root, "link", "seat"), filepath.Join(root, "real", "seat")
}

func trustRecords(t *testing.T, dir string) map[string]string {
	t.Helper()
	var cfg struct {
		Hooks struct {
			State map[string]struct {
				TrustedHash string `toml:"trusted_hash"`
			} `toml:"state"`
		} `toml:"hooks"`
	}
	if _, err := toml.DecodeFile(filepath.Join(dir, codexConfigFile), &cfg); err != nil {
		t.Fatalf("read seeded config: %v", err)
	}
	out := map[string]string{}
	for k, v := range cfg.Hooks.State {
		out[k] = v.TrustedHash
	}
	return out
}

// The hook question is asked in a fresh home that holds only marvel's
// config.toml, and the records name the seat's own config.
func TestHookQuestionAskedInAFreshHome(t *testing.T) {
	dir, resolved := linkedSeatHome(t)
	if err := os.WriteFile(filepath.Join(dir, "kept-state"), []byte("x"), 0o600); err != nil {
		t.Fatalf("seed kept state: %v", err)
	}
	bin, record := fakeCodex(t, "$home/config.toml")
	if err := seedCodexHome(dir, bin, codexSeed{HookCommand: freshHookCommand}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("codex was not asked: %v", err)
	}
	got := strings.Split(string(data), "\n")
	asked, cwd, held, mode := got[0], got[1], strings.TrimSpace(got[2]), got[3]
	if asked == resolved {
		t.Errorf("codex was asked in the seat's home %s, want a fresh home", asked)
	}
	if cwd != asked {
		t.Errorf("codex ran in %s, want its own home %s", cwd, asked)
	}
	if held != codexConfigFile {
		t.Errorf("the home codex was asked in held %q, want only %s", held, codexConfigFile)
	}
	if mode != "drwx------" {
		t.Errorf("the home codex was asked in has mode %s, want owner only", mode)
	}
	if filepath.Dir(asked) != filepath.Dir(resolved) {
		t.Errorf("the fresh home %s is not beside the seat's home %s", asked, resolved)
	}
	if _, err := os.Lstat(asked); asked != resolved && !os.IsNotExist(err) {
		t.Errorf("the fresh home %s is still there: %v", asked, err)
	}
	records := trustRecords(t, dir)
	for _, event := range []string{"session_start", "stop", "post_tool_use"} {
		key := filepath.Join(resolved, codexConfigFile) + ":" + event + ":0:0"
		if records[key] != "sha256:"+event {
			t.Errorf("trust record %s = %q, want sha256:%s (records %v)", key, records[key], event, records)
		}
	}
	if len(records) != len(codexHookEvents) {
		t.Errorf("trust records = %v, want %d", records, len(codexHookEvents))
	}
}

// Only a key that names the asked config exactly is carried over to the
// seat's config; any other key leaves the seat with no trust record.
func TestHookKeyFromAnotherConfigRefused(t *testing.T) {
	for name, keyBase := range map[string]string{
		"another directory":   "/elsewhere/config.toml",
		"a longer file name":  "$home/config.toml.bak",
		"another file beside": "$home/hooks.json",
		"a further segment":   "$home/config.toml:extra",
	} {
		t.Run(name, func(t *testing.T) {
			dir, _ := linkedSeatHome(t)
			bin, _ := fakeCodex(t, keyBase)
			err := seedCodexHome(dir, bin, codexSeed{HookCommand: freshHookCommand})
			if err == nil {
				t.Error("seed accepted a key that does not name the asked config")
			}
			if records := trustRecords(t, dir); len(records) != 0 {
				t.Errorf("trust records = %v, want none", records)
			}
		})
	}
}

// With no fresh home to be had, the question is not asked anywhere else.
func TestNoFreshHomeNoHookQuestion(t *testing.T) {
	dir, resolved := linkedSeatHome(t)
	parent := filepath.Dir(resolved)
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	bin, record := fakeCodex(t, "$home/config.toml")
	if err := seedCodexHome(dir, bin, codexSeed{HookCommand: freshHookCommand}); err == nil {
		t.Error("seed reported success with no fresh home")
	}
	if _, err := os.Lstat(record); !os.IsNotExist(err) {
		t.Errorf("codex was asked although no fresh home could be made: %v", err)
	}
	if records := trustRecords(t, dir); len(records) != 0 {
		t.Errorf("trust records = %v, want none", records)
	}
}
