package session

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// lstatPrint is the fingerprint of the file as it is on disk now.
func lstatPrint(t *testing.T, path string) api.FileStat {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	fp, ok := api.FingerprintOf(fi)
	if !ok {
		t.Fatalf("no stat record for %s", path)
	}
	return fp
}

// launched runs the launch write for a seat and commits its record the way
// Create does, returning the committed record and the two file paths.
func launched(t *testing.T, mgr *Manager) (live api.Session, tokenPath, passPath string) {
	t.Helper()
	sess := seat("plain", "claude")
	plan := mgr.planLaunch(sess)
	tokenPath, passPath = plan.env[api.HeartbeatTokenFileEnv], plan.env[busPassFileEnv]
	if tokenPath == "" || passPath == "" {
		t.Fatalf("launch wrote token file %q and password file %q, want both", tokenPath, passPath)
	}
	commitLaunchRecord(&live, sess, "%1", 4242)
	return live, tokenPath, passPath
}

func TestLaunchCommitsTheWrittenHashAndFingerprint(t *testing.T) {
	mgr := busTokenManager(t)

	live, tokenPath, passPath := launched(t, mgr)

	if want := api.HashHeartbeatToken(testToken); live.TokenFileHash != want {
		t.Errorf("TokenFileHash = %q, want the hash of the token written (%q)", live.TokenFileHash, want)
	}
	if want := hashSecret(testBusPass); live.PassFileHash != want {
		t.Errorf("PassFileHash = %q, want the hash of the password written (%q)", live.PassFileHash, want)
	}
	if got, want := live.TokenFileStat, lstatPrint(t, tokenPath); got != want {
		t.Errorf("TokenFileStat = %+v, want the lstat of the file %+v", got, want)
	}
	if got, want := live.PassFileStat, lstatPrint(t, passPath); got != want {
		t.Errorf("PassFileStat = %+v, want the lstat of the file %+v", got, want)
	}
}

// Guard: #1628 records the launched bus user, and this must keep holding when
// the broker has confirmed the per-role user.
func TestLaunchRecordsTheBusUser(t *testing.T) {
	confirmed := true
	mgr := busTokenManager(t)
	mgr.Bus = switchingBus{confirmed: &confirmed}

	live, _, _ := launched(t, mgr)

	if live.BusUser != "squad.plain" {
		t.Errorf("BusUser = %q, want the user the launch logged in as (squad.plain)", live.BusUser)
	}
}

// A rename changes the file's ctime, so a fingerprint taken before it would not
// match the file a later pass sees.
func TestTheFingerprintIsTakenAfterTheRename(t *testing.T) {
	mgr := busTokenManager(t)

	live, tokenPath, _ := launched(t, mgr)

	final := lstatPrint(t, tokenPath)
	if live.TokenFileStat.Ino != final.Ino || live.TokenFileStat.CtimeNs != final.CtimeNs {
		t.Errorf("fingerprint inode %d ctime %d, file at the final path has inode %d ctime %d",
			live.TokenFileStat.Ino, live.TokenFileStat.CtimeNs, final.Ino, final.CtimeNs)
	}
	if live.TokenFileStat.Size != int64(len(testToken)) {
		t.Errorf("fingerprint size = %d, want %d (the token as written)", live.TokenFileStat.Size, len(testToken))
	}
}

func goodRecord() (api.Session, api.FileStat) {
	base := api.FileStat{Dev: 1, Ino: 100, Size: 10, Mode: 0o100600, UID: 501, MtimeNs: 5, CtimeNs: 7}
	h := api.HashHeartbeatToken(testToken)
	return api.Session{HeartbeatTokenHash: h, TokenFileHash: h, TokenFileStat: base, PassFileStat: base}, base
}

func TestNeedsRepairOnAMissingFile(t *testing.T) {
	rec, _ := goodRecord()
	if got := needsRepair(rec, tokenFile, nil, ""); got != repairMissing {
		t.Errorf("needsRepair(token, no file) = %q, want %q", got, repairMissing)
	}
	if got := needsRepair(rec, passFile, nil, ""); got != repairMissing {
		t.Errorf("needsRepair(password, no file) = %q, want %q", got, repairMissing)
	}
}

