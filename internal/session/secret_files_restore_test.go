package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/tmux"
)

// liveSeat launches a seat so its token and password files exist, records it as
// a running session the way the daemon does, and returns it with both paths.
func liveSeat(t *testing.T, mgr *Manager, plaintextToken bool) (sess *api.Session, tokenPath, passPath string) {
	t.Helper()
	sess = seat("plain", "claude")
	sess.State = api.SessionRunning
	sess.PaneID = "%1"
	plan := mgr.planLaunch(sess)
	tokenPath, passPath = plan.env[api.HeartbeatTokenFileEnv], plan.env[busPassFileEnv]
	if tokenPath == "" || passPath == "" {
		t.Fatalf("launch wrote token file %q and password file %q, want both", tokenPath, passPath)
	}
	if !plaintextToken {
		// An adopted seat after a daemon restart: only the hash is recorded.
		sess.HeartbeatToken = ""
	}
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return sess, tokenPath, passPath
}

// shortHome is a marvel home whose control socket path fits the unix limit. On
// macOS t.TempDir sits under a long /var/folders path, which paths.Default
// refuses, and the default directory then could not be tested at all.
func shortHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "mh")
	if err != nil {
		t.Fatalf("make a short home: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	return home
}

// purge is what the temp-directory sweep does to a seat's files.
func purge(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			t.Fatalf("purge %s: %v", p, err)
		}
	}
}

func TestTheDefaultTokenDirectoryIsUnderTheMarvelHomeNotTheTempDirectory(t *testing.T) {
	home := shortHome(t)
	t.Setenv(paths.HomeEnv, home)
	t.Setenv("MARVEL_TOKEN_DIR", "")
	want := paths.WithHome(home).SecretsDir()

	got := defaultTokenDir()

	if got != want {
		t.Fatalf("defaultTokenDir() = %q, want the marvel home's secrets directory %q", got, want)
	}
	if got == daemonTempDir("marvel-tokens") {
		t.Errorf("defaultTokenDir() is still the per-layout temp directory %q", got)
	}
}

func TestSecretFilesInTheDefaultDirectoryArePrivateAndUnderTheMarvelHome(t *testing.T) {
	home := shortHome(t)
	t.Setenv(paths.HomeEnv, home)
	t.Setenv("MARVEL_TOKEN_DIR", "")
	mgr := busTokenManager(t)
	mgr.TokenDir = defaultTokenDir()
	secrets := paths.WithHome(home).SecretsDir()
	// Fail closed: with the default directory anywhere else, the launch below
	// would write real secret files into the shared temp directory.
	if secrets == "" || !strings.HasPrefix(mgr.TokenDir, home+string(os.PathSeparator)) {
		t.Fatalf("default token directory %q is not under the test home %q; refusing to write secret files", mgr.TokenDir, home)
	}

	_, tokenPath, passPath := liveSeat(t, mgr, true)

	for _, p := range []string{tokenPath, passPath} {
		if filepath.Dir(p) != secrets {
			t.Errorf("secret file %s is not directly under %s", p, secrets)
		}
		assertPrivateFile(t, p, readFile(t, p))
	}
	di, err := os.Stat(secrets)
	if err != nil {
		t.Fatalf("secrets directory: %v", err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Errorf("secrets directory mode = %o, want 700", perm)
	}
}

func TestAPurgedTokenAndPasswordFileAreRestoredOnReconcile(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, passPath := liveSeat(t, mgr, true)
	purge(t, tokenPath, passPath)

	if n := mgr.RestoreSecretFiles(); n != 2 {
		t.Errorf("RestoreSecretFiles() = %d, want 2 files written", n)
	}

	assertPrivateFile(t, tokenPath, testToken)
	assertPrivateFile(t, passPath, testBusPass)
}

// A daemon restart adopts the seat's pane. The seat keeps the paths it was
// launched with, so a missing file has to come back at adopt time and not wait
// for a reconcile tick.
func TestAPurgedPasswordFileIsRestoredWhenTheSeatIsAdopted(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, passPath := liveSeat(t, mgr, true)
	purge(t, tokenPath, passPath)
	mgr.driver = adoptDriver{panes: []tmux.PaneInfo{{ID: "%1", PID: "4242"}}}

	adopted, _, err := mgr.reconcilePrefix("marvel-", LeaveUnrecorded)
	if err != nil {
		t.Fatalf("reconcilePrefix: %v", err)
	}
	if adopted != 1 {
		t.Fatalf("adopted = %d, want 1", adopted)
	}

	assertPrivateFile(t, passPath, testBusPass)
	assertPrivateFile(t, tokenPath, testToken)
}

// The store holds only the token's hash, and a restart loses the plaintext.
// The password still comes back; the token file is not invented.
func TestAnAdoptedSeatWithNoPlaintextTokenGetsItsPasswordBackAndNoTokenFile(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, passPath := liveSeat(t, mgr, false)
	purge(t, tokenPath, passPath)

	if n := mgr.RestoreSecretFiles(); n != 1 {
		t.Errorf("RestoreSecretFiles() = %d, want 1 (the password file)", n)
	}

	assertPrivateFile(t, passPath, testBusPass)
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Errorf("a token file exists for a seat with no plaintext token (stat err = %v)", err)
	}
}

