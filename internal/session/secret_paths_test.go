package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
)

// refusingDriver is a tmux that cannot start a session. Create has written the
// session record by the time it asks, and drops it on the error, so the record
// is read at the ask, without a tmux server.
type refusingDriver struct {
	TmuxDriver
	read func()
}

func (d refusingDriver) NewSession(string) error {
	d.read()
	return errors.New("no tmux in this test")
}

// createRecorded runs Create against a driver that refuses, and returns the
// record Create had stored when it asked tmux.
func createRecorded(t *testing.T, mgr *Manager) api.Session {
	t.Helper()
	sess := sessionFor("plain", "claude")
	var got api.Session
	var gerr error
	mgr.driver = refusingDriver{read: func() { got, gerr = mgr.store.GetSession(sess.Key()) }}
	err := mgr.Create(sess)
	if err == nil || !strings.Contains(err.Error(), "ensure tmux session") {
		t.Fatalf("Create = %v, want the tmux refusal that follows the record write", err)
	}
	if gerr != nil {
		t.Fatalf("the session record was not written: %v", gerr)
	}
	return got
}

// secretFor makes a running seat whose recorded paths are random names under dir.
func secretFor(t *testing.T, dir string) *api.Session {
	t.Helper()
	sess := seat("plain", "claude")
	sess.TokenPath = filepath.Join(dir, "0123456789abcdef0123456789abcdef")
	sess.PassPath = filepath.Join(dir, "fedcba9876543210fedcba9876543210")
	return sess
}

func privateDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// testHexName is the test's own statement of the name pattern, so loosening the
// production pattern fails here and is not read back from it.
var testHexName = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestSecretPathsAreRecordedInTheCreateWrite(t *testing.T) {
	mgr := busTokenManager(t)

	got := createRecorded(t, mgr)

	for name, p := range map[string]string{"TokenPath": got.TokenPath, "PassPath": got.PassPath} {
		if p == "" {
			t.Errorf("%s is empty in the record Create wrote", name)
			continue
		}
		if filepath.Dir(p) != mgr.TokenDir {
			t.Errorf("%s = %q, want a file directly under %q", name, p, mgr.TokenDir)
		}
		if !testHexName.MatchString(filepath.Base(p)) {
			t.Errorf("%s = %q, want a 32 hex digit name", name, p)
		}
	}
	if got.TokenPath != "" && got.TokenPath == got.PassPath {
		t.Error("the token and the password share one path")
	}
}

func TestTwoIncarnationsOfOneKeyNeverShareATokenPath(t *testing.T) {
	mgr := busTokenManager(t)
	first := createRecorded(t, mgr)
	second := createRecorded(t, mgr)

	if first.TokenPath == "" || second.TokenPath == "" {
		t.Fatalf("a launch recorded no token path: first %q, second %q", first.TokenPath, second.TokenPath)
	}
	if first.TokenPath == second.TokenPath || first.PassPath == second.PassPath {
		t.Errorf("two incarnations of %s share a path: %q and %q", first.Key(), first.TokenPath, second.TokenPath)
	}
}

func TestSecretsDirIsUnderTheLayoutHomeNotTMPDIR(t *testing.T) {
	home := shortHome(t)
	tmp := t.TempDir()
	t.Setenv(paths.HomeEnv, home)
	t.Setenv("MARVEL_TOKEN_DIR", "")
	t.Setenv("TMPDIR", tmp)
	layout := paths.WithHome(home)

	got := defaultTokenDir()

	if got != layout.SecretsDir() {
		t.Fatalf("defaultTokenDir() = %q, want the layout's secrets dir %q", got, layout.SecretsDir())
	}
	if want := filepath.Join(layout.RunDir(), "launch-secrets"); got != want {
		t.Errorf("secrets dir = %q, want %q", got, want)
	}
	if filepath.Base(got) == "seat-secrets" {
		t.Error("the secrets dir is run/seat-secrets, which belongs to the seat FIFO hand-over")
	}
	if strings.HasPrefix(got, tmp+string(os.PathSeparator)) {
		t.Errorf("secrets dir %q is under TMPDIR %q", got, tmp)
	}
}

func TestNoPerPidFallbackForSecrets(t *testing.T) {
	t.Setenv(paths.HomeEnv, "relative/home") // paths.Default refuses it
	t.Setenv("MARVEL_TOKEN_DIR", "")
	pidName := fmt.Sprintf("marvel-tokens-%d", os.Getpid())

	mgr := NewManager(api.NewStore(), nil)

	for name, dir := range map[string]string{"TokenDir": mgr.TokenDir, "LegacyTokenDir": mgr.LegacyTokenDir} {
		if strings.Contains(dir, pidName) {
			t.Errorf("%s = %q is a per-pid directory a later daemon cannot find", name, dir)
		}
	}
	if mgr.TokenDir != "" {
		t.Errorf("TokenDir = %q with no resolvable home, want none", mgr.TokenDir)
	}
}

func TestRemoveUsesTheRecordedPath(t *testing.T) {
	dir := privateDir(t)
	mgr := tokenManager(t, dir)
	sess := secretFor(t, dir)
	derived := secretFileIn(dir, sess.Key(), ".token")
	for _, p := range []string{sess.TokenPath, sess.PassPath, derived} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mgr.removeTokenFile(*sess)

	for _, p := range []string{sess.TokenPath, sess.PassPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("recorded file %s survives the session (stat err = %v)", p, err)
		}
	}
	if _, err := os.Stat(derived); err != nil {
		t.Errorf("a file at a recomputed path was removed, though only the recorded paths are the daemon's (stat err = %v)", err)
	}
}

