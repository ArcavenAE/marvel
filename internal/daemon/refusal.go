package daemon

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// The causes a no-token refusal can name for a seat that launched by file. They
// come from one lstat of the recorded token path, and never from opening it
// (docs/design/secret-file-lifecycle.md, R1).
const (
	causeTokenFileMissing  = "token-file-missing"
	causeTokenDirMissing   = "token-dir-missing"
	causeTokenFileReplaced = "token-file-replaced"
	causeTokenFilePresent  = "token-file-present"
)

// classifyNoToken names why a seat that launched by file presented no token,
// from the record and an lstat of its recorded token path. "" means the record
// names no token file (it predates S1), so there is nothing to classify and the
// generic no-token refusal stands. The file is never opened or hashed.
func classifyNoToken(sess api.Session) string {
	if sess.TokenPath == "" {
		return ""
	}
	fi, err := os.Lstat(sess.TokenPath)
	switch {
	case err == nil:
		// A zero fingerprint means the record has none to compare, so a file
		// that is there reads as present.
		if fp, ok := api.FingerprintOf(fi); ok && !sess.TokenFileStat.IsZero() && fp != sess.TokenFileStat {
			return causeTokenFileReplaced
		}
		return causeTokenFilePresent
	case errors.Is(err, os.ErrNotExist):
		if _, derr := os.Lstat(filepath.Dir(sess.TokenPath)); errors.Is(derr, os.ErrNotExist) {
			return causeTokenDirMissing
		}
		return causeTokenFileMissing
	default:
		// An error that is not "no such file" (a permission refusal, a path
		// component that is not a directory) says nothing about the file, so it
		// is left unclassified: the generic refusal stands, with no cause and no
		// orphan sighting.
		return ""
	}
}

// refusalDetail is the sentence a classified notice adds: the cause and the
// file it names. A path is a name, never a secret; the token and its hash are
// never put in a message.
func refusalDetail(cause, path string) string {
	return fmt.Sprintf("%s: %s", cause, path)
}

// noteNoTokenRefusal records a no-token refusal on the session record and
// returns the cause and the file path to add to the notice. It counts every
// refusal, whether or not its notice is throttled, and it emits the onset event
// the first time, which is not throttled. A token-file-present cause is an
// orphan sighting and a count in the total only, and leaves the seat's record
// alone: the file is as written and the sender still sent none, so the sender
// is likely an orphan and the live seat is fine.
// It returns "" for a record with no recorded token path, which it leaves
// untouched. Nothing here writes, restores or mints a file: that is S3.
func (d *Daemon) noteNoTokenRefusal(sessionKey string, now time.Time) (cause, path string) {
	sess, err := d.store.GetSession(sessionKey)
	if err != nil {
		return "", ""
	}
	cause = classifyNoToken(sess)
	if cause == "" {
		return "", ""
	}
	d.countRefusal(cause)
	if cause == causeTokenFilePresent {
		// The file is as written and the sender presented none: the sender is
		// most likely an orphan from an earlier incarnation while the live seat
		// beats fine, so a record that set and cleared on every alternate beat
		// would flap. It is an orphan sighting and a count in the total, and
		// nothing on the seat's own record (director, 2026-11-29, I-872 S4).
		d.orphans.observe(sessionKey, now)
		return cause, sess.TokenPath
	}
	onset := false
	_ = d.store.UpdateSession(sessionKey, func(live *api.Session) error {
		// The record can have moved since the copy was read; a relaunch under
		// the same key names new files and is not this refusal's.
		if live.TokenPath != sess.TokenPath {
			return api.ErrUnchanged
		}
		if live.RefusedCause == "" {
			onset = true
			live.RefusedSince = now.UTC()
			live.RefusedCount = 0
		}
		live.RefusedCause = cause
		live.RefusedCount++
		return nil
	})
	if onset {
		d.emitRefusalTransition(sess, events.KindHeartbeatRefusalOnset, events.SeverityWarning,
			fmt.Sprintf("no-token refusals began (%s)", refusalDetail(cause, sess.TokenPath)))
	}
	return cause, sess.TokenPath
}

// clearRefusal is called on an accepted beat or report. It clears the refusal
// record and emits the clear event, which is not throttled. A seat with no
// refusal on record costs one store update that changes nothing.
func (d *Daemon) clearRefusal(sessionKey string) {
	var was api.Session
	cleared := false
	err := d.store.UpdateSession(sessionKey, func(live *api.Session) error {
		if live.RefusedCause == "" {
			return api.ErrUnchanged
		}
		was = *live
		cleared = true
		live.RefusedSince, live.RefusedCause, live.RefusedCount = time.Time{}, "", 0
		return nil
	})
	if err != nil || !cleared {
		return
	}
	d.emitRefusalTransition(was, events.KindHeartbeatRefusalClear, events.SeverityInfo,
		fmt.Sprintf("no-token refusals cleared after %d (%s)", was.RefusedCount, was.RefusedCause))
}

func (d *Daemon) emitRefusalTransition(sess api.Session, kind events.Kind, sev events.Severity, msg string) {
	events.Emit(d.events, events.Event{
		Kind:      kind,
		Severity:  sev,
		Workspace: sess.Workspace,
		Team:      sess.Team,
		Role:      sess.Role,
		Session:   sess.Key(),
		Message:   msg,
	})
	log.Printf("heartbeat %s for %s: %s", kind, sess.Key(), msg)
}

func (d *Daemon) countRefusal(cause string) {
	d.refusalMu.Lock()
	defer d.refusalMu.Unlock()
	if d.refusalTotals == nil {
		d.refusalTotals = make(map[string]int)
	}
	d.refusalTotals[cause]++
}

func (d *Daemon) refusalTotalsSnapshot() map[string]int {
	d.refusalMu.Lock()
	defer d.refusalMu.Unlock()
	if len(d.refusalTotals) == 0 {
		return nil
	}
	out := make(map[string]int, len(d.refusalTotals))
	for k, v := range d.refusalTotals {
		out[k] = v
	}
	return out
}

// refusedSeatsByCause counts the live seats whose record carries a refusal now.
func (d *Daemon) refusedSeatsByCause() map[string]int {
	var out map[string]int
	for _, s := range d.store.ListSessions() {
		if s.RefusedCause == "" || !s.State.CountsAsAlive() {
			continue
		}
		if out == nil {
			out = make(map[string]int)
		}
		out[s.RefusedCause]++
	}
	return out
}
