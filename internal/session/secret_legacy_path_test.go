package session

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// I-872 S6: a seat cast before the recorded-path change has no TokenPath and no
// PassPath. On adopt and on every pass the daemon derives the path of each
// known legacy class (LegacyTokenDir, the temp directory before #1628, and
// PreRecordDir, #1628's key-derived names), records the one that checks out and
// marks the seat legacy-path. The password file of a marked seat is restored in
// place for the bus user it launched as; its token file never is. These tests
// drive the pass on a manager with private legacy directories and open no real
// marvel home.

const (
	markLegacy      = "legacy-path"
	markUnknown     = "legacy-path-unknown"
	markUnconfirmed = "legacy-path-unconfirmed"
)

// legacyDirs gives the manager the two legacy classes as private 0700
// directories, and returns them.
func legacyDirs(t *testing.T, mgr *Manager) (interim, temp string) {
	t.Helper()
	interim = filepath.Join(t.TempDir(), "t")
	temp = filepath.Join(t.TempDir(), "marvel-tokens-x")
	for _, d := range []string{interim, temp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mgr.PreRecordDir, mgr.LegacyTokenDir = interim, temp
	return interim, temp
}

// legacySeat records a running seat with no recorded paths: only the token's
// hash is held, as after a daemon restart.
func legacySeat(t *testing.T, mgr *Manager, busUser string) *api.Session {
	t.Helper()
	sess := seat("plain", "claude")
	sess.State = api.SessionRunning
	sess.PaneID = "%1"
	sess.HeartbeatTokenHash = api.HashHeartbeatToken(testToken)
	sess.HeartbeatToken = ""
	sess.BusUser = busUser
	sess.TokenPath, sess.PassPath = "", ""
	if err := mgr.store.CreateSession(sess); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return sess
}

func writeLegacyFile(t *testing.T, dir, key, ext, value string, mode os.FileMode) string {
	t.Helper()
	p := secretFileIn(dir, key, ext)
	if err := os.WriteFile(p, []byte(value), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAdoptRecordsAPresentLegacyFileOnlyWhenItChecksOut(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dir        func(interim, temp string) string
		mode       os.FileMode
		wantRecord bool
	}{
		{"interim class, private file", func(i, _ string) string { return i }, 0o600, true},
		{"temp class, private file", func(_, tmp string) string { return tmp }, 0o600, true},
		{"interim class, group-readable file", func(i, _ string) string { return i }, 0o644, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := busTokenManager(t)
			interim, temp := legacyDirs(t, mgr)
			sess := legacySeat(t, mgr, "squad")
			key := sess.Key()
			tokenFile := writeLegacyFile(t, tc.dir(interim, temp), key, ".token", testToken, tc.mode)
			passFile := writeLegacyFile(t, tc.dir(interim, temp), key, ".pass", testBusPass, tc.mode)

			mgr.restoreSecretFilesFor(storedOf(t, mgr, key))

			got := storedOf(t, mgr, key)
			if tc.wantRecord {
				if got.TokenPath != tokenFile || got.PassPath != passFile || got.LegacyPath != markLegacy {
					t.Errorf("record = token %q pass %q mark %q, want the legacy files %q, %q and %q", got.TokenPath, got.PassPath, got.LegacyPath, tokenFile, passFile, markLegacy)
				}
				return
			}
			if got.TokenPath != "" || got.PassPath != "" {
				t.Errorf("record names token %q pass %q for files that fail the check, want neither recorded", got.TokenPath, got.PassPath)
			}
		})
	}
}

func TestALegacySeatWithNoMatchingPathIsMarkedUnknown(t *testing.T) {
	mgr := busTokenManager(t)
	mgr.PreRecordDir = filepath.Join(t.TempDir(), "absent-interim")
	mgr.LegacyTokenDir = filepath.Join(t.TempDir(), "absent-temp")
	sess := legacySeat(t, mgr, "squad")

	mgr.RestoreSecretFiles()

	got := storedOf(t, mgr, sess.Key())
	if got.LegacyPath != markUnknown {
		t.Errorf("mark = %q, want %q: no legacy class has a directory that checks out", got.LegacyPath, markUnknown)
	}
	if got.TokenPath != "" || got.PassPath != "" {
		t.Errorf("record names token %q pass %q, want no path recorded for an unknown seat", got.TokenPath, got.PassPath)
	}
}

func TestALegacyPathIsRecordedWhenTheFileIsGoneButTheLegacyDirChecksOut(t *testing.T) {
	mgr := busTokenManager(t)
	interim, _ := legacyDirs(t, mgr)
	sess := legacySeat(t, mgr, "squad")
	key := sess.Key()

	mgr.RestoreSecretFiles()

	got := storedOf(t, mgr, key)
	if got.TokenPath != secretFileIn(interim, key, ".token") || got.PassPath != secretFileIn(interim, key, ".pass") || got.LegacyPath != markLegacy {
		t.Errorf("record = token %q pass %q mark %q, want the derived paths under %s and %q", got.TokenPath, got.PassPath, got.LegacyPath, interim, markLegacy)
	}
}

func TestTheGuardAcceptsTheLegacyDirOnlyForAMarkedRecord(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mark      string
		wantWrite bool
	}{
		{"unmarked record", "", false},
		{"marked record", markLegacy, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := busTokenManager(t)
			interim, _ := legacyDirs(t, mgr)
			sess := legacySeat(t, mgr, "squad")
			key := sess.Key()
			passFile := secretFileIn(interim, key, ".pass")
			updateStored(t, mgr, key, func(s *api.Session) {
				s.TokenPath, s.PassPath = secretFileIn(interim, key, ".token"), passFile
				s.PassFileHash = hashSecret(testBusPass)
				s.LegacyPath = tc.mark
			})

			mgr.RestoreSecretFiles()

			_, err := os.Stat(passFile)
			if wrote := err == nil; wrote != tc.wantWrite {
				t.Errorf("password file written = %v (stat err %v), want %v", wrote, err, tc.wantWrite)
			}
			if !tc.wantWrite {
				if got := storedOf(t, mgr, key); got.SecretRepairFailed != "write-failed" {
					t.Errorf("repair condition = %q, want write-failed: the guard refused a legacy path for an unmarked record", got.SecretRepairFailed)
				}
			}
		})
	}
}

