package session

import (
	"log"
	"os"
	"path/filepath"
	"syscall"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// sweepLockName is the lock file the sweep takes in the secrets directory. It
// does not match the 32-hex pattern, so no sweep ever removes it.
const sweepLockName = ".sweep.lock"

// SweepSecretFiles is the start-up sweep of the secrets directory (I-872 S7,
// docs/design/secret-file-lifecycle.md section 5). It runs only while it holds an
// flock on a lock file in the daemon's own secrets directory, which it keeps for
// the manager's life, and removes:
//
//   - files there named by the 32-hex pattern that no record names, and
//   - the recorded legacy files of a seat marked legacy-path whose session has
//     ended, at exactly the key-derived names a legacy directory holds.
//
// It follows no link (a linked secrets directory is not swept, and only regular
// files are removed), touches no other directory, opens no file, and emits one
// event per file. A file named by any record other than an ended legacy seat's
// stays, whatever the state of that seat. A directory it cannot lock is left
// alone and a line says so. It returns how many files it removed. The daemon
// calls it once, before it adopts panes or spawns, so no launch is writing a file
// whose record is not yet in the store; each removal is re-checked against the
// store just before it is made.
func (m *Manager) SweepSecretFiles() int {
	dir := m.secretsDir()
	if dir == "" || m.TokenDir == "" {
		return 0
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm() != 0o700 || !ownedByMe(fi) {
		log.Printf("secret sweep: %s is not a private directory of this user; not swept", dir)
		return 0
	}
	if !m.takeSweepLock(dir) {
		return 0
	}
	n := 0
	n += m.sweepUnrecorded(dir)
	n += m.sweepEndedLegacy()
	return n
}

// takeSweepLock holds the sweep lock for the manager's life. It reports whether
// this manager holds it.
func (m *Manager) takeSweepLock(dir string) bool {
	m.sweepMu.Lock()
	defer m.sweepMu.Unlock()
	if m.sweepLock != nil {
		return true
	}
	path := filepath.Join(dir, sweepLockName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		log.Printf("secret sweep: open the lock file in %s: %v; not swept", dir, err)
		return false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		log.Printf("secret sweep: the lock in %s is held by another process; not swept", dir)
		return false
	}
	m.sweepLock = f
	return true
}

// releaseSweepLock gives up the sweep lock a manager holds for its life. Tests
// call it; the daemon never does.
func (m *Manager) releaseSweepLock() {
	m.sweepMu.Lock()
	defer m.sweepMu.Unlock()
	if m.sweepLock != nil {
		_ = m.sweepLock.Close()
		m.sweepLock = nil
	}
}

// recordedPaths is the set of token and password paths the store names for any
// record other than an ended legacy seat: those files are kept.
func (m *Manager) recordedPaths() map[string]bool {
	keep := make(map[string]bool)
	for _, s := range m.store.ListSessions() {
		if s.LegacyPath != "" && !s.State.CountsAsAlive() {
			continue
		}
		for _, p := range []string{s.TokenPath, s.PassPath} {
			if p != "" {
				keep[p] = true
			}
		}
	}
	return keep
}

func (m *Manager) sweepUnrecorded(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("secret sweep: read %s: %v", dir, err)
		return 0
	}
	var candidates []string
	for _, e := range entries {
		if !e.Type().IsRegular() || !hexName.MatchString(e.Name()) {
			continue // a link, a directory, the lock file or any other name stays
		}
		candidates = append(candidates, filepath.Join(dir, e.Name()))
	}
	keep := m.recordedPaths() // read again after the listing, just before any removal
	n := 0
	for _, p := range candidates {
		if keep[p] {
			continue
		}
		if err := os.Remove(p); err != nil {
			log.Printf("secret sweep: remove %s: %v", filepath.Base(p), err)
			continue
		}
		n++
		events.Emit(m.Events, events.Event{
			Kind: events.KindSecretFileSwept, Severity: events.SeverityInfo, Actor: m.actorID(),
			Message: "removed secret file " + filepath.Base(p) + ": no record names it",
		})
	}
	return n
}

func (m *Manager) sweepEndedLegacy() int {
	n := 0
	for _, s := range m.store.ListSessions() {
		if s.LegacyPath == "" || s.State.CountsAsAlive() {
			continue
		}
		for _, p := range []string{s.TokenPath, s.PassPath} {
			if p == "" || !m.isLegacyName(&s, p) {
				continue
			}
			if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			if err := os.Remove(p); err != nil {
				log.Printf("secret sweep: remove the legacy file of %s: %v", s.Key(), err)
				continue
			}
			n++
			events.Emit(m.Events, m.repairEvent(s, events.KindSecretFileSwept, events.SeverityInfo,
				"removed the recorded legacy secret file "+filepath.Base(p)+" of an ended seat"))
		}
	}
	return n
}

// isLegacyName reports whether path is exactly a key-derived legacy name of the
// seat, in one of the manager's legacy directories.
func (m *Manager) isLegacyName(s *api.Session, path string) bool {
	for _, d := range m.legacyDirs() {
		for _, ext := range []string{".token", ".pass"} {
			if path == secretFileIn(d, s.Key(), ext) {
				return true
			}
		}
	}
	return false
}
