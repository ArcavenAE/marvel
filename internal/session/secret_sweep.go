package session

import (
	"log"
	"os"
	"path/filepath"
	"syscall"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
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
// whose record is not yet in the store; the record set is read again after the
// listing.
func (m *Manager) SweepSecretFiles() int {
	if m.TokenDir == "" {
		return 0
	}
	// A state file that was deleted or is new is created empty by the store's open,
	// so it is backed by a file and still names no seat: every file would look
	// unowned. The daemon calls this once at start, and until adoption ends only
	// read methods and resume are served, so no record can have been written yet
	// and an empty store means a store that holds nothing (director ruling
	// 01M8QQ7RQM).
	if len(m.store.ListSessions()) == 0 {
		log.Printf("secret sweep: the store holds no session record, so it names no seat files; %s not swept", m.TokenDir)
		return 0
	}
	// The sweep deletes, so it runs only in the layout's own secrets directory. A
	// MARVEL_TOKEN_DIR override that names another directory may hold another
	// daemon's live files, which this store knows nothing of. The two are compared
	// as resolved paths (filepath.EvalSymlinks, then filepath.Abs), so a symlinked
	// or relative override equal to the layout's directory still sweeps.
	layout, err := paths.Default()
	if err != nil {
		log.Printf("secret sweep: no marvel home to compare %s with: %v; not swept", m.TokenDir, err)
		return 0
	}
	// The daemon's own writes refuse a secrets directory that is a link, so the
	// sweep does too. This is the layout's own directory, not the override: an
	// override that is a link to the layout's directory resolves to it and sweeps.
	if fi, err := os.Lstat(layout.SecretsDir()); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		log.Printf("secret sweep: the layout's secrets directory %s is a link; not swept", layout.SecretsDir())
		return 0
	}
	want, werr := resolvedDir(layout.SecretsDir())
	dir, derr := resolvedDir(m.TokenDir)
	if werr != nil || derr != nil || dir != want {
		log.Printf("secret sweep: %s is not the layout's secrets directory %s; not swept (stale files there are the operator's to remove)", m.TokenDir, layout.SecretsDir())
		return 0
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm() != 0o700 || !ownedByMe(fi) {
		log.Printf("secret sweep: %s is not a private directory of this user; not swept", dir)
		return 0
	}
	// A live seat that takes its token by file but records no TokenPath, or carries
	// a legacy mark, may own a
	// file in this directory that no record names: after a downgrade across the
	// recorded-path change and an upgrade, the sweep would read that file as
	// unrecorded and remove it, and the seat's next beat would be refused. The
	// whole sweep waits while any such seat lives (director ruling on aae-orc-n0sjw,
	// marvel#1663).
	// The line counts each legacy mark on its own and, apart from them, the live
	// records with no mark at all, so an operator can tell "held by legacy seats"
	// from "held by a record that lost its path". First start after S6: the mark is
	// set by the restore pass, which runs after this sweep, so a seat cast before
	// the recorded-path change counts as "other" once and under its mark from the
	// next start.
	if c := m.aliveWithoutTokenPath(); c.total() > 0 {
		log.Printf("secret sweep: not swept; held by live by-file seats with no recorded token path (other %d) or carrying a legacy mark (legacy-path %d, legacy-path-unknown %d, legacy-path-unconfirmed %d)",
			c.other, c.legacy, c.unknown, c.unconfirmed)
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

// holdCounts is how many of the seats that hold the sweep carry each legacy
// mark. "other" is the seats with no mark, which hold because they have no
// recorded token path.
type holdCounts struct{ legacy, unknown, unconfirmed, other int }

func (c holdCounts) total() int { return c.legacy + c.unknown + c.unconfirmed + c.other }

// aliveWithoutTokenPath counts the sessions whose state counts as alive, that
// take the heartbeat token by file, and that either name no TokenPath or carry a
// legacy mark, whatever their TokenPath, by the mark each carries. The mark
// counts because adopt records the key-derived paths when it marks a seat, so on
// the next start the record names a path while the pane still holds its own file
// that no record names. A marked seat stops holding when it ends or is re-cast,
// whichever comes first. Any non-empty
// mark counts on the legacy side; a mark this build does not know is counted
// with legacy-path-unknown.
func (m *Manager) aliveWithoutTokenPath() holdCounts {
	var c holdCounts
	for _, s := range m.store.ListSessions() {
		rec := s
		if !rec.State.CountsAsAlive() || (rec.TokenPath != "" && rec.LegacyPath == "") || !m.byFile(&rec) {
			continue
		}
		switch rec.LegacyPath {
		case "":
			c.other++
		case legacyMarked:
			c.legacy++
		case legacyUnconfirmed:
			c.unconfirmed++
		default:
			c.unknown++
		}
	}
	return c
}

// resolvedDir is dir with its links resolved and made absolute.
func resolvedDir(dir string) (string, error) {
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(r)
}

// resolvedPath is a recorded file path with its directory resolved the same way,
// so a record that spells the directory through a link names the same file.
func resolvedPath(p string) string {
	if d, err := resolvedDir(filepath.Dir(p)); err == nil {
		return filepath.Join(d, filepath.Base(p))
	}
	return p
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
				keep[resolvedPath(p)] = true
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