func TestALegacyPassFileIsRestoredInPlaceForTheLaunchedUser(t *testing.T) {
	mgr := busTokenManager(t)
	interim, _ := legacyDirs(t, mgr)
	sess := legacySeat(t, mgr, "squad")
	key := sess.Key()
	passFile := writeLegacyFile(t, interim, key, ".pass", testBusPass, 0o600)
	writeLegacyFile(t, interim, key, ".token", testToken, 0o600)
	mgr.RestoreSecretFiles() // adopt: records both
	purge(t, passFile)

	mgr.RestoreSecretFiles()

	assertPrivateFile(t, passFile, testBusPass)
	got := storedOf(t, mgr, key)
	if got.PassPath != passFile || got.LegacyPath != markLegacy {
		t.Errorf("record = pass path %q mark %q, want the legacy file %q recorded and %q", got.PassPath, got.LegacyPath, passFile, markLegacy)
	}
	if got.SecretRepairs != 1 || got.SecretRepairCause != "missing" || got.PassFileHash != hashSecret(testBusPass) {
		t.Errorf("repair record = %d repairs, cause %q, hash of the launched user's password %v, want 1, missing and true", got.SecretRepairs, got.SecretRepairCause, got.PassFileHash == hashSecret(testBusPass))
	}
}

func TestALegacySeatWithNoRecordedBusUserGetsNoPasswordRestore(t *testing.T) {
	mgr := busTokenManager(t)
	interim, _ := legacyDirs(t, mgr)
	sess := legacySeat(t, mgr, "")
	key := sess.Key()
	passFile := writeLegacyFile(t, interim, key, ".pass", testBusPass, 0o600)
	writeLegacyFile(t, interim, key, ".token", testToken, 0o600)
	mgr.RestoreSecretFiles()
	purge(t, passFile)

	mgr.RestoreSecretFiles()

	if _, err := os.Stat(passFile); !os.IsNotExist(err) {
		t.Errorf("a password file was written for a seat with no recorded bus user (stat err = %v)", err)
	}
	if got := storedOf(t, mgr, key); got.LegacyPath != markLegacy || got.PassPath != passFile {
		t.Errorf("record = mark %q pass path %q, want %q and %q: a seat with no bus user is still recorded as legacy", got.LegacyPath, got.PassPath, markLegacy, passFile)
	}
}

