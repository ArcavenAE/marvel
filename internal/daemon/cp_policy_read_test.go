package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A1 and A2: the policy is read from one descriptor on every call, strictly,
// and only if its owner is not the daemon's user and neither the file nor any
// directory above it is writable by the daemon.

func TestCPPolicyAnOwnerHeldPolicyAdmitsACall(t *testing.T) {
	f := newCPFixture(t)
	for _, m := range []string{"file.put", "file.get"} {
		adm, err := f.guard.Admit(f.call(m, "in/a.txt"))
		if err != nil || adm == nil {
			t.Fatalf("%s: %+v, %v, want an admission", m, adm, err)
		}
		if adm.Workspace != "ws" || adm.Jail != f.jail {
			t.Errorf("%s admitted %+v, want workspace ws and the policy's jail", m, adm)
		}
		if want := strings.TrimPrefix(m, "file."); adm.Direction != want {
			t.Errorf("%s admitted direction %q, want %q", m, adm.Direction, want)
		}
	}
}

func TestCPPolicyRefusedWhenTheFileIsOwnedByTheDaemonUser(t *testing.T) {
	f := newCPFixture(t)
	f.daemonOwned["policy.toml"] = true
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		r := wantCPRefusal(t, err, "A1")
		if !strings.Contains(r.Detail, "owned by") {
			t.Errorf("%s: detail %q does not name the owner check", m, r.Detail)
		}
	}
}

func TestCPPolicyRefusedWhenAParentDirectoryIsOwnedByTheDaemonUser(t *testing.T) {
	f := newCPFixture(t)
	f.daemonOwned["policy"] = true
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "parent") {
		t.Errorf("detail %q does not name a parent directory", r.Detail)
	}
}

// The access check is the kernel's answer, never the mode bits: a directory
// that looks read-only to its mode can still be writable through a group or an
// ACL. The fixture's directories are 0755 and the seam says writable.
func TestCPPolicyRefusedWhenTheKernelSaysTheDaemonCanWrite(t *testing.T) {
	for _, tc := range []struct{ name, base, want string }{
		{"the file", "policy.toml", "file"},
		{"the directory holding it", "policy", "parent"},
		{"an ancestor higher up", "ROOT", "parent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCPFixture(t)
			base := tc.base
			if base == "ROOT" {
				base = filepath.Base(f.root)
			}
			f.writable[base] = true
			_, err := f.guard.Admit(f.call("file.get", "a.txt"))
			r := wantCPRefusal(t, err, "A1")
			if !strings.Contains(r.Detail, "writable") || !strings.Contains(r.Detail, tc.want) {
				t.Errorf("detail %q, want it to name %s and writable", r.Detail, tc.want)
			}
		})
	}
}

func TestCPPolicyRefusedWhenTheFileIsALink(t *testing.T) {
	f := newCPFixture(t)
	real := filepath.Join(f.root, "policy", "real.toml")
	if err := os.Rename(f.policyPath, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, f.policyPath); err != nil {
		t.Fatal(err)
	}
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "link") {
		t.Errorf("detail %q does not say the policy is a link", r.Detail)
	}
}

func TestCPPolicyRefusedWhenItIsNotARegularFile(t *testing.T) {
	f := newCPFixture(t)
	if err := os.Remove(f.policyPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(f.policyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "regular") {
		t.Errorf("detail %q does not say the policy is not a regular file", r.Detail)
	}
}

func TestCPPolicyRefusedWhenItIsTooLarge(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(f.policyDoc() + "# " + strings.Repeat("x", 70<<10) + "\n")
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "large") {
		t.Errorf("detail %q does not say the policy is too large", r.Detail)
	}
}

func TestCPPolicyDecodeIsStrictOnTheCall(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(f.policyDoc() + "\nk1 = [\"auth.json\"]\n")
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "k1") {
		t.Errorf("detail %q does not name the unknown key", r.Detail)
	}
	f.writePolicy(strings.Replace(f.policyDoc(), "directions = [\"put\", \"get\"]\n\n[[", "directions = [\"put\", \"get\"]\nmax_bytes = 9\n\n[[", 1))
	_, err = f.guard.Admit(f.call("file.put", "a.txt"))
	r = wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "max_bytes") {
		t.Errorf("detail %q does not name the unknown key under a workspace", r.Detail)
	}
}

func TestCPPolicyWithoutEnabledTrueIsOff(t *testing.T) {
	f := newCPFixture(t)
	for _, doc := range []string{
		"",
		"enabled = false\n" + f.policyDoc()[len("enabled = true\n"):],
		f.policyDoc()[len("enabled = true\n"):],
		"# nothing\n",
	} {
		f.writePolicy(doc)
		for _, m := range []string{"file.put", "file.get"} {
			_, err := f.guard.Admit(f.call(m, "a.txt"))
			wantCPRefusal(t, err, "A2")
		}
	}
}

