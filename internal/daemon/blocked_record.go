package daemon

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/blocked"
	"github.com/arcavenae/marvel/internal/panestate"
)

// The session-record follower (docs/design/blocked-state.md section 4): it
// reads a standing claude seat's own record, oldest entry first, and finds a
// refusal that nothing has followed. Nothing of it is persisted, so a restarted
// daemon reads the record again from its start and reaches the same answer.

const (
	// recordPassBytes bounds what one pass reads of one seat's record, so a
	// long record does not hold up the other seats. It also bounds one line:
	// a longer one cannot be read.
	recordPassBytes = 8 << 20
	// recordQuiet is how long the newest result must stand before a refusal
	// blocks.
	recordQuiet = 5 * time.Minute
)

type recordCall struct{ tool, message string }

type recordRefusal struct {
	callID, tool, category, message string
	at                              time.Time
}

// recordFollow is what the follower keeps for one seat between passes: its
// place in the file and what the entries so far add up to.
type recordFollow struct {
	// sessionID and created name the seat the place belongs to: a seat made
	// again under one key is another one.
	sessionID string
	created   time.Time
	// cleared says a later call ended a cause that blocked.
	cleared bool
	path    string
	file    os.FileInfo
	// offset is the end of the last whole line read.
	offset int64
	// size and mtime are the file's at the last read; caughtUp says that read
	// reached its end.
	size     int64
	mtime    time.Time
	caughtUp bool
	// tooLong is set by a line no pass can hold.
	tooLong bool

	// open holds each call with no result yet.
	open   map[string]recordCall
	newest time.Time
	// standing is the newest refusal that no call has followed; cause is the
	// one that blocks.
	standing, cause *recordRefusal
	// refusals are the newest refused calls read, whether or not they block.
	refusals []api.RefusedCall
}

// record is the follower's reading of one seat for this pass. A record that
// cannot be read is not a fed source, and changes nothing in the cause unless a
// later call was already read. Nor is it fed while a refusal stands that does
// not block yet. A seat that is not followed has no cause from its record.
func (w *watchdog) record(now time.Time, s api.Session) blocked.Reading {
	key := s.Key()
	fed := false
	out := blocked.Reading{Source: api.BlockedFromSessionRecord, Fed: &fed}
	if s.State != api.SessionRunning || s.PaneID == "" {
		delete(w.rec, key)
		out.Op, out.Refusals = blocked.Clear, &[]api.RefusedCall{}
		return out
	}
	if follow, known := w.follows(s); !follow {
		delete(w.rec, key)
		if known {
			out.Op, out.Refusals = blocked.Clear, &[]api.RefusedCall{}
		}
		return out
	}
	f := w.rec[key]
	if f != nil && (f.sessionID != s.HarnessSessionID || !f.created.Equal(s.CreatedAt)) {
		delete(w.rec, key)
		f = nil
	}
	var info os.FileInfo
	if f != nil {
		info, _ = os.Lstat(f.path)
	}
	if info == nil {
		path, why := findTranscript(s, s.HarnessSessionID)
		if why != "" {
			return out
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return out
		}
		info = fi
		if f == nil || f.path != path {
			f = newRecordFollow(s, path, info)
			w.rec[key] = f
		}
	}
	if !info.Mode().IsRegular() {
		return out
	}
	// A new or shorter file is read from its start, and the follower keeps
	// nothing it read from the old one.
	if !os.SameFile(f.file, info) || info.Size() < f.size {
		*f = *newRecordFollow(s, f.path, info)
	}
	// unread is the answer when the file cannot be read on: a later call that
	// was read still ends the cause it followed.
	unread := func() blocked.Reading {
		if f.cleared {
			out.Op = blocked.Clear
		}
		return out
	}
	if f.tooLong {
		return unread()
	}
	if !f.caughtUp || info.Size() != f.size || !info.ModTime().Equal(f.mtime) {
		if !w.readRecord(f, info, s.CreatedAt) {
			return unread()
		}
	}
	if f.caughtUp {
		// The whole list, so that a record read again adds no double.
		list := slices.Clone(f.refusals)
		out.Refusals = &list
		if f.standing != nil && len(f.open) == 0 && now.Sub(f.newest) >= recordQuiet {
			f.cause, f.cleared = f.standing, false
		}
		fed = f.standing == nil || f.cause != nil
	}
	if f.cause == nil {
		// A record not read to its end yet says nothing about the cause that
		// stands.
		if f.caughtUp || f.cleared {
			out.Op = blocked.Clear
		}
		return out
	}
	out.Op, out.Cause = blocked.Set, api.BlockedCause{
		Kind: api.BlockedRefusal, Source: api.BlockedFromSessionRecord,
		Reason: f.cause.category, Tool: f.cause.tool,
		CallID: panestate.PlainName(f.cause.callID), Since: f.cause.at,
	}
	return out
}

