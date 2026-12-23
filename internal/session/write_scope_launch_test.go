package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// scopeLaunch is a seat whose role declares write_paths = ["."] with its scope
// recorded, on a host where the privacy deny applies.
func scopeLaunch(t *testing.T, profiled bool) (*sandboxRig, *api.Session) {
	t.Helper()
	r := tccRig(t, api.Role{})
	paths := []string{"."}
	if err := r.store.UpdateTeam("w/squad", func(tm *api.Team) error {
		tm.Roles[0].WritePaths = &paths
		tm.Roles[0].WriteScope = &api.WriteScope{WorkDir: r.work, Entries: []api.ScopeEntry{{Path: r.work, Folder: true}}}
		if profiled {
			tm.Roles[0].SandboxProfile = r.profile
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return r, r.session()
}

// started plans and wraps one launch, returning the plan and the held reason.
func started(r *sandboxRig, sess *api.Session) (launchPlan, string) {
	plan := r.mgr.planLaunch(sess)
	if plan.sandboxFail != nil {
		return plan, plan.sandboxFail.msg
	}
	if plan.sandbox != nil {
		if fail := r.mgr.wrapInSandbox(sess, &plan); fail != nil {
			return plan, fail.msg
		}
	}
	return plan, ""
}

func staged(t *testing.T, plan launchPlan) string {
	t.Helper()
	if plan.sandbox == nil {
		t.Fatal("nothing was staged")
	}
	b, err := os.ReadFile(plan.sandbox.copyPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWriteBlockOrder(t *testing.T) {
	t.Parallel()
	for _, own := range []string{"(version 1)\n(allow file-write*)\n", "(version 1)\n(allow file-write-data (literal \"/x\"))\n"} {
		r, sess := scopeLaunch(t, true)
		writeFile(t, r.profile, own, 0o644)
		plan, why := started(r, sess)
		if why != "" {
			t.Fatal(why)
		}
		text := staged(t, plan)
		a, w, p := strings.Index(text, "(allow file-write"), strings.Index(text, writeBlockHeader), strings.Index(text, "; marvel: deny the macOS privacy")
		if a < 0 || w < a || p < w {
			t.Errorf("order: own %d, write block %d, privacy %d:\n%s", a, w, p, text)
		}
	}
}

func TestScopedLaunchCarriesBothBlocks(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, false)
	plan, why := started(r, sess)
	if why != "" {
		t.Fatal(why)
	}
	text := staged(t, plan)
	for _, want := range []string{"(allow default)", writeBlockHeader, `(subpath "` + r.work + `")`, "; marvel: deny the macOS privacy"} {
		if !strings.Contains(text, want) {
			t.Errorf("staged profile lacks %q", want)
		}
	}
	if !strings.Contains(plan.command, shellQuote(r.exec)+" -f ") {
		t.Errorf("command is not under sandbox-exec: %s", plan.command)
	}
	tmp := filepath.Join(r.home, "tmp")
	if plan.env["TMPDIR"] != tmp || plan.env["TMPPREFIX"] != filepath.Join(tmp, "zsh") || plan.env["DIRECTOR_STATE"] != filepath.Join(r.home, "director-state") {
		t.Errorf("env: TMPDIR %q TMPPREFIX %q DIRECTOR_STATE %q", plan.env["TMPDIR"], plan.env["TMPPREFIX"], plan.env["DIRECTOR_STATE"])
	}
	if sess.WriteBlock == "" || !strings.Contains(text, sess.WriteBlock) {
		t.Error("the session does not record the block it started with")
	}
}

func TestScopedLaunchHeldWhenUnstaged(t *testing.T) {
	t.Parallel()
	no := false
	edit := func(r *sandboxRig, f func(*api.Role)) {
		_ = r.store.UpdateTeam("w/squad", func(tm *api.Team) error { f(&tm.Roles[0]); return nil })
	}
	reasons := map[string]string{
		"no sandbox-exec":           "the privacy-folder deny cannot be staged",
		"not darwin":                "works on macOS only",
		"privacy switch off":        "the privacy-folder deny cannot be staged",
		"role opted out":            "the privacy-folder deny cannot be staged",
		"no recorded scope":         "no write scope was recorded",
		"missing entry":             "does not exist or cannot be opened",
		"no private home":           "no private harness home",
		"profile folder unwritable": "the profile cannot be staged",
		"command not simple":        "the launch command holds",
		"TMPDIR outside the scope":  "is outside what it may write",
	}
	cases := map[string]func(r *sandboxRig, sess *api.Session){
		"no sandbox-exec":    func(r *sandboxRig, _ *api.Session) { r.mgr.SandboxExec = filepath.Join(r.copies, "absent") },
		"not darwin":         func(r *sandboxRig, _ *api.Session) { r.mgr.GOOS = "linux" },
		"privacy switch off": func(r *sandboxRig, _ *api.Session) { r.mgr.TCCDeny = false },
		"role opted out":     func(r *sandboxRig, _ *api.Session) { edit(r, func(x *api.Role) { x.TCCDeny = &no }) },
		"no recorded scope":  func(r *sandboxRig, _ *api.Session) { edit(r, func(x *api.Role) { x.WriteScope = nil }) },
		"missing entry": func(r *sandboxRig, _ *api.Session) {
			edit(r, func(x *api.Role) {
				x.WriteScope.Entries = []api.ScopeEntry{{Path: filepath.Join(r.work, "gone"), Folder: true}}
			})
		},
		"no private home": func(_ *sandboxRig, s *api.Session) { s.HarnessHome = "" },
		"profile folder unwritable": func(r *sandboxRig, _ *api.Session) {
			f := filepath.Join(r.copies, "file")
			writeFile(t, f, "x", 0o600)
			r.mgr.SandboxDir = f
		},
		"command not simple": func(r *sandboxRig, s *api.Session) { s.Runtime.Command = r.harness + "; true" },
		"TMPDIR outside the scope": func(r *sandboxRig, s *api.Session) {
			edit(r, func(x *api.Role) { x.Runtime.Env = map[string]string{"TMPDIR": "/private/tmp"} })
			s.Runtime.Env = map[string]string{"TMPDIR": "/private/tmp"}
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess := scopeLaunch(t, false)
			breakIt(r, sess)
			plan, why := started(r, sess)
			if want := reasons[name]; want == "" || !strings.Contains(why, want) {
				t.Errorf("held for %q, want %q; command %q", why, want, plan.command)
			}
		})
	}
}

func TestScopedRoleGoneHoldsLaunch(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]func(s *api.Session){
		"team":      func(s *api.Session) { s.Team = "gone" },
		"role":      func(s *api.Session) { s.Role = "gone" },
		"workspace": func(s *api.Session) { s.Workspace = "gone" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess := scopeLaunch(t, false)
			profiled := r.mgr.roleNamesSandbox(sess)
			gone(sess)
			plan := r.mgr.planLaunch(sess)
			if r.mgr.unwrappedProfiledLaunch(sess, profiled, plan) == nil && plan.sandboxFail == nil {
				t.Error("it went between the check and the launch and the seat was not held")
			}
		})
	}
}

// A descriptor the parent holds is not open in the seat.
func TestScopedDescriptors(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, false)
	writeFile(t, r.exec, "#!/bin/sh\nfor n in 3 7 19; do if (: >&$n) 2>/dev/null; then echo open $n; fi; done\necho ran\n", 0o755)
	plan, why := started(r, sess)
	if why != "" {
		t.Fatal(why)
	}
	held := filepath.Join(t.TempDir(), "held")
	script := "exec 3>>" + shellQuote(held) + " 7>>" + shellQuote(held) + " 19>>" + shellQuote(held) + "; " + plan.command
	out, err := exec.Command("/bin/bash", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if strings.TrimSpace(string(out)) != "ran" {
		t.Errorf("descriptors reached the seat: %s", out)
	}
}

func TestRunSandboxedCarriesWriteBlock(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, true)
	if _, why := started(r, sess); why != "" {
		t.Fatal(why)
	}
	recorded := sess.WriteBlock
	if recorded == "" {
		t.Fatal("nothing recorded at launch")
	}
	// The role changes under the running seat.
	if err := r.store.UpdateTeam("w/squad", func(tm *api.Team) error {
		tm.Roles[0].WritePaths, tm.Roles[0].WriteScope = nil, nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := r.mgr.PrepareRun(*sess, "(version 1)\n(allow default)\n", api.RunSandboxedRequest{})
	if err != nil {
		t.Fatal(err)
	}
	w, p := strings.Index(plan.Composed, recorded), strings.Index(plan.Composed, "; marvel: deny the macOS privacy")
	if w < 0 || p < w {
		t.Errorf("the run lacks the seat's block, or it is after the privacy block:\n%s", plan.Composed)
	}
	want := append(closeDescriptorsArgv(), r.exec, "-p")
	if len(plan.Prefix) < len(want) || !slices.Equal(plan.Prefix[:len(want)], want) {
		t.Errorf("the run does not close inherited descriptors before sandbox-exec: %q", plan.Prefix)
	}
}

// A role without the key starts byte for byte as before.
func TestAbsentKeyChangesNothing(t *testing.T) {
	t.Parallel()
	r := tccRig(t, api.Role{})
	sess := r.session()
	block, err := r.mgr.tccBlock(sess)
	if err != nil {
		t.Fatal(err)
	}
	plan := r.mgr.planLaunch(sess)
	before := plan.command
	if fail := r.mgr.wrapInSandbox(sess, &plan); fail != nil {
		t.Fatal(fail.msg)
	}
	if got := staged(t, plan); got != tccOnlyProfile(block) {
		t.Errorf("profile changed:\n%s", got)
	}
	if want := shellQuote(r.exec) + " -f " + shellQuote(plan.sandbox.copyPath) + " " + before; plan.command != want {
		t.Errorf("command:\n got %s\nwant %s", plan.command, want)
	}
	for _, k := range []string{"TMPDIR", "TMPPREFIX", "DIRECTOR_STATE"} {
		if _, ok := plan.env[k]; ok {
			t.Errorf("%s is set", k)
		}
	}
	if sess.WriteBlock != "" {
		t.Error("a block is recorded")
	}
}
