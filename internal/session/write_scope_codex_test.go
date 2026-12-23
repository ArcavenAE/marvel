package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// The codex half of write_paths (docs/design/seat-write-scope.md sections 2
// and 6). Every codex here is a shell script and every login file is made up.
// None of these tests is parallel: each sets CODEX_HOME for the process.

const (
	codexSandboxOff = "danger-full-access"
	privacyHeader   = "; marvel: deny the macOS privacy"
)

// codexScope is a codex seat whose role has write_paths = ["."] recorded.
func codexScope(t *testing.T) (*sandboxRig, *api.Session) {
	t.Helper()
	login, err := filepath.EvalSymlinks(loginDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", login)
	r, sess := scopeLaunch(t, false)
	r.mgr.socketLimitOverride = 1 << 20 // temp directories are long
	r.mgr.StreamDir = t.TempDir()
	if err := os.Chmod(r.mgr.StreamDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, r.harness, "#!/bin/sh\nexit 0\n", 0o755)
	sess.Runtime.Name = "codex"
	return r, sess
}

func editRole(t *testing.T, r *sandboxRig, f func(*api.Role)) {
	t.Helper()
	if err := r.store.UpdateTeam("w/squad", func(tm *api.Team) error {
		f(&tm.Roles[0])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func unscope(x *api.Role) { x.WritePaths, x.WriteScope = nil, nil }

func headless(s *api.Session) {
	s.Runtime.Mode = api.RuntimeModeHeadless
	s.Runtime.Prompt = "say ok"
}

// The launch line turns codex's sandbox off exactly when the file the seat
// starts with holds both the write block and the privacy block.
func TestCodexSandboxOffOnlyWhenScoped(t *testing.T) {
	no := false
	optOut := func(x *api.Role) { x.TCCDeny = &no }
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, r *sandboxRig, s *api.Session)
		off    bool // the line turns codex's sandbox off
		held   bool // nothing is started
	}{
		{"scoped terminal", func(*testing.T, *sandboxRig, *api.Session) {}, true, false},
		{"scoped headless", func(_ *testing.T, _ *sandboxRig, s *api.Session) { headless(s) }, true, false},
		{"no key", func(t *testing.T, r *sandboxRig, _ *api.Session) { editRole(t, r, unscope) }, false, false},
		{"no key, tcc_deny false", func(t *testing.T, r *sandboxRig, _ *api.Session) {
			editRole(t, r, func(x *api.Role) { unscope(x); optOut(x) })
		}, false, false},
		{"no key, linux", func(t *testing.T, r *sandboxRig, _ *api.Session) {
			editRole(t, r, unscope)
			r.mgr.GOOS = "linux"
		}, false, false},
		{"tcc_deny false", func(t *testing.T, r *sandboxRig, _ *api.Session) { editRole(t, r, optOut) }, false, true},
		{"privacy switch off", func(_ *testing.T, r *sandboxRig, _ *api.Session) { r.mgr.TCCDeny = false }, false, true},
		{"no sandbox-exec", func(_ *testing.T, r *sandboxRig, _ *api.Session) {
			r.mgr.SandboxExec = filepath.Join(r.copies, "absent")
		}, false, true},
		{"linux", func(_ *testing.T, r *sandboxRig, _ *api.Session) { r.mgr.GOOS = "linux" }, false, true},
		{"the user's home is not known", func(_ *testing.T, r *sandboxRig, _ *api.Session) { r.mgr.RealHome = "relative" }, false, true},
		{"no recorded scope", func(t *testing.T, r *sandboxRig, _ *api.Session) {
			editRole(t, r, func(x *api.Role) { x.WriteScope = nil })
		}, false, true},
		{"profile folder unwritable", func(t *testing.T, r *sandboxRig, _ *api.Session) {
			f := filepath.Join(r.copies, "file")
			writeFile(t, f, "x", 0o600)
			r.mgr.SandboxDir = f
		}, false, true},
		{"prepare fails", func(_ *testing.T, _ *sandboxRig, s *api.Session) {
			headless(s)
			s.Runtime.Prompt = ""
		}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, sess := codexScope(t)
			tc.change(t, r, sess)
			plan, why := started(r, sess)
			if held := why != "" || plan.homeRefusal != ""; held != tc.held {
				t.Fatalf("held = %v (%q %q), want %v", held, why, plan.homeRefusal, tc.held)
			}
			off := strings.Contains(plan.command, codexSandboxOff)
			if off != tc.off {
				t.Errorf("sandbox off = %v, want %v; command %q", off, tc.off, plan.command)
			}
			if tc.held {
				return
			}
			both := false
			if plan.sandbox != nil {
				text := staged(t, plan)
				both = strings.Contains(text, writeBlockHeader) && strings.Contains(text, privacyHeader)
				if off && !strings.Contains(plan.command, plan.sandbox.copyPath) {
					t.Errorf("the seat does not start with the file that was read back: %q", plan.command)
				}
			}
			if off != both {
				t.Errorf("sandbox off = %v but both blocks staged = %v", off, both)
			}
		})
	}
}

// A codex home belongs to one login and one write scope, so a server left in
// one by a seat with other limits is never at a new seat's socket.
func TestCodexHomeChangesWithScope(t *testing.T) {
	launch := func(t *testing.T, r *sandboxRig, sess *api.Session) string {
		t.Helper()
		next := *sess
		next.Started = nil
		if _, why := started(r, &next); why != "" {
			t.Fatal(why)
		}
		if next.HarnessHome == "" {
			t.Fatal("the launch got no codex home")
		}
		sess.HarnessHome = next.HarnessHome
		return next.HarnessHome
	}
	more := func(t *testing.T, r *sandboxRig) {
		extra, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		editRole(t, r, func(x *api.Role) {
			x.WriteScope.Entries = append(x.WriteScope.Entries, api.ScopeEntry{Path: extra, Folder: true})
		})
	}

	t.Run("unchanged scope keeps the home", func(t *testing.T) {
		r, sess := codexScope(t)
		first := launch(t, r, sess)
		if again := launch(t, r, sess); again != first {
			t.Errorf("the home changed with nothing changed: %q then %q", first, again)
		}
	})
	t.Run("changed scope", func(t *testing.T) {
		r, sess := codexScope(t)
		first := launch(t, r, sess)
		more(t, r)
		second := launch(t, r, sess)
		notUsed(t, first, second)
		if again := launch(t, r, sess); again != second {
			t.Errorf("the changed scope does not keep its home: %q then %q", second, again)
		}
	})
	t.Run("key added to a role that had none", func(t *testing.T) {
		r, sess := codexScope(t)
		var scope *api.WriteScope
		var paths *[]string
		editRole(t, r, func(x *api.Role) {
			scope, paths = x.WriteScope, x.WritePaths
			unscope(x)
		})
		before := launch(t, r, sess)
		if again := launch(t, r, sess); again != before {
			t.Errorf("a role with no key does not keep its home: %q then %q", before, again)
		}
		editRole(t, r, func(x *api.Role) { x.WriteScope, x.WritePaths = scope, paths })
		notUsed(t, before, launch(t, r, sess))
	})
	t.Run("successor", func(t *testing.T) {
		r, sess := codexScope(t)
		first := launch(t, r, sess)
		next := r.session()
		next.Runtime.Name, next.Name, next.HarnessHome = "codex", "seat-g2-0", ""
		notUsed(t, first, launch(t, r, next))
	})
}
