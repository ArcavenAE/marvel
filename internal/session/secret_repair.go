package session

import (
	"fmt"
	"log"
	"os"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// The conditions a restore can leave in HEALTH. A class is a word, never a
// path or a value.
const (
	repairTokenNotHeld = "token-not-held" // the daemon holds only the token's hash
	repairWriteFailed  = "write-failed"   // the directory or the rename refused
)

// passHashEntry is the last password seen for a bus user and its hash.
type passHashEntry struct{ pass, hash string }

// passHashFor is the hash of user's password, derived once per distinct
// password. The derivation is PBKDF2 at 100,000 rounds, so a pass over every
// seat must not redo it: the entry holds the password it was derived from and a
// lookup compares that, so a rotated password misses the cache and is derived
// again. Keyed by user, never by the password.
func (m *Manager) passHashFor(user, pass string) string {
	m.repairMu.Lock()
	if e, ok := m.passHashes[user]; ok && e.pass == pass {
		m.repairMu.Unlock()
		return e.hash
	}
	m.repairMu.Unlock()
	hasher := m.secretHasher
	if hasher == nil {
		hasher = hashSecret
	}
	h := hasher(pass)
	m.repairMu.Lock()
	if m.passHashes == nil {
		m.passHashes = make(map[string]passHashEntry)
	}
	m.passHashes[user] = passHashEntry{pass: pass, hash: h}
	m.repairMu.Unlock()
	return h
}

// SecretRepairTotals is the count of secret files this manager has restored
// since it started, by the cause that needed the repair. Nil when none.
func (m *Manager) SecretRepairTotals() map[string]int {
	m.repairMu.Lock()
	defer m.repairMu.Unlock()
	if len(m.repairTotals) == 0 {
		return nil
	}
	out := make(map[string]int, len(m.repairTotals))
	for k, v := range m.repairTotals {
		out[k] = v
	}
	return out
}

func (m *Manager) countRepair(cause repairCause) {
	m.repairMu.Lock()
	defer m.repairMu.Unlock()
	if m.repairTotals == nil {
		m.repairTotals = make(map[string]int)
	}
	m.repairTotals[string(cause)]++
}

// RestoreSecretFiles is the reconcile pass step for the token and bus password
// files of live sessions. For each seat it compares the record with an lstat of
// each file (needsRepair) and rewrites a file that is missing, replaced,
// truncated or, for the password, no longer the bus user's password. It returns
// how many files it wrote.
//
// The password is the one the bus holds for the recorded BusUser, the user the
// seat launched as. The token is written only while this daemon holds its
// plaintext, which covers the seats it launched; after a restart it holds the
// hash alone, nothing is minted, and the seat shows "token-not-held" in HEALTH.
// A pass skips a launch in flight (state pending) and any session whose writer
// lock is held, and re-reads the record under the lock, so it never writes an
// older incarnation's path. It never opens a file and logs no secret value.
func (m *Manager) RestoreSecretFiles() int {
	n := 0
	for _, sess := range m.store.ListSessions() {
		n += m.restoreSecretFilesFor(sess)
	}
	return n
}

// restoreSecretFilesFor is the pass for one seat, and what an adopt runs for
// each pane it takes over. It returns how many files it wrote.
func (m *Manager) restoreSecretFilesFor(sess api.Session) int {
	if !sess.State.CountsAsAlive() || sess.State == api.SessionPending {
		return 0
	}
	n := 0
	if !m.tryWithSessionLock(sess.Key(), func() { n = m.restoreOne(sess.Key()) }) {
		return 0 // a launch or another write holds the lock; the next pass looks again
	}
	return n
}

// fileKind is the two files of a seat, with the names an event uses for them.
type repairTarget struct {
	file secretFile
	name string
}

var repairTargets = []repairTarget{{tokenFile, "token"}, {passFile, "password"}}

func (m *Manager) restoreOne(key string) int {
	m.markLegacy(key)
	rec, err := m.store.GetSession(key)
	if err != nil {
		return 0
	}
	// The password lookup can take as long as the bus needs; the record is read
	// again after it, and a seat whose paths moved meanwhile is left to the
	// next pass.
	var pass string
	var haveUser, havePass bool
	if lookup, ok := m.Bus.(BusPasswordLookup); ok && rec.BusUser != "" {
		haveUser = true
		pass, havePass = lookup.PasswordFor(rec.BusUser)
	}
	if again, err := m.store.GetSession(key); err != nil || !samePaths(&again, &rec) || !again.State.CountsAsAlive() {
		return 0
	}
	passHash := ""
	if havePass {
		passHash = m.passHashFor(rec.BusUser, pass)
	}

	written, failed, detail := 0, "", ""
	// A seat marked legacy-path-unknown or unconfirmed gets no write. The token
	// of any marked seat is never written in place: its remedy is a re-cast.
	if rec.LegacyPath == legacyUnknown || rec.LegacyPath == legacyUnconfirmed {
		m.setRepairFailed(key, &rec, "", "", false)
		return 0
	}
	for _, tgt := range repairTargets {
		if rec.LegacyPath != "" && tgt.file == tokenFile {
			continue
		}
		if rec.LegacyPath != "" && tgt.file == passFile && rec.PassPath == "" {
			continue // a path the record does not name is never written (the review of #1660)
		}
		// After a revoke the daemon holds nothing to write, and that is the
		// intended state, not a fault to report.
		if tgt.file == tokenFile && rec.HeartbeatToken == "" && len(rec.HeartbeatRevoked) > 0 {
			continue
		}
		path, _ := m.pathOf(&rec, tgt.file)
		if path == "" || (tgt.file == tokenFile && !m.byFile(&rec)) || (tgt.file == passFile && !haveUser) {
			continue
		}
		cur, examined := lstatFingerprint(path)
		if !examined {
			continue // a file that cannot be examined is not overwritten
		}
		cause := needsRepair(rec, tgt.file, cur, passHash)
		if cause == "" {
			m.closeOnset(path)
			continue
		}
		if tgt.file == passFile && !havePass {
			continue // the bus cannot say the password: nothing to write
		}
		if tgt.file == tokenFile && rec.HeartbeatToken == "" {
			failed = repairTokenNotHeld
			m.noteOnset(rec, tgt.name, path, cause)
			continue
		}
		m.noteOnset(rec, tgt.name, path, cause)
		var err error
		if tgt.file == passFile {
			err = m.restorePassFile(&rec, pass)
		} else {
			err = m.restoreTokenFile(&rec, rec.HeartbeatToken)
		}
		if err != nil {
			failed, detail = repairWriteFailed, fmt.Sprintf("%s file: %v", tgt.name, err)
			continue
		}
		written++
		m.commitRepair(&rec, tgt.file, cause)
		m.countRepair(cause)
		events.Emit(m.Events, m.repairEvent(rec, events.KindSecretFileRestored, events.SeverityInfo,
			fmt.Sprintf("restored the %s file (%s)", tgt.name, cause)))
		m.emitClear(rec, tgt.name, path)
		log.Printf("session %s: restored its %s file (%s)", key, tgt.name, cause)
	}
	m.setRepairFailed(key, &rec, failed, detail, written > 0)
	if rec.LegacyPath == legacyMarked {
		m.legacyAfterPass(key, written > 0)
	}
	return written
}

// pathOf is the recorded or key-derived path of one of the seat's files.
func (m *Manager) pathOf(sess *api.Session, f secretFile) (string, bool) {
	if f == tokenFile {
		return m.tokenPathOf(sess)
	}
	return m.passPathOf(sess)
}

// lstatFingerprint is the lstat fingerprint of the file at path, nil when
// nothing is there, and examined false when lstat failed for another reason.
func lstatFingerprint(path string) (cur *api.FileStat, examined bool) {
	fi, err := os.Lstat(path)
	switch {
	case err == nil:
		fp, _ := api.FingerprintOf(fi)
		return &fp, true
	case os.IsNotExist(err):
		return nil, true
	default:
		return nil, false
	}
}

// writeRestored writes one file under the writer lock the pass already holds
// and returns the path it wrote. It does not hash: the token and the password
// reach their own hash only through restoreTokenFile and restorePassFile, so
// the two values never share a variable.
func (m *Manager) writeRestored(rec *api.Session, f secretFile, value string) (string, error) {
	path, recorded := m.pathOf(rec, f)
	if recorded {
		if err := m.guardPath(rec, path); err != nil {
			return "", err
		}
		recorded = false // guarded above, for this record
	}
	out, err := m.writeSecretFile(path, recorded, value)
	if err != nil {
		return "", err
	}
	if out == "" {
		return "", fmt.Errorf("nothing written")
	}
	return out, nil
}

// restoreTokenFile rewrites the token file and leaves the written hash and
// fingerprint on rec.
func (m *Manager) restoreTokenFile(rec *api.Session, token string) error {
	out, err := m.writeRestored(rec, tokenFile, token)
	if err != nil {
		return err
	}
	rec.TokenFileHash, rec.TokenFileStat = api.HashHeartbeatToken(token), fingerprintOfFile(out)
	return nil
}

// restorePassFile rewrites the bus password file and leaves the written hash
// and fingerprint on rec.
func (m *Manager) restorePassFile(rec *api.Session, pass string) error {
	out, err := m.writeRestored(rec, passFile, pass)
	if err != nil {
		return err
	}
	rec.PassFileHash, rec.PassFileStat = m.passHashFor(rec.BusUser, pass), fingerprintOfFile(out)
	return nil
}

// commitRepair stores the written hash and fingerprint of a restored file and
// counts the repair on the record, when the live record still names the same
// two files. It leaves the seat's repair condition alone; setRepairFailed
// clears or sets it after the loop.
func (m *Manager) commitRepair(rec *api.Session, f secretFile, cause repairCause) {
	err := m.store.UpdateSession(rec.Key(), func(live *api.Session) error {
		if !samePaths(live, rec) {
			return api.ErrUnchanged
		}
		if f == tokenFile {
			live.TokenFileHash, live.TokenFileStat = rec.TokenFileHash, rec.TokenFileStat
		} else {
			live.PassFileHash, live.PassFileStat = rec.PassFileHash, rec.PassFileStat
		}
		live.SecretRepairs++
		live.SecretRepairLast = time.Now().UTC()
		live.SecretRepairCause = string(cause)
		return nil
	})
	if err != nil {
		log.Printf("session %s: record the restored secret file: %v", rec.Key(), err)
	}
}

// setRepairFailed sets or clears the seat's repair condition. It logs when the
// condition changes, not on every pass, and emits a clear when the condition
// goes with no restore to say so.
func (m *Manager) setRepairFailed(key string, rec *api.Session, class, detail string, wrote bool) {
	var before string
	changed := false
	err := m.store.UpdateSession(key, func(live *api.Session) error {
		if !samePaths(live, rec) || live.SecretRepairFailed == class {
			return api.ErrUnchanged
		}
		before = live.SecretRepairFailed
		live.SecretRepairFailed = class
		changed = true
		return nil
	})
	if err != nil || !changed {
		return
	}
	switch {
	case class == "" && !wrote:
		// A restore that wrote a file already emitted its own clear.
		events.Emit(m.Events, m.repairEvent(*rec, events.KindSecretFileClear, events.SeverityInfo,
			fmt.Sprintf("secret file repair condition cleared (%s)", before)))
	case class != "":
		log.Printf("session %s: secret file repair condition %s %s", key, class, detail)
	}
}

// noteOnset emits secret.file.missing the first time a file needs repair. A
// standing condition suppresses it only for the file it covers: token-not-held
// is about the token file, and an onset already emitted for this seat and file
// and not yet cleared stands for the write-failed case, whose record does not
// name its file. The open onset is keyed by the file's recorded path, so a
// relaunch under the same session name, which gets new paths, starts its own.
func (m *Manager) noteOnset(rec api.Session, name, path string, cause repairCause) {
	if rec.SecretRepairFailed == repairTokenNotHeld && name == "token" {
		return
	}
	k := path
	m.repairMu.Lock()
	open := m.onsetOpen[k]
	if !open {
		if m.onsetOpen == nil {
			m.onsetOpen = make(map[string]bool)
		}
		m.onsetOpen[k] = true
	}
	m.repairMu.Unlock()
	if open {
		return
	}
	events.Emit(m.Events, m.repairEvent(rec, events.KindSecretFileMissing, events.SeverityWarning,
		fmt.Sprintf("the %s file needs repair (%s)", name, cause)))
}

// closeOnset forgets the open onset of the file at path, once it matches its
// record.
func (m *Manager) closeOnset(path string) {
	m.repairMu.Lock()
	delete(m.onsetOpen, path)
	m.repairMu.Unlock()
}

// emitClear is the clear of a repair that was written: the hash and
// fingerprint are committed again.
func (m *Manager) emitClear(rec api.Session, name, path string) {
	m.closeOnset(path)
	events.Emit(m.Events, m.repairEvent(rec, events.KindSecretFileClear, events.SeverityInfo,
		fmt.Sprintf("the %s file matches its record again", name)))
}

func (m *Manager) repairEvent(sess api.Session, kind events.Kind, sev events.Severity, msg string) events.Event {
	return events.Event{
		Kind: kind, Severity: sev, Workspace: sess.Workspace, Team: sess.Team,
		Role: sess.Role, Session: sess.Key(), Message: msg,
	}
}