func TestAnUnconfirmedLegacyRestoreIsMarkedAndStops(t *testing.T) {
	setup := func(t *testing.T) (*Manager, string, string) {
		mgr := busTokenManager(t)
		interim, _ := legacyDirs(t, mgr)
		sess := legacySeat(t, mgr, "squad")
		key := sess.Key()
		passFile := writeLegacyFile(t, interim, key, ".pass", testBusPass, 0o600)
		writeLegacyFile(t, interim, key, ".token", testToken, 0o600)
		mgr.RestoreSecretFiles()
		purge(t, passFile)
		mgr.RestoreSecretFiles() // the restore under test
		assertPrivateFile(t, passFile, testBusPass)
		return mgr, key, passFile
	}

	t.Run("no admitted beat follows", func(t *testing.T) {
		mgr, key, passFile := setup(t)
		for range 5 {
			mgr.RestoreSecretFiles()
		}
		if got := storedOf(t, mgr, key); got.LegacyPath != markUnconfirmed {
			t.Errorf("mark after five passes with no beat = %q, want %q", got.LegacyPath, markUnconfirmed)
		}
		purge(t, passFile)
		mgr.RestoreSecretFiles()
		if _, err := os.Stat(passFile); !os.IsNotExist(err) {
			t.Errorf("the daemon wrote the legacy password file again after marking it unconfirmed (stat err = %v)", err)
		}
	})

	t.Run("an admitted beat confirms it", func(t *testing.T) {
		mgr, key, _ := setup(t)
		updateStored(t, mgr, key, func(s *api.Session) { s.LastHeartbeat = time.Now().UTC().Add(time.Second) })
		for range 5 {
			mgr.RestoreSecretFiles()
		}
		if got := storedOf(t, mgr, key); got.LegacyPath != markLegacy {
			t.Errorf("mark after a beat followed the restore = %q, want %q", got.LegacyPath, markLegacy)
		}
	})
}

func TestALegacyTokenFileIsNeverWrittenInPlace(t *testing.T) {
	mgr := busTokenManager(t)
	interim, _ := legacyDirs(t, mgr)
	sess := legacySeat(t, mgr, "squad")
	key := sess.Key()
	tokenFile := writeLegacyFile(t, interim, key, ".token", testToken, 0o600)
	writeLegacyFile(t, interim, key, ".pass", testBusPass, 0o600)
	mgr.RestoreSecretFiles()
	// The daemon holds the plaintext again, which would let it write a token.
	updateStored(t, mgr, key, func(s *api.Session) { s.HeartbeatToken = testToken })
	purge(t, tokenFile)

	mgr.RestoreSecretFiles()

	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Errorf("the token file of a legacy seat was written in place (stat err = %v)", err)
	}
	got := storedOf(t, mgr, key)
	if got.SecretRepairFailed != "" {
		t.Errorf("repair condition = %q, want none: a legacy seat reads legacy-path, not token-not-held", got.SecretRepairFailed)
	}
}

// The condition is logged when it changes, not on every pass (the comment on
// setRepairFailed). A standing token-not-held logged each 2 s pass until now.
func TestAStandingRepairConditionIsLoggedOnceNotOnEveryPass(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	mgr := busTokenManager(t)
	_, tokenPath, _ := liveSeat(t, mgr, false) // only the token's hash is held
	purge(t, tokenPath)

	for range 4 {
		mgr.RestoreSecretFiles()
	}

	if n := strings.Count(buf.String(), "secret file repair condition token-not-held"); n != 1 {
		t.Errorf("the standing token-not-held condition was logged %d times over four passes, want 1", n)
	}
}