func newRecordFollow(s api.Session, path string, info os.FileInfo) *recordFollow {
	return &recordFollow{
		sessionID: s.HarnessSessionID, created: s.CreatedAt,
		path: path, file: info, open: map[string]recordCall{},
	}
}

// follows reports whether a seat's record is read at all: a standing claude
// seat with an assigned session id, outside a client workspace. A one-off run
// is read from its stream. known is false when the workspace could not be read,
// so that this pass cannot tell.
func (w *watchdog) follows(s api.Session) (follow, known bool) {
	if s.Runtime.Mode == api.RuntimeModeHeadless || w.reg.Resolve(s.Runtime.Name).Name() != "claude" {
		return false, true
	}
	id := s.HarnessSessionID
	if id == "" || strings.ContainsAny(id, "/\\\x00") {
		return false, true
	}
	if w.client == nil {
		return false, false
	}
	c, err := w.client(s.Workspace)
	if err != nil {
		return false, false
	}
	return !c, true
}

// readRecord reads on from the follower's place, at most recordPassBytes, and
// applies each whole line. Entries from before the session was created are
// another session's. It reports false when the file cannot be read or holds a
// line too long to read.
func (w *watchdog) readRecord(f *recordFollow, info os.FileInfo, created time.Time) bool {
	var rest []byte
	start, read := f.offset, 0
	for read < recordPassBytes {
		data, err := w.recordRead(f.path, f.offset+int64(len(rest)))
		if err != nil {
			f.caughtUp = false
			return false
		}
		read += len(data)
		rest = append(rest, data...)
		if end := bytes.LastIndexByte(rest, '\n') + 1; end > 0 {
			for _, line := range bytes.Split(rest[:end], []byte{'\n'}) {
				f.apply(line, created)
			}
			f.offset += int64(end)
			rest = rest[end:]
		}
		if len(data) < transcriptTailCap {
			break
		}
	}
	f.size, f.mtime = info.Size(), info.ModTime()
	// A last line with no newline is still being written: it may be a refusal
	// or a later call.
	f.caughtUp = len(rest) == 0 && f.offset >= info.Size()
	if f.offset == start && !f.caughtUp && read >= recordPassBytes {
		f.tooLong = true
		return false
	}
	return true
}

func sameMessage(r *recordRefusal, message string) bool {
	return message != "" && r.message == message
}

// apply adds one line. Record order decides: a call clears the refusal before
// it, whatever the two entries' times say. A call of the refused call's own
// message is not a later one: the record can hold it after the result.
func (f *recordFollow) apply(line []byte, created time.Time) {
	e, ok := panestate.ReadRecordLine(line)
	if !ok || e.At.Before(created) {
		return
	}
	for _, c := range e.Calls {
		f.open[c.ID] = recordCall{tool: c.Tool, message: e.Message}
		if f.standing != nil && !sameMessage(f.standing, e.Message) {
			f.standing = nil
		}
		if f.cause != nil && !sameMessage(f.cause, e.Message) {
			f.cause, f.cleared = nil, true
		}
	}
	for _, r := range e.Results {
		call := f.open[r.CallID]
		delete(f.open, r.CallID)
		if e.At.After(f.newest) {
			f.newest = e.At
		}
		if r.Refused {
			f.standing = &recordRefusal{callID: r.CallID, tool: call.tool, message: call.message, category: r.Category, at: e.At}
			f.refusals = blocked.Newest(append(f.refusals, api.RefusedCall{
				At: e.At, Source: api.BlockedFromSessionRecord, Tool: call.tool,
				CallID: panestate.PlainName(r.CallID), Reason: r.Category,
			}))
		}
	}
}