func TestRestoringSecretFilesNeverLogsASecretValue(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, passPath := liveSeat(t, mgr, true)
	purge(t, tokenPath, passPath)
	buf := captureLog(t)

	mgr.RestoreSecretFiles()

	for _, secret := range []string{testToken, testBusPass} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("the log carries a secret value: %q", buf.String())
		}
	}
}

func TestAFileThatMatchesItsRecordIsLeftAlone(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, passPath := liveSeat(t, mgr, true)

	if n := mgr.RestoreSecretFiles(); n != 0 {
		t.Errorf("RestoreSecretFiles() = %d with nothing to repair, want 0", n)
	}

	assertPrivateFile(t, tokenPath, testToken)
	assertPrivateFile(t, passPath, testBusPass)
}

func TestAFinishedSessionGetsNoSecretFilesBack(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, passPath := liveSeat(t, mgr, true)
	purge(t, tokenPath, passPath)
	if err := mgr.store.UpdateSession(sess.Key(), func(s *api.Session) error {
		s.State = api.SessionSucceeded
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if n := mgr.RestoreSecretFiles(); n != 0 {
		t.Errorf("RestoreSecretFiles() = %d for a finished session, want 0", n)
	}
	for _, p := range []string{tokenPath, passPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s was rewritten for a finished session (stat err = %v)", p, err)
		}
	}
}

// adoptDriver is a tmux with one marvel workspace session and the given panes.
// An adopt pass over a recorded pane also reads the pane's pid again.
type adoptDriver struct {
	TmuxDriver
	panes []tmux.PaneInfo
}

func (adoptDriver) ListSessions() ([]string, error) { return []string{"marvel-acme"}, nil }

func (d adoptDriver) ListPanes(string) ([]tmux.PaneInfo, error) { return d.panes, nil }

func (d adoptDriver) PaneStatus(string) (tmux.PaneStatus, error) {
	return tmux.PaneStatus{Exists: true}, nil
}

func (d adoptDriver) PanePID(id string) (int, error) {
	for _, p := range d.panes {
		if p.ID == id {
			return strconv.Atoi(p.PID)
		}
	}
	return 0, fmt.Errorf("no pane %s", id)
}

// switchingBus names the team user until the role user is confirmed, then the
// role user, as bus.Manager.Credential does; PasswordFor answers for either.
type switchingBus struct {
	admittedBus
	confirmed *bool
}

func (b switchingBus) Credential(team, role string) (string, string, bool) {
	if *b.confirmed {
		return team + "." + role, "role-pw", true
	}
	return team, "team-pw", true
}

func (switchingBus) PasswordFor(user string) (string, bool) {
	switch user {
	case "squad":
		return "team-pw", true
	case "squad.plain":
		return "role-pw", true
	}
	return "", false
}

// The shim logged in as the team user. Once the broker confirms the role user,
// Credential names that user, and a restore that used it would hand the seat a
// password the broker does not accept for the user the seat presents.
func TestASeatLaunchedAsTheTeamUserGetsTheTeamPasswordBackAfterTheRoleUserIsConfirmed(t *testing.T) {
	confirmed := false
	mgr := busTokenManager(t)
	mgr.Bus = switchingBus{confirmed: &confirmed}
	sess, tokenPath, passPath := liveSeat(t, mgr, true)
	purge(t, tokenPath, passPath)
	confirmed = true

	mgr.RestoreSecretFiles()

	assertPrivateFile(t, passPath, "team-pw")
	got, err := mgr.store.GetSession(sess.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.BusUser != "squad" {
		t.Errorf("recorded bus user = %q, want the team user the seat launched as", got.BusUser)
	}
}

// A record from before the launched user was kept cannot say which password
// the seat holds, so none is written.
func TestASeatWithNoRecordedBusUserGetsNoPasswordFile(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, passPath := liveSeat(t, mgr, true)
	if err := mgr.store.UpdateSession(sess.Key(), func(s *api.Session) error {
		s.BusUser = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	purge(t, tokenPath, passPath)

	mgr.RestoreSecretFiles()

	if _, err := os.Stat(passPath); !os.IsNotExist(err) {
		t.Errorf("a password file was written for a seat with no recorded user (stat err = %v)", err)
	}
}

// The launch plan learns the broker user and the launch record keeps it. If the
// copy to the stored record were dropped, every restore would fall back to no
// password and the fix would stop applying to any seat.
func TestTheLaunchRecordKeepsTheBusUserThePlanLaunchedAs(t *testing.T) {
	mgr := busTokenManager(t)
	sess := seat("plain", "claude")
	mgr.planLaunch(sess)
	var live api.Session

	commitLaunchRecord(&live, sess, "%1", 4242)

	if live.BusUser != "squad" {
		t.Errorf("stored record BusUser = %q, want %q", live.BusUser, "squad")
	}
}

// With no marvel home to resolve there is no safe place for a secret file, and
// the shared temp directory, which is purged, is the one place it must not go.
func TestAnUnresolvableMarvelHomeGivesNoTokenDirectoryAndNotTheTempDirectory(t *testing.T) {
	t.Setenv(paths.HomeEnv, "relative/home")
	t.Setenv("MARVEL_TOKEN_DIR", "")

	if got := defaultTokenDir(); got != "" {
		t.Errorf("defaultTokenDir() = %q with an unresolvable home, want none", got)
	}
}

// A password that could not be filed at launch is not recorded as the seat's,
// so a later reconcile does not write a file no process reads.
func TestAPasswordThatCouldNotBeFiledAtLaunchIsNotWrittenLater(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(t.TempDir(), "tokens")
	mgr := busTokenManager(t)
	mgr.TokenDir = filepath.Join(blocker, "tokens") // a directory cannot be made under a file
	sess := seat("plain", "claude")
	sess.State = api.SessionRunning
	mgr.planLaunch(sess)
	if sess.BusUser != "" {
		t.Fatalf("BusUser = %q after a failed password write, want none", sess.BusUser)
	}
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	mgr.TokenDir = good

	mgr.RestoreSecretFiles()

	if _, err := os.Stat(mgr.passFilePath(sess.Key())); !os.IsNotExist(err) {
		t.Errorf("a password file was written after the launch could not file one (stat err = %v)", err)
	}
}

// A seat launched before the move holds its files under the old directory, and
// deleting its session takes them with it.
func TestRemovingASessionAlsoRemovesItsFilesFromTheLegacyDirectory(t *testing.T) {
	mgr := busTokenManager(t)
	mgr.LegacyTokenDir = filepath.Join(t.TempDir(), "legacy")
	if err := os.MkdirAll(mgr.LegacyTokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := "acme/squad-plain-g1-0"
	legacy := []string{secretFileIn(mgr.LegacyTokenDir, key, ".token"), secretFileIn(mgr.LegacyTokenDir, key, ".pass")}
	for _, p := range legacy {
		if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mgr.removeTokenFile(api.Session{Workspace: "acme", Name: "squad-plain-g1-0"})

	for _, p := range legacy {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s survives the session (stat err = %v)", p, err)
		}
	}
}