func TestCPPolicyInvalidValuesAreRefused(t *testing.T) {
	f := newCPFixture(t)
	for name, doc := range map[string]string{
		"a direction that is neither put nor get": strings.Replace(f.policyDoc(), `directions = ["put", "get"]`+"\n\n[[", `directions = ["put", "copy"]`+"\n\n[[", 1),
		"a relative jail":                         strings.Replace(f.policyDoc(), f.jail, "relative/jail", 1),
		"a negative budget":                       strings.Replace(f.policyDoc(), "\n\n[[", "\ndaily_bytes = -1\n\n[[", 1),
		"a relative refused root":                 strings.Replace(f.policyDoc(), "\n\n[[", "\nrefuse_roots = [\"rel\"]\n\n[[", 1),
		"a caller with no id":                     strings.Replace(f.policyDoc(), "id = "+`"`+cpTestFP+`"`, `id = ""`, 1),
		"a prefix with a trailing slash":          f.policyDoc() + "put_prefixes = [\"in/\"]\n",
	} {
		f.writePolicy(doc)
		_, err := f.guard.Admit(f.call("file.put", "in/a.txt"))
		if err == nil {
			t.Errorf("%s: the call passed", name)
			continue
		}
		wantCPRefusal(t, err, "A1")
	}
}

// A2: no policy path, an absent file and an unreadable one all mean off, and
// the refusal never names the path.
func TestCPPolicyAbsentMeansOff(t *testing.T) {
	f := newCPFixture(t)
	if err := os.Remove(f.policyPath); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		r := wantCPRefusal(t, err, "A2")
		noPathText(t, "refusal", r.Error(), f.root, f.policyPath)
	}
}

func TestCPPolicyNoConfiguredPathRefusesBothMethods(t *testing.T) {
	f := newCPFixture(t)
	f.policyPath = ""
	f.rebuild()
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		r := wantCPRefusal(t, err, "A2")
		if !strings.Contains(r.Detail, "no policy path") {
			t.Errorf("detail %q does not say no policy path is set", r.Detail)
		}
	}
}

// A6: turning it off takes effect on the next call, with no restart, and so
// does turning it back on, and so does removing one key's line.
func TestCPPolicyRevocationNeedsNoRestart(t *testing.T) {
	f := newCPFixture(t)
	call := f.call("file.put", "a.txt")
	if _, err := f.guard.Admit(call); err != nil {
		t.Fatalf("first call: %v", err)
	}
	f.writePolicy("enabled = false\n")
	_, err := f.guard.Admit(call)
	wantCPRefusal(t, err, "A2")
	f.writePolicy(f.policyDoc())
	if _, err := f.guard.Admit(call); err != nil {
		t.Fatalf("after the policy came back: %v", err)
	}
	if err := os.Remove(f.policyPath); err != nil {
		t.Fatal(err)
	}
	_, err = f.guard.Admit(call)
	wantCPRefusal(t, err, "A2")
	f.writePolicy(strings.Replace(f.policyDoc(), cpTestFP, "SHA256:another-key", 1))
	_, err = f.guard.Admit(call)
	wantCPRefusal(t, err, "A3")
}

// Every refusal that comes from reading the policy leaves the absolute paths
// out of the message: it is sent on the wire and written to the audit file.
func TestCPPolicyRefusalsNameNoAbsolutePath(t *testing.T) {
	f := newCPFixture(t)
	for _, mod := range []func(){
		func() { f.daemonOwned["policy.toml"] = true },
		func() { f.daemonOwned["policy.toml"] = false; f.daemonOwned["policy"] = true },
		func() { f.daemonOwned["policy"] = false; f.writable[filepath.Base(f.root)] = true },
		func() { f.writable[filepath.Base(f.root)] = false; f.writePolicy("enabled = true\nbad = 1\n") },
	} {
		mod()
		_, err := f.guard.Admit(f.call("file.put", "a.txt"))
		if err == nil {
			t.Fatal("call passed")
		}
		noPathText(t, "refusal", err.Error(), f.root, f.policyPath, f.jail, os.TempDir())
	}
}