func TestNeedsRepairOnAReplacedFile(t *testing.T) {
	rec, cur := goodRecord()
	cur.Ino++ // a new inode: the file was replaced
	if got := needsRepair(rec, tokenFile, &cur, ""); got != repairFingerprint {
		t.Errorf("needsRepair(new inode) = %q, want %q", got, repairFingerprint)
	}
}

func TestNeedsRepairOnATruncatedFile(t *testing.T) {
	rec, cur := goodRecord()
	cur.Size = 0
	if got := needsRepair(rec, tokenFile, &cur, ""); got != repairFingerprint {
		t.Errorf("needsRepair(size) = %q, want %q", got, repairFingerprint)
	}
}

// cp -p onto the live file keeps inode, size and mtime; ctime is the one field
// it cannot keep.
func TestNeedsRepairOnACopyOntoTheFile(t *testing.T) {
	rec, cur := goodRecord()
	cur.CtimeNs++
	if got := needsRepair(rec, tokenFile, &cur, ""); got != repairFingerprint {
		t.Errorf("needsRepair(ctime only) = %q, want %q", got, repairFingerprint)
	}
}

// The record's written hash against the record's current hash: no file is
// opened, so the check cannot be given one.
func TestNeedsRepairWhenTheWrittenHashIsNotTheCurrentHash(t *testing.T) {
	rec, cur := goodRecord()
	rec.HeartbeatTokenHash = api.HashHeartbeatToken("a token minted after the file was written")
	if got := needsRepair(rec, tokenFile, &cur, ""); got != repairHashChanged {
		t.Errorf("needsRepair(hash differs) = %q, want %q", got, repairHashChanged)
	}
}

// Guard: an unchanged file needs nothing.
func TestNeedsRepairIsNoneForAnUnchangedFile(t *testing.T) {
	rec, cur := goodRecord()
	for _, f := range []secretFile{tokenFile, passFile} {
		if got := needsRepair(rec, f, &cur, ""); got != "" {
			t.Errorf("needsRepair(unchanged, file %d) = %q, want none", f, got)
		}
	}
}

// A launch and a repair of one session write the same files, so one lock covers
// both: a write of the session waits while the lock is held.
func TestLaunchAndRepairOfOneSessionNeverInterleave(t *testing.T) {
	mgr := busTokenManager(t)
	sess := seat("plain", "claude")
	held, release := make(chan struct{}), make(chan struct{})
	go mgr.withSessionLock(sess.Key(), func() {
		close(held)
		<-release
	})
	<-held
	done := make(chan struct{})
	go func() {
		_, _ = mgr.writeTokenFile(sess)
		close(done)
	}()

	select {
	case <-done:
		t.Error("a write of the session completed while its writer lock was held")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the write did not complete after the lock was released")
	}
}

// The lock is per session and covers both files: another session's write is not
// held up by it, and the password write of the same session is. A single global
// lock, or a lock taken only inside writeTokenFile, fails one of these.
func TestTheWriterLockIsPerSessionAndCoversBothFiles(t *testing.T) {
	mgr := busTokenManager(t)
	sess := seat("plain", "claude")
	other := seat("filed", "filed")
	held, release := make(chan struct{}), make(chan struct{})
	go mgr.withSessionLock(sess.Key(), func() {
		close(held)
		<-release
	})
	<-held
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	otherDone := make(chan struct{})
	go func() {
		_, _ = mgr.writeTokenFile(other)
		close(otherDone)
	}()
	select {
	case <-otherDone:
	case <-time.After(2 * time.Second):
		t.Error("a write for a different session waited on this session's lock")
	}

	passDone := make(chan struct{})
	go func() {
		_, _ = mgr.writePassFile(sess, testBusPass)
		close(passDone)
	}()
	select {
	case <-passDone:
		t.Error("the password write of the session completed while its writer lock was held")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case <-passDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the password write did not complete after the lock was released")
	}
}

