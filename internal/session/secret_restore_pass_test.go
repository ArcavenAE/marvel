package session

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/tmux"
)

// I-872 S3: the reconcile pass restores a seat's token and password files when
// needsRepair says so, without a mint, and records what it did. These tests
// drive RestoreSecretFiles, the pass step, and the adopt path on a manager with
// a private token directory; no test opens a real marvel home.

func storedOf(t *testing.T, mgr *Manager, key string) api.Session {
	t.Helper()
	got, err := mgr.store.GetSession(key)
	if err != nil {
		t.Fatalf("get session %s: %v", key, err)
	}
	return got
}

func updateStored(t *testing.T, mgr *Manager, key string, fn func(*api.Session)) {
	t.Helper()
	if err := mgr.store.UpdateSession(key, func(s *api.Session) error {
		fn(s)
		return nil
	}); err != nil {
		t.Fatalf("update session %s: %v", key, err)
	}
}

// eventKinds lists the kinds of the events the manager has emitted, oldest
// first, restricted to the secret.file ones.
func secretEventKinds(mgr *Manager) []events.Kind {
	var out []events.Kind
	for _, ev := range mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 0) {
		if strings.HasPrefix(string(ev.Kind), "secret.file.") {
			out = append(out, ev.Kind)
		}
	}
	return out
}

func TestTheReconcilePassRestoresAMissingTokenFileWhileTheTokenIsHeld(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, _ := liveSeat(t, mgr, true)
	key := sess.Key()
	// An S4 refusal on record from before the restore. The first accepted beat
	// clears it, not the restore: a written file is not an admitted seat.
	updateStored(t, mgr, key, func(s *api.Session) {
		s.RefusedSince, s.RefusedCause, s.RefusedCount = time.Now().UTC(), "token-file-missing", 3
	})
	purge(t, tokenPath)

	if n := mgr.RestoreSecretFiles(); n != 1 {
		t.Errorf("RestoreSecretFiles() = %d, want 1 (the token file)", n)
	}

	assertPrivateFile(t, tokenPath, testToken)
	got := storedOf(t, mgr, key)
	if got.SecretRepairs != 1 || got.SecretRepairCause != "missing" || got.SecretRepairLast.IsZero() {
		t.Errorf("repair record = %d repairs, last cause %q at %v, want 1, missing and a time", got.SecretRepairs, got.SecretRepairCause, got.SecretRepairLast)
	}
	if got.RefusedCause != "token-file-missing" || got.RefusedCount != 3 {
		t.Errorf("S4 refusal record = %q x%d, want it left for the first accepted beat to clear", got.RefusedCause, got.RefusedCount)
	}
	if cause := needsRepair(got, tokenFile, statOf(tokenPath), ""); cause != "" {
		t.Errorf("needsRepair after the restore = %q, want none: the written hash and fingerprint are committed", cause)
	}
}

func statOf(path string) *api.FileStat {
	fp := fingerprintOfFile(path)
	if fp.IsZero() {
		return nil
	}
	return &fp
}

func TestTheReconcilePassRestoresAMissingPassFileForTheLaunchedUser(t *testing.T) {
	confirmed := false
	mgr := busTokenManager(t)
	mgr.Bus = switchingBus{confirmed: &confirmed}
	sess, _, passPath := liveSeat(t, mgr, true)
	purge(t, passPath)
	confirmed = true // the role user is confirmed after launch; the file held the team user's password

	mgr.RestoreSecretFiles()

	assertPrivateFile(t, passPath, "team-pw")
	got := storedOf(t, mgr, sess.Key())
	if got.BusUser != "squad" || got.PassFileHash != hashSecret("team-pw") {
		t.Errorf("record user %q hash matches team-pw %v, want the launched user and the hash of its password", got.BusUser, got.PassFileHash == hashSecret("team-pw"))
	}
	if got.SecretRepairs != 1 || got.SecretRepairCause != "missing" {
		t.Errorf("repair record = %d repairs, last cause %q, want 1 and missing", got.SecretRepairs, got.SecretRepairCause)
	}
}

