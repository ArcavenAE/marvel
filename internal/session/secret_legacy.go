package session

import (
	"fmt"
	"log"
	"os"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The marks a seat cast before the recorded-path change carries (I-872 S6,
// docs/design/secret-file-lifecycle.md section 9). A record with no TokenPath
// and no PassPath holds its files at key-derived names in one of two legacy
// directories: the temp-directory one before #1628 (LegacyTokenDir) and the one
// #1628 wrote (PreRecordDir).
const (
	legacyMarked      = "legacy-path"             // paths recorded; password restored in place
	legacyUnknown     = "legacy-path-unknown"     // no legacy class matches; nothing is written
	legacyUnconfirmed = "legacy-path-unconfirmed" // a restore saw no admitted beat; writing stopped
)

// legacyConfirmWindow is how long after an in-place password restore the seat
// has to show an admitted beat before it is marked unconfirmed, unless the
// manager sets LegacyConfirmWindow. A role whose health check timeout is longer
// gets that timeout instead. The design says "a few passes"; a pass is
// about 2 s and a seat beats about every 30 s, so a window counted in passes
// would mark a healthy idle seat. The default is twice the heartbeat window.
const legacyConfirmWindow = time.Minute

// legacyDirs are the legacy classes in the order they are tried.
func (m *Manager) legacyDirs() []string {
	var dirs []string
	for _, d := range []string{m.PreRecordDir, m.LegacyTokenDir} {
		if d == "" {
			continue
		}
		dup := false
		for _, have := range dirs {
			dup = dup || have == d
		}
		if !dup {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// legacyDirChecksOut reports whether dir is the layout's own private directory:
// a real directory, not a link, mode 0700, owned by this user.
func legacyDirChecksOut(dir string) bool {
	fi, err := os.Lstat(dir)
	return err == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 && fi.Mode().Perm() == 0o700 && ownedByMe(fi)
}

// legacyFileState is "absent", "ok" (a regular 0600 file of this user) or "bad".
func legacyFileState(path string) string {
	fi, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return "absent"
	case err != nil:
		return "bad"
	case fi.Mode().IsRegular() && fi.Mode().Perm() == 0o600 && ownedByMe(fi):
		return "ok"
	}
	return "bad"
}

// markLegacy is the first-adopt step for a running record with no recorded
// path. It derives each legacy class's paths for the seat and, when a present
// file checks out (or, with no file present, the class's directory does),
// records the paths and marks the seat legacy-path. A present file that fails
// the check is never recorded: the seat is marked and nothing is written. A seat
// no class matches is marked legacy-path-unknown. It opens no file and writes
// none. It reports whether the record changed.
func (m *Manager) markLegacy(key string) bool {
	if m.TokenDir == "" {
		return false // no secrets directory: nothing was ever recorded or moved
	}
	var tokenPath, passPath, mark string
	rec, err := m.store.GetSession(key)
	if err != nil || rec.TokenPath != "" || rec.PassPath != "" || rec.LegacyPath != "" {
		return false
	}
	dirs := m.legacyDirs()
	if len(dirs) == 0 {
		return false // no legacy class is configured, so none can match
	}
	bad := false
	var present, empty string
	for _, d := range dirs {
		states := []string{legacyFileState(secretFileIn(d, key, ".token")), legacyFileState(secretFileIn(d, key, ".pass"))}
		for _, st := range states {
			switch st {
			case "bad":
				bad = true
			case "ok":
				if present == "" {
					present = d
				}
			}
		}
		if empty == "" && legacyDirChecksOut(d) {
			empty = d
		}
	}
	switch {
	case bad:
		mark = legacyMarked
	case present != "" && legacyDirChecksOut(present):
		mark, tokenPath, passPath = legacyMarked, secretFileIn(present, key, ".token"), secretFileIn(present, key, ".pass")
	case empty != "":
		mark, tokenPath, passPath = legacyMarked, secretFileIn(empty, key, ".token"), secretFileIn(empty, key, ".pass")
	default:
		mark = legacyUnknown
	}
	changed := false
	err = m.store.UpdateSession(key, func(live *api.Session) error {
		if live.TokenPath != "" || live.PassPath != "" || live.LegacyPath != "" {
			return api.ErrUnchanged
		}
		live.TokenPath, live.PassPath, live.LegacyPath = tokenPath, passPath, mark
		changed = true
		return nil
	})
	if err != nil {
		log.Printf("session %s: mark the legacy secret paths: %v", key, err)
		return false
	}
	if changed {
		log.Printf("session %s: seat cast before recorded secret paths, marked %s", key, mark)
	}
	return changed
}

// legacyWritable reports whether the daemon may write the seat's password file
// in place: it is marked legacy-path and the restore is not unconfirmed.
func legacyWritable(rec *api.Session) bool { return rec.LegacyPath == legacyMarked }

// guardPath is checkSecretPath for one record: a marked legacy-path record may
// also write the key-derived names of its own key in a legacy directory, and no
// other record may.
func (m *Manager) guardPath(rec *api.Session, path string) error {
	if legacyWritable(rec) {
		for _, d := range m.legacyDirs() {
			for _, ext := range []string{".token", ".pass"} {
				if path != secretFileIn(d, rec.Key(), ext) {
					continue
				}
				switch {
				case !legacyDirChecksOut(d):
					return fmt.Errorf("legacy secret directory %s is not a private directory of this user", d)
				}
				if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
					return fmt.Errorf("secret path %q is not a regular file (a link, for one)", path)
				}
				return nil
			}
		}
	}
	return m.checkSecretPath(path)
}

// legacyAfterPass settles a marked seat after a pass. A restore this pass starts
// the confirmation clock; on later passes an admitted beat after the restore
// confirms it, and a window with none marks the seat unconfirmed and stops the
// writes.
func (m *Manager) legacyAfterPass(key string, restored bool) {
	now := m.now()
	window := m.LegacyConfirmWindow
	if window <= 0 {
		window = legacyConfirmWindow
	}
	hc := m.roleCheck(key)
	busRole := hc != nil && hc.Type == api.HealthCheckBus
	if hc != nil && hc.Timeout > window {
		window = hc.Timeout // never shorter than the role's own heartbeat timeout
	}
	err := m.store.UpdateSession(key, func(live *api.Session) error {
		if live.LegacyPath != legacyMarked {
			return api.ErrUnchanged
		}
		switch {
		case restored:
			live.LegacyRestoredAt, live.LegacyConfirmedBy = now, ""
		case live.LegacyRestoredAt.IsZero():
			return api.ErrUnchanged
		case busRole && live.LastBusBeat.After(live.LegacyRestoredAt):
			live.LegacyRestoredAt, live.LegacyConfirmedBy = time.Time{}, "bus-beat"
		case !busRole && live.LastHeartbeat.After(live.LegacyRestoredAt):
			live.LegacyRestoredAt, live.LegacyConfirmedBy = time.Time{}, "heartbeat"
		case now.Sub(live.LegacyRestoredAt) >= window:
			live.LegacyPath = legacyUnconfirmed
			live.LegacyRestoredAt = time.Time{}
			log.Printf("session %s: no admitted beat within %s of the in-place password restore; marked %s and writing stops", key, window, legacyUnconfirmed)
		default:
			return api.ErrUnchanged
		}
		return nil
	})
	if err != nil {
		log.Printf("session %s: settle the legacy restore: %v", key, err)
	}
}

// roleCheck is the health check of the seat's role, nil when none can be read.
// A role on HealthCheckBus is confirmed only by the bus beat, which alone shows
// that the restored bus password works; any other role, and a seat whose role
// cannot be read, is confirmed by an admitted heartbeat (director ruling
// 01M8QHWCXS).
func (m *Manager) roleCheck(key string) *api.HealthCheck {
	rec, err := m.store.GetSession(key)
	if err != nil {
		return nil
	}
	team, err := m.store.GetTeam(rec.Workspace + "/" + rec.Team)
	if err != nil {
		return nil
	}
	for i := range team.Roles {
		if team.Roles[i].Name == rec.Role {
			return team.Roles[i].HealthCheck
		}
	}
	return nil
}
