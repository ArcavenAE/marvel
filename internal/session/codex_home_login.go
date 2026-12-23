package session

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/runtime"
)

// A home that belongs to one seat and one login (spec.PerLogin). marvel uses
// such a home again only if a record names it for this seat and login and it is
// as marvel left it. In any other case it makes a new one, and it leaves the
// old one alone. The order is: make the directory, store the record, make the
// link, launch. See docs/design/codex-account-failover.md section 2.2 step 4.

// homeNameTries bounds the search for a name no directory has.
const homeNameTries = 16

// homeHold says why a seat is not started, and which event reports it.
type homeHold struct {
	why  string
	kind events.Kind
}

func held(format string, args ...any) *homeHold {
	return &homeHold{why: fmt.Sprintf(format, args...), kind: events.KindSessionPlacementRefused}
}

// loginHome returns the home this seat uses for the login in spec.Source, with
// its links made.
func (m *Manager) loginHome(key string, spec runtime.SessionHomeSpec) (string, *homeHold) {
	if spec.Source == "" {
		return "", held("there is no login directory to link into a private %s", spec.EnvVar)
	}
	k := api.CodexHome{Session: key, Login: spec.Source}.Key()
	dir := m.pendingHome(k)
	if dir != "" {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) || m.beingRemoved(dir) {
			dir = ""
		}
	}
	if dir == "" {
		if rec, ok := m.store.CodexHome(key, spec.Source); ok {
			if why := m.recordedLoginHomeRefusal(key, rec, spec); why != "" {
				log.Printf("session %s: recorded %s %s is not used again (%s), making a new one", key, spec.EnvVar, rec, why)
			} else {
				return rec, nil
			}
		}
		made, hold := m.makeHomeDir(key, spec)
		if hold != nil {
			return "", hold
		}
		dir = made
	}
	// A directory made now, or one an earlier pass could not remove: every
	// check runs before the launch.
	if hold := m.fillLoginHome(key, dir, spec); hold != nil {
		m.dropLoginHome(k, dir, spec)
		return "", hold
	}
	m.setPendingHome(k, "")
	if m.homeLinked != nil {
		m.homeLinked()
	}
	return dir, nil
}

// recordedLoginHomeRefusal says why a recorded home is not as marvel left it,
// or "" when it is. A file where a link was is left alone and the home is still
// used.
func (m *Manager) recordedLoginHomeRefusal(key, dir string, spec runtime.SessionHomeSpec) string {
	if m.beingRemoved(dir) {
		return "a sweep is removing it"
	}
	if m.store.CodexHomeScope(key, spec.Source) != spec.Scope {
		return "it was made for another write scope"
	}
	// The socket length decides against a recorded home only when a new one
	// would fit: otherwise every restart would make another.
	socket := spec.Socket
	if !m.newHomeWouldFit(key, socket) {
		socket = ""
	}
	if why := recordedHomeRefusal(dir, socket, m.socketLimit()); why != "" {
		return why
	}
	if !m.skipBaseCheck {
		if why, _ := checkPrivateDir(filepath.Dir(dir), m.mine); why != "" {
			return "its base: " + why
		}
	}
	for _, name := range spec.LinkIn {
		link := filepath.Join(dir, name)
		fi, err := os.Lstat(link)
		switch {
		case err != nil:
			return name + " is missing"
		case fi.Mode().IsRegular():
			continue
		}
		if target, err := os.Readlink(link); err != nil || target != filepath.Join(spec.Source, name) {
			return name + " is not the link marvel made"
		}
	}
	return ""
}

// newHomeWouldFit reports whether the socket would fit under a home made now:
// under the base that would really be used, measured as written and resolved,
// as recordedHomeRefusal measures a recorded one. With no usable base it is
// false, since no new home could be made.
func (m *Manager) newHomeWouldFit(key, socket string) bool {
	base := m.HarnessHomeDir
	if !m.skipBaseCheck {
		use, good, _ := m.verifiedHomeBase(key, base)
		if !good {
			return false
		}
		base = use
	}
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return false
	}
	for _, p := range []string{base, resolved} {
		if len(filepath.Join(p, "000000000000", socket)) >= m.socketLimit() {
			return false
		}
	}
	return true
}

