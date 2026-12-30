package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/paths"
)

// The scope is spelled as a literal here, so these tests name the word an
// authorized_keys line carries and not only the constant for it.
const fileScopeWord = Scope("file")

// A4: "file" is a scope, both from the command line and from the option a key
// carries in authorized_keys.
func TestParseScopeAcceptsFile(t *testing.T) {
	got, err := ParseScope("file")
	if err != nil {
		t.Fatalf(`ParseScope("file"): %v, want the file scope`, err)
	}
	if got != fileScopeWord {
		t.Errorf(`ParseScope("file") = %q, want "file"`, got)
	}

	home := t.TempDir()
	layout := paths.WithHome(filepath.Join(home, ".marvel"))
	if err := os.MkdirAll(filepath.Dir(layout.AuthorizedKeys()), 0o700); err != nil {
		t.Fatal(err)
	}
	line := `marvel-scope="file" ` + string(testPubKeyLine(t))
	if err := os.WriteFile(layout.AuthorizedKeys(), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := loadAuthorizedKeys(layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].scope != fileScopeWord {
		t.Errorf("loaded entries = %+v, want one file key", entries)
	}
}

// A4: a file key may call file.put and file.get and nothing else the daemon
// serves.
func TestFileScopeReachesOnlyTheFileMethods(t *testing.T) {
	want := map[string]bool{daemonrpc.MethodFilePut: true, daemonrpc.MethodFileGet: true}
	for method := range methodTable {
		if got := methodAllowedForScope(method, fileScopeWord); got != want[method] {
			t.Errorf("file key allowed on %s = %v, want %v", method, got, want[method])
		}
	}
}

// A4 at dispatch: on both file methods a file key passes the scope gate and
// reaches the handler, which refuses A2 on a daemon with no cp service. A
// credential-push key stops at the gate.
func TestDispatchFileMethodsByScope(t *testing.T) {
	d := newHandlerDaemon(t)
	const refusal = "is not permitted for a"
	for _, method := range []string{daemonrpc.MethodFilePut, daemonrpc.MethodFileGet} {
		resp := d.dispatchAs(daemonrpc.Request{Method: method}, caller{scope: fileScopeWord, fingerprint: cpTestFP})
		if !strings.Contains(resp.Error, "refused: A2") {
			t.Errorf("file key on %s: error = %q, want the handler's A2 refusal", method, resp.Error)
		}
		resp = d.dispatchAs(daemonrpc.Request{Method: method}, caller{scope: ScopeCredentialPush, fingerprint: cpTestFP})
		if !strings.Contains(resp.Error, refusal) {
			t.Errorf("credential-push key on %s: error = %q, want a scope refusal", method, resp.Error)
		}
	}
}

// A4: the key's scope and the owner's policy must both allow a call. The policy
// names the caller by fingerprint in every case here, so each refusal is the
// scope's; the last case is a file key the policy does not name.
func TestCPGuardFileScopeAndPolicyBothApply(t *testing.T) {
	f := newCPFixture(t)
	for _, method := range []string{daemonrpc.MethodFilePut, daemonrpc.MethodFileGet} {
		c := f.call(method, "a.txt")
		c.Caller.scope = fileScopeWord
		if _, err := f.guard.Admit(c); err != nil {
			t.Errorf("%s: a file key the policy names was refused: %v", method, err)
		}

		c.Caller.scope = ScopeCredentialPush
		_, err := f.guard.Admit(c)
		wantCPRefusal(t, err, "A4")

		c.Caller.scope = fileScopeWord
		c.Caller.fingerprint = "SHA256:unnamed"
		_, err = f.guard.Admit(c)
		wantCPRefusal(t, err, "A3")
	}
}