// Guard: a record made by an S1-only build has no fingerprint and no written
// hash. Before the backfill gives it both, needsRepair has nothing to compare and
// must not call the file changed.
func TestNeedsRepairIsNotFingerprintChangedForARecordWithNoFingerprintYet(t *testing.T) {
	cur := api.FileStat{Dev: 1, Ino: 100, Size: 10, Mode: 0o100600, UID: 501, MtimeNs: 5, CtimeNs: 7}
	rec := api.Session{HeartbeatTokenHash: api.HashHeartbeatToken(testToken)}
	for _, f := range []secretFile{tokenFile, passFile} {
		if got := needsRepair(rec, f, &cur, ""); got != "" {
			t.Errorf("needsRepair(no fingerprint yet, file %d) = %q, want none", f, got)
		}
	}
}

// storedS1Record launches a seat with recorded paths, stores it as running, then
// clears the written hash and fingerprint, which is what an S1-only build leaves.
func storedS1Record(t *testing.T, mgr *Manager) (api.Session, string, string) {
	t.Helper()
	sess := secretFor(t, mgr.TokenDir)
	sess.State = api.SessionRunning
	sess.PaneID = "%1"
	sess.HeartbeatTokenHash = api.HashHeartbeatToken(testToken)
	mgr.planLaunch(sess)
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}
	clear := func(s *api.Session) error {
		s.TokenFileHash, s.PassFileHash = "", ""
		s.TokenFileStat, s.PassFileStat = api.FileStat{}, api.FileStat{}
		return nil
	}
	if err := mgr.store.UpdateSession(sess.Key(), clear); err != nil {
		t.Fatal(err)
	}
	got, err := mgr.store.GetSession(sess.Key())
	if err != nil {
		t.Fatal(err)
	}
	return got, sess.TokenPath, sess.PassPath
}

func TestARunningRecordWithNoWrittenHashIsBackfilledNotSkipped(t *testing.T) {
	mgr := busTokenManager(t)
	rec, tokenPath, passPath := storedS1Record(t, mgr)

	mgr.BackfillSecretFiles()

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.TokenFileHash != got.HeartbeatTokenHash || got.TokenFileHash == "" {
		t.Errorf("TokenFileHash = %q, want the record's current hash %q (copied, the file is not opened)", got.TokenFileHash, got.HeartbeatTokenHash)
	}
	if want := lstatPrint(t, tokenPath); got.TokenFileStat != want {
		t.Errorf("TokenFileStat = %+v, want the lstat of the file %+v", got.TokenFileStat, want)
	}
	if want := lstatPrint(t, passPath); got.PassFileStat != want {
		t.Errorf("PassFileStat = %+v, want the lstat of the file %+v", got.PassFileStat, want)
	}
	// Director ruling (a): the password's written hash is the hash of the bus
	// password for the recorded BusUser, taken from the bus, not from the file.
	if want := hashSecret(testBusPass); got.PassFileHash != want {
		t.Errorf("PassFileHash = %q, want the hash of the recorded user's password (%q)", got.PassFileHash, want)
	}
}

