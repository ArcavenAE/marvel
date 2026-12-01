package session

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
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

// sweepManager is a manager whose secrets directory exists, private, and is
// returned. Its sweep lock is released when the test ends.
func sweepManager(t *testing.T) (*Manager, string) {
	t.Helper()
	mgr := busTokenManager(t)
	dir := mgr.TokenDir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.releaseSweepLock)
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
	// A second seat that is still running keeps its legacy files.
	running := seat("plain", "claude")
	running.Name = "squad-plain-g2-0"
	running.State, running.PaneID = api.SessionRunning, "%2"
	if err := mgr.store.CreateSession(running); err != nil {
		t.Fatal(err)
	}
	runKey := running.Key()
	runTok := writeLegacyFile(t, interim, runKey, ".token", testToken, 0o600)
	updateStored(t, mgr, runKey, func(s *api.Session) { s.TokenPath, s.LegacyPath = runTok, markLegacy })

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
		mgr := busTokenManager(t)
		real := t.TempDir()
		victim := sweepFile(t, real, sweepA)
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
	})
}
