package session

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
)

// I-872 S7: at start the daemon sweeps its own secrets directory, and only
// while it holds a flock on a lock file there. It removes files named by the
// 32-hex pattern that no record names, and the recorded legacy files of a seat
// that has ended. It follows no link, touches no other directory, and emits one
// event per file. These tests drive SweepSecretFiles on a manager with a private
// secrets directory.

const (
	sweepA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sweepB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sweepC = "cccccccccccccccccccccccccccccccc"
)

// sweepManagerNoRecords is a manager whose secrets directory is the layout's own
// (<marvel home>/run/launch-secrets, with MARVEL_HOME pointing at a short scratch
// home), private and existing, and whose store is backed by a freshly created
// state file holding no session record. It returns the directory. Its sweep lock
// is released when the test ends.
func sweepManagerNoRecords(t *testing.T) (*Manager, string) {
	t.Helper()
	home := shortHome(t)
	t.Setenv(paths.HomeEnv, home)
	dir := paths.WithHome(home).SecretsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr := busTokenManager(t)
	mgr.TokenDir = dir
	if err := mgr.store.OpenBolt(filepath.Join(t.TempDir(), "state.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.store.CloseBolt() })
	t.Cleanup(mgr.releaseSweepLock)
	return mgr, dir
}

// sweepManager is sweepManagerNoRecords with one running session on record that
// names no file, so the store is not empty and the sweep may run.
func sweepManager(t *testing.T) (*Manager, string) {
	t.Helper()
	mgr, dir := sweepManagerNoRecords(t)
	anchor := seat("plain", "claude")
	anchor.Name = "squad-plain-g9-0"
	anchor.State, anchor.PaneID = api.SessionRunning, "%9"
	// A recorded path, so this seat does not hold the sweep back (n0sjw).
	anchor.TokenPath = filepath.Join(dir, ".anchor-token")
	if err := mgr.store.CreateSession(anchor); err != nil {
		t.Fatal(err)
	}
	return mgr, dir
}

func sweepFile(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTheSweepRemovesOnlyUnrecordedPatternFiles(t *testing.T) {
	mgr, dir := sweepManager(t)
	orphan := sweepFile(t, dir, sweepA)
	other := sweepFile(t, dir, "notes.txt")
	short := sweepFile(t, dir, "aaaa")

	if n := mgr.SweepSecretFiles(); n != 1 {
		t.Errorf("SweepSecretFiles() = %d, want 1 (the unrecorded pattern file)", n)
	}

	if exists(orphan) {
		t.Errorf("the unrecorded pattern file %s survives the sweep", orphan)
	}
	for _, p := range []string{other, short} {
		if !exists(p) {
			t.Errorf("%s does not match the pattern and was removed", p)
		}
	}
	if !exists(filepath.Join(dir, ".sweep.lock")) {
		t.Error("the lock file is not in the secrets directory after the sweep")
	}
}

func TestARecordedPatternFileOfALiveSessionSurvivesTheSweep(t *testing.T) {
	mgr, dir := sweepManager(t)
	sess := legacySeat(t, mgr, "squad")
	live := sweepFile(t, dir, sweepB)
	orphan := sweepFile(t, dir, sweepA)
	updateStored(t, mgr, sess.Key(), func(s *api.Session) { s.TokenPath = live })

	mgr.SweepSecretFiles()

	if !exists(live) {
		t.Errorf("the file %s is named by a live session's record and was removed", live)
	}
	if exists(orphan) {
		t.Errorf("the unrecorded file %s survives beside it", orphan)
	}
}

func TestTheSweepEmitsAnEventPerFile(t *testing.T) {
	mgr, dir := sweepManager(t)
	sweepFile(t, dir, sweepA)
	sweepFile(t, dir, sweepB)
	sweepFile(t, dir, sweepC)

	mgr.SweepSecretFiles()

	swept := 0
	for _, ev := range mgr.Events.(*events.Ring).Snapshot(events.Filter{}, 0) {
		if ev.Kind != events.KindSecretFileSwept {
			continue
		}
		swept++
		if ev.Message == "" || strings.Contains(ev.Message, testToken) || strings.Contains(ev.Message, testBusPass) {
			t.Errorf("a swept event message %q is empty or carries a secret value", ev.Message)
		}
	}
	if swept != 3 {
		t.Errorf("secret.file.swept events = %d, want 3, one per file removed", swept)
	}
	if again := mgr.SweepSecretFiles(); again != 0 {
		t.Errorf("a second sweep removed %d files, want 0", again)
	}
}

func TestTheSweepNeverTouchesAnotherTokenDir(t *testing.T) {
	mgr, dir := sweepManager(t)
	interim, temp := legacyDirs(t, mgr)
	elsewhere := t.TempDir()
	var keep []string
	for _, d := range []string{interim, temp, elsewhere} {
		keep = append(keep, sweepFile(t, d, sweepA))
	}
	inside := sweepFile(t, dir, sweepB)

	mgr.SweepSecretFiles()

	for _, p := range keep {
		if !exists(p) {
			t.Errorf("the sweep removed %s, outside the secrets directory", p)
		}
	}
	if exists(inside) {
		t.Errorf("the sweep left %s, the unrecorded file in its own secrets directory", inside)
	}
}

func TestTheSweepDoesNothingInADirItCannotLock(t *testing.T) {
	mgr, dir := sweepManager(t)
	orphan := sweepFile(t, dir, sweepA)
	lock, err := os.OpenFile(filepath.Join(dir, ".sweep.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the test could not take the lock first: %v", err)
	}

	if n := mgr.SweepSecretFiles(); n != 0 {
		t.Errorf("SweepSecretFiles() = %d in a directory another process holds the lock on, want 0", n)
	}

	if !exists(orphan) {
		t.Errorf("%s was removed although the sweep could not lock the directory", orphan)
	}

	// The same directory is swept once the other holder lets go.
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if n := mgr.SweepSecretFiles(); n != 1 || exists(orphan) {
		t.Errorf("after the lock was released SweepSecretFiles() = %d and the file survives = %v, want 1 and false", n, exists(orphan))
	}
}

func TestTheSweepRemovesARecordedLegacyPathWhoseSessionIsGone(t *testing.T) {
	mgr, _ := sweepManager(t)
	interim, _ := legacyDirs(t, mgr)
	ended := legacySeat(t, mgr, "squad")
	endedKey := ended.Key()
	tok := writeLegacyFile(t, interim, endedKey, ".token", testToken, 0o600)
	pass := writeLegacyFile(t, interim, endedKey, ".pass", testBusPass, 0o600)
	updateStored(t, mgr, endedKey, func(s *api.Session) {
		s.TokenPath, s.PassPath, s.LegacyPath = tok, pass, markLegacy
		s.State = api.SessionFailed
	})
	// A second seat that is still running keeps the file its record names. It
	// carries no legacy mark: a live seat with a legacy mark holds the whole sweep
	// (n0sjw), which secret_sweep_guard_test.go covers.
	running := seat("plain", "claude")
	running.Name = "squad-plain-g2-0"
	running.State, running.PaneID = api.SessionRunning, "%2"
	if err := mgr.store.CreateSession(running); err != nil {
		t.Fatal(err)
	}
	runKey := running.Key()
	runTok := writeLegacyFile(t, interim, runKey, ".token", testToken, 0o600)
	updateStored(t, mgr, runKey, func(s *api.Session) { s.TokenPath = runTok })

	if n := mgr.SweepSecretFiles(); n != 2 {
		t.Errorf("SweepSecretFiles() = %d, want 2 (the ended seat's legacy token and password files)", n)
	}
	if !exists(runTok) {
		t.Errorf("the legacy file %s of a running seat was removed", runTok)
	}

	for _, p := range []string{tok, pass} {
		if exists(p) {
			t.Errorf("the recorded legacy file %s of an ended seat survives the sweep", p)
		}
	}
}

func TestTheSweepFollowsNoLink(t *testing.T) {
	t.Run("a link inside the directory", func(t *testing.T) {
		mgr, dir := sweepManager(t)
		outside := sweepFile(t, t.TempDir(), "target")
		if err := os.Symlink(outside, filepath.Join(dir, sweepA)); err != nil {
			t.Fatal(err)
		}
		orphan := sweepFile(t, dir, sweepB)

		mgr.SweepSecretFiles()

		if !exists(outside) {
			t.Errorf("the sweep removed %s through a link in the secrets directory", outside)
		}
		if exists(orphan) {
			t.Errorf("the plain unrecorded file %s survives the sweep", orphan)
		}
	})

	t.Run("the directory itself is a link", func(t *testing.T) {
		// A layout and a state-backed store are in place, so the sweep refuses this
		// directory for what it is (a link to a directory that is not the layout's)
		// and not for want of either.
		mgr, layoutDir := sweepManager(t)
		real := t.TempDir()
		victim := sweepFile(t, real, sweepA)
		ours := sweepFile(t, layoutDir, sweepB)
		mgr.TokenDir = filepath.Join(t.TempDir(), "secrets-link")
		if err := os.Symlink(real, mgr.TokenDir); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(mgr.releaseSweepLock)

		if n := mgr.SweepSecretFiles(); n != 0 {
			t.Errorf("SweepSecretFiles() = %d through a linked secrets directory, want 0", n)
		}
		if !exists(victim) {
			t.Errorf("the sweep removed %s by following a link to the directory", victim)
		}
		if exists(filepath.Join(real, ".sweep.lock")) {
			t.Errorf("a lock file was created in %s through a linked secrets directory", real)
		}
		if !exists(ours) {
			t.Errorf("the sweep removed %s from the layout's own directory while refusing the link", ours)
		}
	})
}

// Any record that names a pattern file keeps it; only the legacy files of an
// ended seat go. The file of an unmarked ended seat is left for the seat's own
// delete path, which removes it at the recorded path.
func TestARecordedPatternFileOfAnUnmarkedEndedSeatSurvivesTheSweep(t *testing.T) {
	mgr, dir := sweepManager(t)
	sess := legacySeat(t, mgr, "squad")
	ended := sweepFile(t, dir, sweepB)
	orphan := sweepFile(t, dir, sweepA)
	updateStored(t, mgr, sess.Key(), func(s *api.Session) {
		s.TokenPath, s.State = ended, api.SessionFailed
	})

	n := mgr.SweepSecretFiles()

	if !exists(ended) {
		t.Errorf("the file %s is recorded by an unmarked ended seat and the sweep removed it", ended)
	}
	if n != 1 || exists(orphan) {
		t.Errorf("SweepSecretFiles() = %d and the unrecorded file survives = %v, want 1 and false", n, exists(orphan))
	}
}

// The temp class: a recorded legacy file inside a marvel-tokens directory goes
// when its session has ended, and nothing else in that directory does (the
// design bars sweeping $TMPDIR/marvel-tokens-* wholesale).
func TestTheSweepInTheTempClassRemovesOnlyARecordedLegacyFileOfAnEndedSeat(t *testing.T) {
	mgr, dir := sweepManager(t)
	_, temp := legacyDirs(t, mgr)
	ended := legacySeat(t, mgr, "squad")
	endedKey := ended.Key()
	recorded := writeLegacyFile(t, temp, endedKey, ".token", testToken, 0o600)
	updateStored(t, mgr, endedKey, func(s *api.Session) {
		s.TokenPath, s.LegacyPath, s.State = recorded, markLegacy, api.SessionFailed
	})
	stranger := sweepFile(t, temp, sweepA) // a pattern name no record names
	other := sweepFile(t, temp, "keep.me")
	orphan := sweepFile(t, dir, sweepB)

	n := mgr.SweepSecretFiles()

	if exists(recorded) {
		t.Errorf("the recorded legacy file %s of an ended seat survives in the temp class", recorded)
	}
	for _, p := range []string{stranger, other} {
		if !exists(p) {
			t.Errorf("%s is in the temp class and no record names it, and the sweep removed it", p)
		}
	}
	if n != 2 || exists(orphan) {
		t.Errorf("SweepSecretFiles() = %d, orphan survives = %v, want 2 (the recorded file and the secrets-dir orphan) and false", n, exists(orphan))
	}
}

// Only a lowercase 32-hex name is the pattern (hexName): an uppercase name and
// a <hex>.token name are not, and stay.
func TestTheSweepTreatsOnlyTheExactPatternAsAPatternName(t *testing.T) {
	mgr, dir := sweepManager(t)
	upper := sweepFile(t, dir, strings.ToUpper(sweepA))
	withExt := sweepFile(t, dir, sweepB+".token")
	orphan := sweepFile(t, dir, sweepC)

	n := mgr.SweepSecretFiles()

	for _, p := range []string{upper, withExt} {
		if !exists(p) {
			t.Errorf("%s does not match the pattern and the sweep removed it", p)
		}
	}
	if n != 1 || exists(orphan) {
		t.Errorf("SweepSecretFiles() = %d, pattern orphan survives = %v, want 1 and false", n, exists(orphan))
	}
}

// The sweep is a start-up step. A later reconcile pass does not run it, so a
// file that appears after start is left alone.
func TestTheSweepRunsAtStartNotOnALaterPass(t *testing.T) {
	mgr, dir := sweepManager(t)
	first := sweepFile(t, dir, sweepA)
	mgr.SweepSecretFiles()
	if exists(first) {
		t.Fatalf("the start-up sweep left %s", first)
	}
	later := sweepFile(t, dir, sweepB)

	mgr.RestoreSecretFiles()
	mgr.BackfillSecretFiles()

	if !exists(later) {
		t.Errorf("a reconcile pass removed %s, which appeared after start", later)
	}
}

// The sweep deletes, so it runs only in the layout's own secrets directory. A
// MARVEL_TOKEN_DIR override that names another directory may hold another
// daemon's live files, and this daemon's store knows nothing of them. The
// comparison is of resolved paths: filepath.EvalSymlinks then filepath.Abs on
// both the override and the layout's SecretsDir().
func TestTheSweepLeavesAFileUnderATokenDirOverride(t *testing.T) {
	mgr, layoutDir := sweepManager(t)
	override := filepath.Join(t.TempDir(), "other-daemon")
	if err := os.MkdirAll(override, 0o700); err != nil {
		t.Fatal(err)
	}
	theirs := sweepFile(t, override, sweepA)
	ours := sweepFile(t, layoutDir, sweepB)
	mgr.TokenDir = override

	n := mgr.SweepSecretFiles()

	if !exists(theirs) {
		t.Errorf("the sweep removed %s from a token directory the override set, which is not the layout's", theirs)
	}
	if n != 0 || !exists(ours) {
		t.Errorf("SweepSecretFiles() = %d and the layout dir's file survives = %v, want 0 and true: nothing is swept under an override", n, exists(ours))
	}
}

// An override that resolves to the layout's own directory is not another
// directory, so it still sweeps, and a record that names a file by the
// override's spelling still keeps it.
func TestTheSweepStillSweepsAnOverrideThatResolvesToTheLayoutDir(t *testing.T) {
	mgr, layoutDir := sweepManager(t)
	orphan := sweepFile(t, layoutDir, sweepA)
	kept := sweepFile(t, layoutDir, sweepB)

	t.Run("a symlinked override", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "secrets-link")
		if err := os.Symlink(layoutDir, link); err != nil {
			t.Fatal(err)
		}
		mgr.TokenDir = link
		sess := legacySeat(t, mgr, "squad")
		updateStored(t, mgr, sess.Key(), func(s *api.Session) { s.TokenPath = filepath.Join(link, sweepB) })

		n := mgr.SweepSecretFiles()

		if exists(orphan) || n != 1 {
			t.Errorf("SweepSecretFiles() = %d and the unrecorded file survives = %v, want 1 and false for an override equal to the layout dir", n, exists(orphan))
		}
		if !exists(kept) {
			t.Errorf("%s is named by a record through the override's spelling and the sweep removed it", kept)
		}
	})

	t.Run("a relative override", func(t *testing.T) {
		more := sweepFile(t, layoutDir, sweepC)
		// The first subtest's link is gone with its temp dir; the record now names
		// the kept file by the layout's own path.
		for _, sess := range mgr.store.ListSessions() {
			updateStored(t, mgr, sess.Key(), func(s *api.Session) { s.TokenPath = kept })
		}
		resolved, err := filepath.EvalSymlinks(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(filepath.Dir(resolved))
		mgr.releaseSweepLock()
		mgr.TokenDir = filepath.Join(".", filepath.Base(resolved))

		n := mgr.SweepSecretFiles()

		if exists(more) || n != 1 {
			t.Errorf("SweepSecretFiles() = %d and the unrecorded file survives = %v, want 1 and false for a relative override equal to the layout dir", n, exists(more))
		}
		if !exists(kept) {
			t.Errorf("%s is named by a record and the sweep removed it under a relative override", kept)
		}
	})
}

// An in-memory store (no state file) holds no record at start, whatever the
// seats are, so every file looks unowned. Nothing is swept from it. This is the
// zero-records rule below at work: the manager has no separate rule for a missing
// state file, because the empty store is what that case amounts to at start.
func TestTheSweepDoesNothingForAStoreWithNoStateFile(t *testing.T) {
	home := shortHome(t)
	t.Setenv(paths.HomeEnv, home)
	dir := paths.WithHome(home).SecretsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr := busTokenManager(t) // api.NewStore(): no bolt file
	mgr.TokenDir = dir
	t.Cleanup(mgr.releaseSweepLock)
	live := sweepFile(t, dir, sweepA)

	n := mgr.SweepSecretFiles()

	if n != 0 || !exists(live) {
		t.Errorf("SweepSecretFiles() = %d and %s survives = %v, want 0 and true: an empty in-memory store names nothing", n, live, exists(live))
	}
}

// A state file that was deleted, or is new, is created empty by bolt's open, so
// the store has a state file behind it and still names no seat. Every file would
// look unowned. A store holding no session record sweeps nothing (director ruling
// 01M8QQ7RQM). The daemon calls the sweep once at start, and until adoption ends
// only read methods and resume answer, so no record can be written before it and
// no "created at this start" mark is kept.
func TestTheSweepDoesNothingForAStoreHoldingNoSessionRecords(t *testing.T) {
	mgr, dir := sweepManagerNoRecords(t)
	live := sweepFile(t, dir, sweepA)

	n := mgr.SweepSecretFiles()

	if n != 0 || !exists(live) {
		t.Errorf("SweepSecretFiles() = %d and %s survives = %v, want 0 and true: a store with no session record names no file", n, live, exists(live))
	}
}

// The daemon's own writes refuse a secrets directory that is a link, so the sweep
// does too: when the layout's own <home>/run/launch-secrets is a link, nothing is
// swept, though the override that names it resolves to itself. This is the case
// that reaches the link check, which a link under a temp dir (an override that
// differs from the layout) never does.
func TestTheSweepRefusesAGenuineLayoutSecretsDirThatIsALink(t *testing.T) {
	mgr, layoutDir := sweepManager(t)
	real := filepath.Join(t.TempDir(), "real-secrets")
	if err := os.Rename(layoutDir, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, layoutDir); err != nil {
		t.Fatal(err)
	}
	victim := sweepFile(t, real, sweepA)

	n := mgr.SweepSecretFiles()

	if n != 0 || !exists(victim) {
		t.Errorf("SweepSecretFiles() = %d and %s survives = %v, want 0 and true: the layout's secrets directory is a link", n, victim, exists(victim))
	}
	if exists(filepath.Join(real, ".sweep.lock")) {
		t.Errorf("a lock file was created in %s through the layout's linked secrets directory", real)
	}
}