func TestAReplacedOrTruncatedPassFileIsRewritten(t *testing.T) {
	for _, tc := range []struct {
		name   string
		file   string // "pass" or "token"
		damage func(t *testing.T, path string)
	}{
		{"pass replaced by a new inode", "pass", replaceFile},
		{"pass truncated", "pass", truncateFile},
		{"token replaced by a new inode", "token", replaceFile},
		{"token truncated", "token", truncateFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := busTokenManager(t)
			sess, tokenPath, passPath := liveSeat(t, mgr, true)
			path, want := passPath, testBusPass
			if tc.file == "token" {
				path, want = tokenPath, testToken
			}
			tc.damage(t, path)

			if n := mgr.RestoreSecretFiles(); n != 1 {
				t.Errorf("RestoreSecretFiles() = %d, want 1", n)
			}

			assertPrivateFile(t, path, want)
			got := storedOf(t, mgr, sess.Key())
			if got.SecretRepairs != 1 || got.SecretRepairCause != "fingerprint-changed" {
				t.Errorf("repair record = %d repairs, last cause %q, want 1 and fingerprint-changed", got.SecretRepairs, got.SecretRepairCause)
			}
		})
	}
}

// replaceFile puts a different file at path by rename, so it has a new inode.
func replaceFile(t *testing.T, path string) {
	t.Helper()
	other := filepath.Join(filepath.Dir(path), ".damage")
	if err := os.WriteFile(other, []byte("overwritten"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
}

func truncateFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
}

// rotatingBus answers PasswordFor with whatever password the broker holds now.
type rotatingBus struct {
	admittedBus
	pw *string
}

func (b rotatingBus) PasswordFor(string) (string, bool) { return *b.pw, true }

func TestARotatedPasswordIsWrittenToThePassFile(t *testing.T) {
	held := testBusPass
	mgr := busTokenManager(t)
	mgr.Bus = rotatingBus{pw: &held}
	sess, _, passPath := liveSeat(t, mgr, true)
	held = "rotated-pw" // the broker rotated the launched user's password; the file is untouched

	if n := mgr.RestoreSecretFiles(); n != 1 {
		t.Errorf("RestoreSecretFiles() = %d, want 1", n)
	}

	assertPrivateFile(t, passPath, "rotated-pw")
	got := storedOf(t, mgr, sess.Key())
	if got.PassFileHash != hashSecret("rotated-pw") || got.SecretRepairCause != "hash-changed" || got.SecretRepairs != 1 {
		t.Errorf("record hash matches the rotated password %v, last cause %q, repairs %d, want true, hash-changed and 1", got.PassFileHash == hashSecret("rotated-pw"), got.SecretRepairCause, got.SecretRepairs)
	}
	if n := mgr.RestoreSecretFiles(); n != 0 {
		t.Errorf("a second pass restored %d files, want 0: the file now matches", n)
	}
}

func TestAdoptAfterARestartRestoresThePasswordButNotTheToken(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, passPath := liveSeat(t, mgr, false) // only the token's hash is held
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
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Errorf("a token file exists for a seat that holds no token (stat err = %v)", err)
	}
	got := storedOf(t, mgr, sess.Key())
	if got.SecretRepairFailed != "token-not-held" {
		t.Errorf("repair condition = %q, want token-not-held: nothing to restore the token from", got.SecretRepairFailed)
	}
	mgr.RestoreSecretFiles()
	if got := storedOf(t, mgr, sess.Key()); got.SecretRepairFailed != "token-not-held" {
		t.Errorf("repair condition after another pass = %q, want it kept in HEALTH", got.SecretRepairFailed)
	}
}

// relaunchingBus swaps the seat's record for a new incarnation's, with new file
// paths, in the middle of the password lookup the restore makes.
type relaunchingBus struct {
	admittedBus
	relaunch func()
}

func (b relaunchingBus) PasswordFor(user string) (string, bool) {
	b.relaunch()
	return b.admittedBus.PasswordFor(user)
}