func TestBusPassFileAcceptsTheRecordedPathInTheSecretsDir(t *testing.T) {
	home := shortHome(t)
	t.Setenv(paths.HomeEnv, home)
	t.Setenv("MARVEL_TOKEN_DIR", "")
	dir := paths.WithHome(home).SecretsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fedcba9876543210fedcba9876543210")
	if err := os.WriteFile(path, []byte(testBusPass), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := tokenManager(t, "") // the guard reads the layout, not a configured field

	if _, err := mgr.busPassFile(path); err != nil {
		t.Errorf("busPassFile refused a recorded path in the secrets dir: %v", err)
	}
}

func TestARecordedPathOutsideTheSecretsDirIsNeverWritten(t *testing.T) {
	mgr := busTokenManager(t)
	outside := filepath.Join(t.TempDir(), "0123456789abcdef0123456789abcdef")
	sess := seat("plain", "claude")
	sess.TokenPath = outside

	_, err := mgr.writeTokenFile(sess)

	if err == nil {
		t.Error("writeTokenFile accepted a recorded path outside the secrets dir")
	}
	if _, serr := os.Lstat(outside); !os.IsNotExist(serr) {
		t.Errorf("a file was written outside the secrets dir (lstat err = %v)", serr)
	}
}

func TestASymlinkedSecretsDirIsRefused(t *testing.T) {
	home := shortHome(t)
	t.Setenv(paths.HomeEnv, home)
	t.Setenv("MARVEL_TOKEN_DIR", "")
	layout := paths.WithHome(home)
	target := privateDir(t)
	if err := os.MkdirAll(layout.RunDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, layout.SecretsDir()); err != nil {
		t.Fatal(err)
	}
	mgr := busTokenManager(t)
	mgr.TokenDir = layout.SecretsDir() // so the link is the only thing wrong with the path
	sess := secretFor(t, layout.SecretsDir())

	_, err := mgr.writeTokenFile(sess)

	if err == nil || !strings.Contains(err.Error(), "link") {
		t.Errorf("writeTokenFile = %v, want a refusal that names the link", err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Errorf("the link target holds %d entries after the write", len(entries))
	}
}

func TestTheGuardUsesTheTokenDirOverrideWhenSet(t *testing.T) {
	override := privateDir(t)
	t.Setenv(paths.HomeEnv, shortHome(t))
	t.Setenv("MARVEL_TOKEN_DIR", override)
	mgr := tokenManager(t, override)
	sess := secretFor(t, override)

	path, err := mgr.writeTokenFile(sess)
	if err != nil {
		t.Fatalf("writeTokenFile refused a recorded path inside MARVEL_TOKEN_DIR: %v", err)
	}
	if path != sess.TokenPath {
		t.Errorf("wrote %q, want the recorded path %q", path, sess.TokenPath)
	}
	assertPrivateFile(t, sess.TokenPath, testToken)
}

func TestATokenDirOverrideUnderTMPDIRIsAnEvent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("MARVEL_TOKEN_DIR", filepath.Join(tmp, "tokens"))
	mgr := NewManager(api.NewStore(), nil)
	ring := events.NewRing(16)
	mgr.Events = ring

	mgr.CheckSecretDirs()

	if got := ring.Snapshot(events.Filter{Kind: events.KindSecretDirInTemp}, 0); len(got) != 1 {
		t.Errorf("got %d %s events for an override under TMPDIR, want 1", len(got), events.KindSecretDirInTemp)
	}
}

// A seat launched before recorded paths has none on its record. Until S6
// (aae-orc-fe6d4) replaces it with the legacy-path class, such a record is
// still restored at the path derived from its key, as #1628 does. This is a
// guard: it passes on main and must keep passing.
func TestARecordWithNoRecordedPathIsStillRestoredAtTheDerivedPath(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, passPath := liveSeat(t, mgr, true)
	if err := mgr.store.UpdateSession(sess.Key(), func(s *api.Session) error {
		s.TokenPath, s.PassPath = "", ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	purge(t, tokenPath, passPath)

	if n := mgr.RestoreSecretFiles(); n != 2 {
		t.Errorf("RestoreSecretFiles() = %d, want 2 files written for a record with no recorded path", n)
	}

	assertPrivateFile(t, tokenPath, testToken)
	assertPrivateFile(t, passPath, testBusPass)
}

// With MARVEL_TOKEN_DIR set, #1628 kept a seat's files in that directory. A
// record with no recorded path (the interim legacy class, S6 aae-orc-fe6d4)
// is restored and removed there, not in <home>/t.
func TestARecordWithNoRecordedPathUsesTheOverrideDirWhenSet(t *testing.T) {
	override := privateDir(t)
	t.Setenv(paths.HomeEnv, shortHome(t))
	t.Setenv("MARVEL_TOKEN_DIR", override)
	if got := preRecordTokenDir(); got != override {
		t.Fatalf("preRecordTokenDir() = %q, want the MARVEL_TOKEN_DIR override %q", got, override)
	}
	mgr := busTokenManager(t)
	mgr.TokenDir = override
	mgr.PreRecordDir = preRecordTokenDir()
	sess, tokenPath, passPath := liveSeat(t, mgr, true)
	purge(t, tokenPath, passPath)

	// The seat has no recorded path, so it is a legacy seat (I-872 S6): its
	// password is restored in place at the derived name under the override
	// directory, and its token, which the daemon holds, is not.
	if n := mgr.RestoreSecretFiles(); n != 1 {
		t.Errorf("RestoreSecretFiles() = %d, want 1", n)
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Errorf("the token file of a legacy seat was written in place (stat err = %v)", err)
	}
	assertPrivateFile(t, passPath, testBusPass)
	mgr.removeTokenFile(*sess)

	for _, p := range []string{tokenPath, passPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survives the session (stat err = %v)", p, err)
		}
	}
}
