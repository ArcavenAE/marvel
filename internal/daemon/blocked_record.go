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

type recordRefusal struct {
	callID, tool, category string
	at                     time.Time
}

// recordFollow is what the follower keeps for one seat between passes: its
// place in the file and what the entries so far add up to.
type recordFollow struct {
	path string
	file os.FileInfo
	// offset is the end of the last whole line read.
	offset int64
	// size and mtime are the file's at the last read; caughtUp says that read
	// reached its end.
	size     int64
	mtime    time.Time
	caughtUp bool
	// tooLong is set by a line no pass can hold.
	tooLong bool

	// open holds each call with no result yet, and its tool.
	open   map[string]string
	newest time.Time
	// standing is the newest refusal that no call has followed; cause is the
	// one that blocks.
	standing, cause *recordRefusal
	// refusals are the newest refused calls read, whether or not they block.
	refusals []api.RefusedCall
}

// record is the follower's reading of one seat for this pass. A record that
// cannot be read changes nothing in the cause, and is not a fed source.
func (w *watchdog) record(now time.Time, s api.Session) blocked.Reading {
	key := s.Key()
	fed := false
	out := blocked.Reading{Source: api.BlockedFromSessionRecord, Fed: &fed}
	if s.State != api.SessionRunning || s.PaneID == "" {
		delete(w.rec, key)
		out.Op, out.Refusals = blocked.Clear, &[]api.RefusedCall{}
		return out
	}
	if !w.follows(s) {
		delete(w.rec, key)
		return out
	}
	f := w.rec[key]
	var info os.FileInfo
	if f != nil {
		info, _ = os.Stat(f.path)
	}
	if info == nil {
		path, why := findTranscript(s, s.HarnessSessionID)
		if why != "" {
			return out
		}
		fi, err := os.Stat(path)
		if err != nil {
			return out
		}
		info = fi
		if f == nil || f.path != path {
			f = newRecordFollow(path, info)
			w.rec[key] = f
		}
	}
	// A new or shorter file is read from its start, and the follower keeps
	// nothing it read from the old one.
	if !os.SameFile(f.file, info) || info.Size() < f.size {
		*f = *newRecordFollow(f.path, info)
	}
	if f.tooLong {
		return out
	}
	if !f.caughtUp || info.Size() != f.size || !info.ModTime().Equal(f.mtime) {
		if !w.readRecord(f, info, s.CreatedAt) {
			return out
		}
	}
	if f.caughtUp {
		fed = true
		// The whole list, so that a record read again adds no double.
		list := slices.Clone(f.refusals)
		out.Refusals = &list
		if f.standing != nil && len(f.open) == 0 && now.Sub(f.newest) >= recordQuiet {
			f.cause = f.standing
		}
	}
	if f.cause == nil {
		// A record not read to its end yet says nothing about the cause that
		// stands.
		if f.caughtUp {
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

func newRecordFollow(path string, info os.FileInfo) *recordFollow {
	return &recordFollow{path: path, file: info, open: map[string]string{}}
}

// follows reports whether a seat's record is read at all: a standing claude
// seat with an assigned session id, outside a client workspace. A one-off run
// is read from its stream.
func (w *watchdog) follows(s api.Session) bool {
	if s.Runtime.Mode == api.RuntimeModeHeadless || w.reg.Resolve(s.Runtime.Name).Name() != "claude" {
		return false
	}
	id := s.HarnessSessionID
	if id == "" || strings.ContainsAny(id, "/\\\x00") || w.client == nil {
		return false
	}
	c, err := w.client(s.Workspace)
	return err == nil && !c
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
	f.caughtUp = f.offset+int64(len(rest)) >= info.Size()
	if f.offset == start && !f.caughtUp && read >= recordPassBytes {
		f.tooLong = true
		return false
	}
	return true
}

// apply adds one line. Record order decides: a call clears the refusal before
// it, whatever the two entries' times say.
func (f *recordFollow) apply(line []byte, created time.Time) {
	e, ok := panestate.ReadRecordLine(line)
	if !ok || e.At.Before(created) {
		return
	}
	for _, c := range e.Calls {
		f.open[c.ID] = c.Tool
		f.standing, f.cause = nil, nil
	}
	for _, r := range e.Results {
		tool := f.open[r.CallID]
		delete(f.open, r.CallID)
		if e.At.After(f.newest) {
			f.newest = e.At
		}
		if r.Refused {
			f.standing = &recordRefusal{callID: r.CallID, tool: tool, category: r.Category, at: e.At}
			f.refusals = blocked.Newest(append(f.refusals, api.RefusedCall{
				At: e.At, Source: api.BlockedFromSessionRecord, Tool: tool,
				CallID: panestate.PlainName(r.CallID), Reason: r.Category,
			}))
		}
	}
}