func TestRestoreNeverTouchesAnotherIncarnationsPath(t *testing.T) {
	mgr := busTokenManager(t)
	sess, _, passPath := liveSeat(t, mgr, true)
	key := sess.Key()
	dir := filepath.Dir(passPath)
	newPass := filepath.Join(dir, strings.Repeat("ab", 16))
	newToken := filepath.Join(dir, strings.Repeat("cd", 16))
	mgr.Bus = relaunchingBus{relaunch: func() {
		updateStored(t, mgr, key, func(s *api.Session) {
			s.TokenPath, s.PassPath = newToken, newPass
			s.TokenFileHash, s.PassFileHash = "", ""
			s.TokenFileStat, s.PassFileStat = api.FileStat{}, api.FileStat{}
		})
	}}
	purge(t, passPath)

	mgr.RestoreSecretFiles()

	if _, err := os.Stat(passPath); !os.IsNotExist(err) {
		t.Errorf("the old incarnation's path %s was written after a relaunch moved the record (stat err = %v)", passPath, err)
	}
	got := storedOf(t, mgr, key)
	if got.PassPath != newPass || got.PassFileHash != "" || got.SecretRepairs != 0 {
		t.Errorf("new incarnation record: path %q hash set %v repairs %d, want its own path, no hash and no repair stamped", got.PassPath, got.PassFileHash != "", got.SecretRepairs)
	}
}

func TestThePassEmitsMissingRestoreAndClearEvents(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, _ := liveSeat(t, mgr, true)
	purge(t, tokenPath)

	mgr.RestoreSecretFiles()

	want := []events.Kind{events.Kind("secret.file.missing"), events.Kind("secret.file.restored"), events.Kind("secret.file.clear")}
	got := secretEventKinds(mgr)
	if len(got) != len(want) {
		t.Fatalf("secret.file events = %v, want %v in order", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("secret.file event %d = %s, want %s", i, got[i], want[i])
		}
	}
	for _, ev := range mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 0) {
		if strings.Contains(ev.Message, testToken) || strings.Contains(ev.Message, testBusPass) {
			t.Errorf("event %s carries a secret value: %q", ev.Kind, ev.Message)
		}
	}
	mgr.RestoreSecretFiles()
	if again := secretEventKinds(mgr); len(again) != len(want) {
		t.Errorf("a pass with nothing to repair emitted more events: %v", again)
	}
}

func TestAFailedRestoreStaysInHealth(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, passPath := liveSeat(t, mgr, true)
	key := sess.Key()
	dir := filepath.Dir(tokenPath)
	purge(t, tokenPath, passPath)
	// A secrets directory that is not private is refused for any write.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if n := mgr.RestoreSecretFiles(); n != 0 {
		t.Errorf("RestoreSecretFiles() = %d with an unwritable directory, want 0", n)
	}
	first := storedOf(t, mgr, key)
	if first.SecretRepairFailed == "" {
		t.Errorf("repair condition empty after a failed restore, want a class in HEALTH")
	}
	for _, secret := range []string{testToken, testBusPass} {
		if strings.Contains(first.SecretRepairFailed, secret) {
			t.Errorf("repair condition carries a secret value: %q", first.SecretRepairFailed)
		}
	}
	mgr.RestoreSecretFiles()
	if got := storedOf(t, mgr, key); got.SecretRepairFailed == "" {
		t.Errorf("repair condition empty on the next pass, want it kept until a restore succeeds")
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.RestoreSecretFiles()

	assertPrivateFile(t, tokenPath, testToken)
	assertPrivateFile(t, passPath, testBusPass)
	if got := storedOf(t, mgr, key); got.SecretRepairFailed != "" {
		t.Errorf("repair condition %q after a successful restore, want it cleared", got.SecretRepairFailed)
	}
}

// The pass never waits on a session's writer lock: a launch or another repair
// that holds it is skipped, as the backfill does, so the pass is not stalled
// behind a slow write and an interleaved restore cannot overwrite a launch.
func TestRestoreSkipsASessionWhoseWriterLockIsHeld(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, _ := liveSeat(t, mgr, true)
	purge(t, tokenPath)
	lock := mgr.sessionLock(sess.Key())
	lock.Lock()
	var once sync.Once
	release := func() { once.Do(lock.Unlock) }
	defer release()

	done := make(chan int, 1)
	go func() { done <- mgr.RestoreSecretFiles() }()
	select {
	case n := <-done:
		if n != 0 {
			t.Errorf("RestoreSecretFiles() = %d while the session's writer lock is held, want 0", n)
		}
	case <-time.After(time.Second):
		t.Errorf("RestoreSecretFiles() waited on a held writer lock, want the session skipped")
		release()
		<-done
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Errorf("the token file was written while the writer lock was held (stat err = %v)", err)
	}
}