// With no recorded BusUser the password's hash cannot be taken from the bus, so
// it stays empty; the fingerprint is still taken.
func TestTheBackfillLeavesThePassHashEmptyWithoutABusUser(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, passPath := storedS1Record(t, mgr)
	if err := mgr.store.UpdateSession(rec.Key(), func(s *api.Session) error {
		s.BusUser = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	mgr.BackfillSecretFiles()

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.PassFileStat != lstatPrint(t, passPath) {
		t.Errorf("PassFileStat = %+v, want the fingerprint taken even without a bus user", got.PassFileStat)
	}
	if got.PassFileHash != "" {
		t.Errorf("PassFileHash = %q with no recorded BusUser, want none", got.PassFileHash)
	}
}

func TestAPassSkipsALaunchInFlight(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, _ := storedS1Record(t, mgr)
	hashOf := func() string {
		got, err := mgr.store.GetSession(rec.Key())
		if err != nil {
			t.Fatal(err)
		}
		return got.TokenFileHash
	}

	// Its session lock is held: the pass moves on without waiting for it.
	held, release, holderDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		mgr.withSessionLock(rec.Key(), func() {
			close(held)
			<-release
		})
		close(holderDone)
	}()
	<-held
	returned := make(chan struct{})
	go func() {
		mgr.BackfillSecretFiles()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("the pass waited on a session whose lock is held")
	}
	if h := hashOf(); h != "" {
		t.Errorf("the pass backfilled a session whose lock was held: TokenFileHash = %q", h)
	}
	close(release)
	<-holderDone // the holder has unlocked, so the lock really is free from here on

	// Its state is pending: still a launch in flight.
	if err := mgr.store.UpdateSession(rec.Key(), func(s *api.Session) error {
		s.State = api.SessionPending
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mgr.BackfillSecretFiles()
	if h := hashOf(); h != "" {
		t.Errorf("the pass backfilled a pending session: TokenFileHash = %q", h)
	}

	// Running, lock free: now it is backfilled.
	if err := mgr.store.UpdateSession(rec.Key(), func(s *api.Session) error {
		s.State = api.SessionRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mgr.BackfillSecretFiles()
	if h := hashOf(); h == "" {
		t.Error("a running session with its lock free was not backfilled")
	}
}

// Guard: the pass backfills and skips; the restore is S3's. A missing file is
// not rewritten by this step.
func TestTheBackfillPassDoesNotRestoreAMissingFile(t *testing.T) {
	mgr := busTokenManager(t)
	_, tokenPath, passPath := storedS1Record(t, mgr)
	purge(t, tokenPath, passPath)

	mgr.BackfillSecretFiles()

	for _, p := range []string{tokenPath, passPath} {
		if _, err := os.Stat(filepath.Clean(p)); !os.IsNotExist(err) {
			t.Errorf("%s was rewritten by the backfill pass (stat err = %v)", p, err)
		}
	}
}

// noLookupBus is a bus that offers credentials but no lookup by user name.
type noLookupBus struct{ admittedBus }

func (b noLookupBus) PasswordFor() {} // shadows the embedded method, so the lookup interface is not met

func TestTheBackfillLeavesThePassHashEmptyWhenTheBusOffersNoLookup(t *testing.T) {
	mgr := busTokenManager(t)
	rec, _, passPath := storedS1Record(t, mgr)
	mgr.Bus = noLookupBus{}

	mgr.BackfillSecretFiles()

	got, err := mgr.store.GetSession(rec.Key())
	if err != nil {
		t.Fatal(err)
	}
	if got.PassFileStat != lstatPrint(t, passPath) {
		t.Errorf("PassFileStat = %+v, want the fingerprint taken without a lookup", got.PassFileStat)
	}
	if got.PassFileHash != "" {
		t.Errorf("PassFileHash = %q from a bus with no lookup, want none", got.PassFileHash)
	}
}

// Director ruling A1 (i): the pass supplies the hashSecret value of the bus password for the
// recorded BusUser, from memory, as the current password hash, and needsRepair
// compares it with the written PassFileHash. After a rotation they differ.
func TestNeedsRepairOnAPasswordFileAfterARotation(t *testing.T) {
	rec, cur := goodRecord()
	rec.PassFileHash = hashSecret("the password before the rotation")

	got := needsRepair(rec, passFile, &cur, hashSecret("the password after the rotation"))

	if got != repairHashChanged {
		t.Errorf("needsRepair(password, rotated) = %q, want %q", got, repairHashChanged)
	}
}

// Guard: with no recorded BusUser or no lookup the pass supplies no current
// hash, so there is no hash-changed; with no written hash yet (a record before
// the backfill) there is nothing to compare either; and an unrotated password
// is not changed.
func TestNeedsRepairHasNoPasswordHashChangedWithoutBothHashes(t *testing.T) {
	rec, cur := goodRecord()
	rec.PassFileHash = hashSecret(testBusPass)

	cases := map[string]struct {
		rec     api.Session
		current string
	}{
		"no current hash supplied":      {rec, ""},
		"unrotated password":            {rec, hashSecret(testBusPass)},
		"no written hash on the record": {func() api.Session { r := rec; r.PassFileHash = ""; return r }(), hashSecret(testBusPass)},
	}
	for name, c := range cases {
		if got := needsRepair(c.rec, passFile, &cur, c.current); got != "" {
			t.Errorf("%s: needsRepair = %q, want none", name, got)
		}
	}
}
