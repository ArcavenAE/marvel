package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// A protected path that is a link: held when it leads into the scope or does
// not resolve, started when it leads elsewhere.
func TestLinkedProtectedPath(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set  func(t *testing.T, work, away string)
		held bool
	}{
		"into the scope": {func(t *testing.T, work, _ string) {
			mustDir(t, filepath.Join(work, "cfg"))
			mustLink(t, filepath.Join(work, "cfg"), filepath.Join(work, ".codex"))
		}, true},
		"to nothing": {func(t *testing.T, work, away string) {
			mustLink(t, filepath.Join(away, "absent"), filepath.Join(work, ".codex"))
		}, true},
		"by way of the scope": {func(t *testing.T, work, away string) {
			mustLink(t, away, filepath.Join(work, "middle"))
			mustLink(t, filepath.Join(work, "middle"), filepath.Join(work, ".codex"))
		}, true},
		"a folder link on the way": {func(t *testing.T, work, away string) {
			mustDir(t, filepath.Join(away, "cfg", "codex"))
			mustLink(t, filepath.Join(away, "cfg"), filepath.Join(work, "cfg"))
			mustLink(t, filepath.Join(work, "cfg", "codex"), filepath.Join(work, ".codex"))
		}, true},
		"a folder link on the way, relative": {func(t *testing.T, work, away string) {
			mustDir(t, filepath.Join(away, "cfg", "codex"))
			mustLink(t, filepath.Join(away, "cfg"), filepath.Join(work, "cfg"))
			mustLink(t, "cfg/codex", filepath.Join(work, ".codex"))
		}, true},
		"dot-dot after a link": {func(t *testing.T, work, away string) {
			mustDir(t, filepath.Join(work, "sub"))
			mustDir(t, filepath.Join(work, "target"))
			mustDir(t, filepath.Join(away, "target"))
			mustLink(t, filepath.Join(work, "sub"), filepath.Join(away, "hop"))
			rel, err := filepath.Rel(work, away)
			if err != nil {
				t.Fatal(err)
			}
			mustLink(t, rel+"/hop/../target", filepath.Join(work, ".codex"))
		}, true},
		"dot-dot after a plain folder": {func(t *testing.T, work, away string) {
			mustDir(t, filepath.Join(work, "sub"))
			mustDir(t, filepath.Join(away, "codex"))
			rel, err := filepath.Rel(work, away)
			if err != nil {
				t.Fatal(err)
			}
			mustLink(t, "sub/../"+rel+"/codex", filepath.Join(work, ".codex"))
		}, true},
		"elsewhere": {func(t *testing.T, work, away string) {
			mustLink(t, away, filepath.Join(work, ".codex"))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess := scopeLaunch(t, false)
			work, err := api.RealPath(r.work)
			if err != nil {
				t.Fatal(err)
			}
			away, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			c.set(t, work, away)
			_, why := started(r, sess)
			if c.held != strings.Contains(why, "is a link") || (!c.held && why != "") {
				t.Errorf("held for %q, want held %v", why, c.held)
			}
		})
	}
}

func mustDir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
}

func mustLink(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

func TestOwnProfileWithNarrowerAllow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		own  string
		held bool
	}{
		"one operation":              {`(allow file-write-data (literal "/x"))`, true},
		"among others":               {"(allow file-read* file-write-mode\n  (literal \"/x\"))", true},
		"after a quoted semicolon":   {`(allow file-read* (literal "/a;b")) (allow file-write-data (literal "/x"))`, true},
		"an import":                  {`(import "x.sb")`, true},
		"behind a modifier":          {`(allow (with report) file-write-data (literal "/x"))`, true},
		"behind another modifier":    {`(allow (with no-log) file-write-data (literal "/x"))`, true},
		"a form that cannot be read": {`(allow file-read* (literal "/x")`, true},
		"the whole class":            {`(allow file-write* (literal "/x"))`, false},
		"a deny":                     {`(deny file-write-data (literal "/x"))`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess := scopeLaunch(t, true)
			writeFile(t, r.profile, "(version 1)\n"+c.own+"\n", 0o644)
			_, why := started(r, sess)
			if c.held != strings.Contains(why, "cannot use import or a narrower file-write allow with write_paths") || (!c.held && why != "") {
				t.Errorf("held for %q, want held %v", why, c.held)
			}
		})
	}
}

func TestRunSandboxedNeedsTheRecordedRule(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, true)
	sess.WriteBlock = ""
	_, err := r.mgr.PrepareRun(*sess, "(version 1)\n(allow default)\n", api.RunSandboxedRequest{Argv: []string{"/bin/true"}})
	if err == nil || !strings.Contains(err.Error(), "write rule") {
		t.Errorf("PrepareRun = %v, want a refusal naming the write rule", err)
	}
}

// A scoped role never starts without its rule.
func TestRoleGoneBeforeTheCheckHoldsLaunch(t *testing.T) {
	for name, gone := range map[string]func(s *api.Session){
		"role": func(s *api.Session) { s.Role = "gone" },
		"team": func(s *api.Session) { s.Team = "gone" },
	} {
		t.Run(name, func(t *testing.T) {
			spawn := newSandboxSpawnRig(t)
			sess := spawn.session()
			sess.NeedsSandbox = true
			gone(sess)
			if err := spawn.mgr.Create(sess); !errors.Is(err, ErrPlacementRefused) {
				t.Errorf("Create = %v, want a placement refusal", err)
			}
		})
	}
}

func TestScopedRefusalNamesNoProfile(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, false)
	profiled := r.mgr.roleNamesSandbox(sess)
	sess.Team = "gone"
	fail := r.mgr.unwrappedProfiledLaunch(sess, profiled, r.mgr.planLaunch(sess))
	if fail == nil || strings.Contains(fail.msg, "named a sandbox profile") {
		t.Errorf("refusal = %+v, want one that names no sandbox profile", fail)
	}
}