// A seat that holds token-not-held after a restart still reports the onset of a
// password file repair: the standing condition is about the token file only.
func TestATokenNotHeldConditionDoesNotHideThePasswordFilesOnset(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, passPath := liveSeat(t, mgr, false) // only the token's hash is held
	purge(t, tokenPath)
	updateStored(t, mgr, sess.Key(), func(s *api.Session) { s.SecretRepairFailed = "token-not-held" })
	purge(t, passPath)

	if n := mgr.RestoreSecretFiles(); n != 1 {
		t.Fatalf("RestoreSecretFiles() = %d, want 1: the password file", n)
	}

	want := []events.Kind{events.KindSecretFileMissing, events.KindSecretFileRestored, events.KindSecretFileClear}
	got := secretEventKinds(mgr)
	if len(got) != len(want) {
		t.Fatalf("secret.file events = %v, want %v: the onset of the password repair was hidden by the token's standing condition", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("secret.file events = %v, want %v", got, want)
		}
	}
	if rec := storedOf(t, mgr, sess.Key()); rec.SecretRepairFailed != "token-not-held" {
		t.Errorf("repair condition = %q, want token-not-held still set", rec.SecretRepairFailed)
	}
}

// The onset is emitted once per condition, not once per failing pass: a seat
// whose restore keeps failing says so once, and a clear and a new loss say it
// again. A mutant that never remembers the open onset emits secret.file.missing
// on every failing pass.
func TestAFailingRestoreEmitsOneOnsetAndAFreshOneAfterTheClear(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, _ := liveSeat(t, mgr, true)
	dir := filepath.Dir(tokenPath)
	purge(t, tokenPath)
	if err := os.Chmod(dir, 0o755); err != nil { // not private: every write is refused
		t.Fatal(err)
	}

	mgr.RestoreSecretFiles()
	mgr.RestoreSecretFiles()
	if got := secretEventKinds(mgr); len(got) != 1 || got[0] != events.Kind("secret.file.missing") {
		t.Fatalf("two failing passes emitted %v, want exactly one secret.file.missing", got)
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr.RestoreSecretFiles()
	want := []events.Kind{"secret.file.missing", "secret.file.restored", "secret.file.clear"}
	if got := secretEventKinds(mgr); !sameKinds(got, want) {
		t.Fatalf("after the directory is fixed the events are %v, want %v", got, want)
	}

	purge(t, tokenPath)
	mgr.RestoreSecretFiles()
	want = append(want, "secret.file.missing", "secret.file.restored", "secret.file.clear")
	if got := secretEventKinds(mgr); !sameKinds(got, want) {
		t.Errorf("after a new loss the events are %v, want %v: a new onset, then its restore and clear", got, want)
	}
}

func sameKinds(a, b []events.Kind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A relaunch under the same session name gets new file paths. An onset left
// open for the old incarnation's file must not hide the new one's.
func TestARelaunchUnderTheSameNameDoesNotInheritAnOpenOnset(t *testing.T) {
	mgr := busTokenManager(t)
	sess, tokenPath, _ := liveSeat(t, mgr, true)
	key := sess.Key()
	dir := filepath.Dir(tokenPath)
	purge(t, tokenPath)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr.RestoreSecretFiles()
	if got := secretEventKinds(mgr); len(got) != 1 {
		t.Fatalf("first incarnation emitted %v, want one secret.file.missing", got)
	}

	updateStored(t, mgr, key, func(s *api.Session) {
		s.TokenPath = filepath.Join(dir, strings.Repeat("ab", 16))
		s.PassPath = filepath.Join(dir, strings.Repeat("cd", 16))
		s.TokenFileHash, s.PassFileHash = "", ""
		s.TokenFileStat, s.PassFileStat = api.FileStat{}, api.FileStat{}
	})
	mgr.RestoreSecretFiles()

	missing := 0
	for _, ev := range mgr.Events.(*events.Ring).Snapshot(events.Filter{Kind: events.Kind("secret.file.missing")}, 0) {
		if strings.Contains(ev.Message, "token file") {
			missing++
		}
	}
	if missing < 2 {
		t.Errorf("token secret.file.missing events = %d after a relaunch moved the paths, want a new token onset for the new file (2 in all)", missing)
	}
}