// makeHomeDir makes a new directory with a random name, under a base that
// passes the spawn-time check. The directory is one this call created.
func (m *Manager) makeHomeDir(key string, spec runtime.SessionHomeSpec) (string, *homeHold) {
	unavailable := held("private %s is unavailable and the seat would share the operator's home", spec.EnvVar)
	for attempt := 0; attempt < 2; attempt++ {
		base := m.HarnessHomeDir
		if m.skipBaseCheck {
			if err := os.MkdirAll(base, 0o700); err != nil {
				return "", unavailable
			}
		} else {
			use, good, why := m.verifiedHomeBase(key, base)
			if why != "" {
				return "", held("%s", why)
			}
			if !good {
				return "", unavailable
			}
			if m.baseChecked != nil {
				m.baseChecked(use)
			}
			base = use
		}
		for range homeNameTries {
			dir := filepath.Join(base, m.homeName())
			err := os.Mkdir(dir, 0o700)
			switch {
			case err == nil:
				return dir, nil
			case errors.Is(err, fs.ErrExist):
				continue
			}
			if !errors.Is(err, fs.ErrNotExist) {
				log.Printf("session %s: harness home %s: %v", key, dir, err)
				return "", unavailable
			}
			log.Printf("session %s: harness home base %s vanished after it was checked, selecting again", key, base)
			break
		}
	}
	return "", held("no new harness home could be made: the base vanished twice or every name drawn was taken")
}

// fillLoginHome checks the directory, stores the record and makes the links.
func (m *Manager) fillLoginHome(key, dir string, spec runtime.SessionHomeSpec) *homeHold {
	if why, _ := checkPrivateDir(dir, m.mine); why != "" {
		return held("new %s %s is not usable: %s", spec.EnvVar, dir, why)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return held("new %s %s cannot be read: %v", spec.EnvVar, dir, err)
	}
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil || target != filepath.Join(spec.Source, e.Name()) {
			return held("%s %s holds something marvel did not put there; remove it", spec.EnvVar, dir)
		}
	}
	put := m.homeRecordPut
	if put == nil {
		put = func(session, login, path string) error {
			return m.store.PutCodexHome(api.CodexHome{Session: session, Login: login, Path: path, Scope: spec.Scope})
		}
	}
	if err := put(key, spec.Source, dir); err != nil {
		return held("the record of the seat's %s cannot be stored: %v", spec.EnvVar, err)
	}
	symlink := m.homeSymlink
	if symlink == nil {
		symlink = os.Symlink
	}
	for _, name := range spec.LinkIn {
		link, target := filepath.Join(dir, name), filepath.Join(spec.Source, name)
		if got, err := os.Readlink(link); err == nil && got == target {
			continue
		}
		err := symlink(target, link)
		if err == nil {
			var got string
			if got, err = os.Readlink(link); err == nil && got != target {
				err = errors.New("the link points elsewhere")
			}
		}
		if err != nil {
			// The bare cause only: an os.LinkError's text holds the operator's
			// source path and the private home.
			var le *os.LinkError
			if errors.As(err, &le) {
				err = le.Err
			}
			var pe *os.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return &homeHold{
				why:  fmt.Sprintf("could not link %s into the private %s: %v", name, spec.EnvVar, err),
				kind: events.KindSessionHomeLinkFailed,
			}
		}
	}
	return nil
}

// dropLoginHome undoes a directory nothing ran in: marvel's own links, then the
// directory only if it is empty, never a tree, then the record. A directory
// that cannot be removed is kept for the next pass, so a lasting fault does not
// leave a new one each time.
func (m *Manager) dropLoginHome(k, dir string, spec runtime.SessionHomeSpec) {
	remove := m.homeRemove
	if remove == nil {
		remove = os.Remove
	}
	for _, name := range spec.LinkIn {
		link := filepath.Join(dir, name)
		if target, err := os.Readlink(link); err == nil && target == filepath.Join(spec.Source, name) {
			if err := remove(link); err != nil {
				log.Printf("harness home %s: link not removed: %v", dir, err)
			}
		}
	}
	if err := remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.setPendingHome(k, dir)
		return
	}
	m.setPendingHome(k, "")
	if err := m.store.DeleteCodexHomesAt(dir); err != nil {
		log.Printf("harness home %s: record not removed: %v", dir, err)
	}
}

// pendingHome is the directory an earlier pass of this daemon made for a seat
// and login and could not remove, or "".
func (m *Manager) pendingHome(k string) string {
	m.homeMu.Lock()
	defer m.homeMu.Unlock()
	return m.pendingHomes[k]
}

func (m *Manager) setPendingHome(k, dir string) {
	m.homeMu.Lock()
	defer m.homeMu.Unlock()
	if dir == "" {
		delete(m.pendingHomes, k)
		return
	}
	if m.pendingHomes == nil {
		m.pendingHomes = map[string]string{}
	}
	m.pendingHomes[k] = dir
}

// homeName is a random name in the twelve-digit form every home has.
func (m *Manager) homeName() string {
	if m.newHomeName != nil {
		return m.newHomeName()
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