func TestCPDefaultAccessCheckAsksTheKernel(t *testing.T) {
	env := defaultCPEnv()
	if env.Writable == nil || env.UID == nil || env.OwnerOf == nil || env.Bound == nil || env.E1 == nil {
		t.Fatalf("defaultCPEnv left a seam nil: %+v", env)
	}
	dir := t.TempDir()
	if w, err := env.Writable(dir); err != nil || !w {
		t.Errorf("the daemon's own temporary directory reads as writable=%v, err=%v", w, err)
	}
	if w, err := env.Writable("/"); os.Geteuid() != 0 && (err != nil || w) {
		t.Errorf("the root directory reads as writable=%v, err=%v to a non-root daemon, want a plain no", w, err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := env.OwnerOf(fi); got != os.Geteuid() || env.UID() != os.Geteuid() {
		t.Errorf("owner %d, uid %d, want both %d", got, env.UID(), os.Geteuid())
	}
	if env.Bound() != maxRequestBytes {
		t.Errorf("bound %d, want the daemon's request bound %d", env.Bound(), maxRequestBytes)
	}
	if env.E1() {
		t.Error("the default says an E1 profile covers cp jails; none exists yet")
	}
}

// A1, ruled into P3: the configured policy path must be its own real path, so a
// link in any parent component is refused, and the descriptor that was opened
// must be the file the resolved path names.
func TestCPPolicyPathMustBeItsOwnRealPath(t *testing.T) {
	f := newCPFixture(t)
	link := filepath.Join(f.root, "policylink")
	if err := os.Symlink(filepath.Dir(f.policyPath), link); err != nil {
		t.Fatal(err)
	}
	f.policyPath = filepath.Join(link, "policy.toml")
	f.rebuild()
	for _, m := range []string{"file.put", "file.get"} {
		_, err := f.guard.Admit(f.call(m, "a.txt"))
		r := wantCPRefusal(t, err, "A1")
		if !strings.Contains(r.Detail, "real path") {
			t.Errorf("%s: detail %q does not say the path is not its own real path", m, r.Detail)
		}
		noPathText(t, "refusal", r.Error(), f.root)
	}
}

func TestCPPolicyRefusedWhenSwappedBetweenTheOpenAndTheResolve(t *testing.T) {
	f := newCPFixture(t)
	other := filepath.Join(filepath.Dir(f.policyPath), "other.toml")
	if err := os.WriteFile(other, []byte(f.policyDoc()), 0o644); err != nil {
		t.Fatal(err)
	}
	f.env.Hook = func(stage string) {
		if stage == "policy-opened" {
			if err := os.Rename(other, f.policyPath); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.rebuild()
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "changed") {
		t.Errorf("detail %q does not say the file changed under the read", r.Detail)
	}
}

// The kernel's answer to "can the daemon write this" is yes, a plain no
// (EACCES, or EROFS on a read-only volume), or an error that says nothing about
// writability (EIO, ENOENT after a swap). Only the plain no passes A1's check.
func TestCPWriteAccessReadsOnlyEACCESAndEROFSAsNo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in       error
		writable bool
		fails    bool
	}{
		{"no error", nil, true, false},
		{"EACCES", syscall.EACCES, false, false},
		{"EROFS", syscall.EROFS, false, false},
		{"EACCES wrapped", fmt.Errorf("faccessat: %w", syscall.EACCES), false, false},
		{"EIO", syscall.EIO, false, true},
		{"ENOENT", syscall.ENOENT, false, true},
		{"ELOOP", syscall.ELOOP, false, true},
		{"a plain error", errors.New("boom"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := cpWriteAccess(tc.in)
			if w != tc.writable || (err != nil) != tc.fails {
				t.Errorf("cpWriteAccess(%v) = %v, %v; want writable=%v, error=%v", tc.in, w, err, tc.writable, tc.fails)
			}
		})
	}
}

// An access check that fails for a reason other than a plain no refuses A1 and
// names the check. It does so for the file and for every directory above it.
func TestCPPolicyRefusesWhenTheAccessCheckFails(t *testing.T) {
	f := newCPFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"policy.toml", "policy", filepath.Base(resolvedRoot)} {
		t.Run(base, func(t *testing.T) {
			f.accessErr[base] = syscall.EIO
			defer delete(f.accessErr, base)
			_, err := f.guard.Admit(f.call("file.put", "a.txt"))
			r := wantCPRefusal(t, err, "A1")
			if r.Check != "access" {
				t.Errorf("refused by check %q, want access", r.Check)
			}
			noPathText(t, "refusal", err.Error(), f.root, f.policyPath, f.jail, os.TempDir())
		})
	}
}

// A check outside the string rules that returns a plain error refuses; it never
// panics the request path.
func TestCPAsRefusalTurnsAnyErrorIntoARefusal(t *testing.T) {
	want := cpRefuse("C2", "the path has an empty component").(*cpRefusal)
	if got := cpAsRefusal(want); got != want {
		t.Errorf("cpAsRefusal(refusal) = %v, want the same refusal", got)
	}
	if got := cpAsRefusal(fmt.Errorf("wrapped: %w", want)); got != want {
		t.Errorf("cpAsRefusal(wrapped refusal) = %v, want the wrapped refusal", got)
	}
	got := cpAsRefusal(errors.New("a later rule returned this"))
	if got == nil || got.Rule == "" || got.Detail == "" {
		t.Fatalf("cpAsRefusal(plain error) = %+v, want a refusal with a rule and a detail", got)
	}
	noPathText(t, "refusal", got.Error(), "a later rule returned this")
}
