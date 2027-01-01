package team

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// The max-age trigger and its handoff (marvel#437, docs/design/shift-trigger-list.md
// D3 to D5). Max age never shifts a seat by itself. It asks the seat for a
// handoff, watches one declared file for a terminal marker, and shifts only
// on the marker. With no marker by the end of the window, or no file to
// watch, it escalates to the team's supervisor and leaves the seat running:
// the written succession contract forbids an automatic shift with no handoff
// and no watcher.

// handoffNotice is what a seat past its max age is sent.
const handoffNotice = "shift: max age reached; write your handoff now"

// The clauses every file-path handoff notice ends with.
const (
	handoffExactPathClause   = "Use this exact path; do not shorten or re-derive it from your seat name."
	handoffMarkerAloneClause = "A file holding only that line is not a handoff: write the handoff above it."
)

// pressureNotice is what a seat near the end of its context window is sent.
// Everything from "write your handoff now" on is byte-identical to the max-age
// notice, so a recognizer keyed on that clause matches both.
const pressureNotice = "shift: context nearly full; write your handoff now"

// toolNotice is the request for a seat that hands off by tool: the lead up to
// its "write your handoff now" clause, then the tool, then the window.
func toolNotice(lead string, window time.Duration) string {
	return fmt.Sprintf("%scall submit_handoff with your handoff; you have %s", strings.TrimSuffix(lead, "write your handoff now"), window)
}

// handoffAsk is what differs between the causes of a handoff request: the
// notice lead, the inject origin, and the event's account of why.
type handoffAsk struct {
	notice string
	origin string
	detail string
	// replace marks a manual ask whose marker starts a per-seat replacement.
	replace bool
	// handoff, marker and over are kept on a failover request: the
	// declaration asked under and the file that was already there.
	handoff, marker string
	over            api.HandoffFile
}

// maxHandoffTail bounds how much of a handoff file marvel reads to find its
// last line.
const maxHandoffTail = 4096

// Stages of the max-age condition (design D4).
const (
	ageStageQuiet = "quiet"
	ageStageHard  = "hard"
)

// firstSessionOverAge returns the first running session of role, at any
// generation, that is past cond.MaxAge and either quiet for cond.QuietFor (the
// quiet stage) or past MaxAge+MaxDefer whatever its activity (the hard stage).
// A role's seats carry the generation of the last shift that covered the role,
// not the team's counter, so a team-generation filter hides them (marvel#451).
// Age runs from CreatedAt, so it survives a daemon restart and starts over on a
// health restart, which creates a new session (D3). Activity is lastWorked:
// the cost and API-time change stamp where there is one, else the context feed
// timestamp the activity advisory reads, else spawn. The quiet stage waits for
// a pause of cond.QuietFor, which defaults to five minutes (marvel#936).
// Only running sessions count, so a finished headless run never ages out (D7).
func (c *Controller) firstSessionOverAge(t *api.Team, role *api.Role, cond api.ShiftCondition, now time.Time) (sess api.Session, age time.Duration, stage string, ok bool) {
	quietFor := cond.QuietFor
	if quietFor <= 0 {
		quietFor = api.DefaultShiftAskPause
	}
	maxDefer := cond.MaxDefer
	if maxDefer <= 0 {
		maxDefer = api.DefaultShiftMaxDefer
	}
	for _, s := range c.store.ListSessionsByTeamRole(t.Workspace, t.Name, role.Name) {
		if s.State != api.SessionRunning || s.CreatedAt.IsZero() || isRetiring(t, s.Key()) || seatBusy(t, s.Key()) {
			continue
		}
		// Age leaves out the time a fleet suspend held the seat still: a design
		// default (fleet-suspend-resume.md, SR-F) that the operator can change.
		age := s.AgeAt(now)
		if age < cond.MaxAge {
			continue
		}
		switch {
		case now.Sub(lastWorked(s)) >= quietFor:
			return s, age, ageStageQuiet, true
		case age >= cond.MaxAge+maxDefer:
			return s, age, ageStageHard, true
		}
	}
	return api.Session{}, 0, "", false
}

// lastWorked is when the seat last did work, for the pause test. Where the seat
// forwards cost and API-time totals it is the last move of either, because the
// statusline beats on an idle seat and ContextAt moves with every beat
// (marvel#936). A seat with no totals stamp keeps its WorkAt, the last reading
// change, and a seat with neither counts from spawn.
func lastWorked(s api.Session) time.Time {
	at := s.CreatedAt
	switch {
	case s.TotalsChangedAt.After(at):
		at = s.TotalsChangedAt
	case s.TotalsChangedAt.IsZero() && api.WorkAt(&s).After(at):
		at = api.WorkAt(&s)
	}
	return at
}

// requestHandoff asks sess for its handoff and records the pending request on
// the team, durably, so a daemon restart inside the window resumes it.
func (c *Controller) requestHandoff(t *api.Team, role *api.Role, cond api.ShiftCondition, sess api.Session, ask handoffAsk, now time.Time) {
	prep := prepareHandoffNotice(ask.notice, role.Shift.Handoff, role.Shift.HandoffMarker, role.Shift.HandoffWindowOrDefault(), role.Shift.HandoffVia == api.ShiftHandoffViaTool, sess)
	text, dirError, dirDev, dirIno, heldDir := prep.text, prep.dirError, prep.dirDev, prep.dirIno, prep.heldDir
	delivery, undelivered := "delivered", ""
	if c.Notify == nil {
		undelivered = "no notifier"
	} else if err := c.Notify(sess, text, ask.origin); err != nil {
		undelivered = err.Error()
	}
	if undelivered != "" {
		delivery = fmt.Sprintf("not delivered (%s)", undelivered)
	}

	req := api.ShiftRequest{Session: sess.Key(), Role: role.Name, Replace: ask.replace, Cause: cond.On, RequestedAt: now, NoticeUndelivered: undelivered, DirError: dirError, DirDev: dirDev, DirIno: dirIno}
	req.AskedHandoff, req.AskedMarker, req.AskedOver = ask.handoff, ask.marker, ask.over
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		if live.ShiftRequests == nil {
			live.ShiftRequests = make(map[string]api.ShiftRequest)
		}
		live.ShiftRequests[sess.Key()] = req
		return nil
	}); err != nil {
		log.Printf("shift: %s role %s: record handoff request: %v", t.Key(), role.Name, err)
		if heldDir != nil {
			_ = heldDir.Close()
		}
		return
	}
	c.adoptHandoffDir(t.Key(), req, heldDir)
	if t.ShiftRequests == nil {
		t.ShiftRequests = make(map[string]api.ShiftRequest)
	}
	t.ShiftRequests[sess.Key()] = req

	dirNote := ""
	if dirError != "" {
		dirNote = "; " + dirError
	}
	events.Emit(c.Events, events.Event{
		Kind:       events.KindShiftHandoffRequested,
		Severity:   events.SeverityInfo,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Session:    sess.Key(),
		Generation: sess.Generation,
		Cause:      cond.On,
		Message: fmt.Sprintf("cause=%s: %s; notice %s; handoff window %s",
			cond.On, ask.detail, delivery, role.Shift.HandoffWindowOrDefault()) + dirNote,
	})
}

// handoffNoticePrep is a handoff notice ready to send: its text, the file it
// names, and the directory marvel made for that file, held open.
type handoffNoticePrep struct {
	text, path, dirError string
	dirDev, dirIno       uint64
	heldDir              *os.File
}

// prepareHandoffNotice builds the notice that opens with lead and, when the
// role declares a handoff template that resolves for sess, names the file, its
// marker and the window, and makes the file's directory. Every handoff ask, a
// shift's or a retirement's, is built here, so everything from "write your
// handoff now" on reads the same for each.
func prepareHandoffNotice(lead, template, marker string, window time.Duration, viaTool bool, sess api.Session) handoffNoticePrep {
	prep := handoffNoticePrep{text: lead}
	if template == "" {
		return prep
	}
	path, err := handoffPath(template, sess)
	if err != nil {
		return prep
	}
	prep.path = path
	if viaTool {
		// The seat cannot write the file; marvel does, on its submit_handoff.
		prep.text = toolNotice(lead, window)
	} else {
		// The two clauses follow the window on the same line. The notice is the one
		// channel every runtime shares, and a seat that re-derived the path, or
		// wrote only the marker, handed off nothing (marvel#955).
		prep.text += fmt.Sprintf(" to %s, ending with the line %q; you have %s. %s %s", path, marker, window, handoffExactPathClause, handoffMarkerAloneClause)
	}
	// {session} carries the generation, so each successor's handoff
	// directory is new and nothing else would create it (marvel#608).
	// MkdirAll leaves an existing directory's mode alone. A failure does not
	// hold the notice back: it is named in the event and in the missing
	// reason.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		prep.dirError = fmt.Sprintf("create handoff directory: %v", err)
	} else if dev, ino, err := dirIdentity(filepath.Dir(path)); err == nil {
		// Recorded for handoff.put, which writes only into this same
		// directory. Not a refusal here: a seat that writes its own file is
		// unaffected by what the path resolves through.
		prep.dirDev, prep.dirIno = dev, ino
	}
	if f, err := os.Open(filepath.Dir(path)); err == nil {
		prep.heldDir = f
	}
	return prep
}

// advanceShiftRequest moves a pending request on: drop it when its session is
// gone or replaced, shift on an observed marker, escalate once the window
// expires. It reports whether a shift started.
func (c *Controller) advanceShiftRequest(t *api.Team, role *api.Role, req api.ShiftRequest, now time.Time) bool {
	// A failover request is advanced on its own: a seat that is gone is kept
	// as missing, and its marker shifts nothing.
	if req.Cause == api.HandoffCauseFailover {
		c.advanceStepRequest(t, role, req, now)
		return false
	}
	sess, err := c.store.GetSession(req.Session)
	if err != nil || !sess.State.CountsAsAlive() || !sess.CreatedAt.Before(req.RequestedAt) {
		// The seat asked is gone, or a health restart replaced it under the
		// same name (a session created at or after the request cannot be the
		// one asked, which was past its max age): the new session starts its
		// age over, so the request does not carry to it.
		c.dropShiftRequest(t, req.Session, holdReasonSeatGone)
		return false
	}
	c.noteStuckRequest(t, role, req, sess, now)
	if req.Escalated {
		// The supervisor decides now (D5 step 3), and marvel keeps saying so:
		// the event ring is in memory, so one emission can be lost to a
		// restart or a wrap, and the escalation is sticky (marvel#453).
		c.deliverHandoffMissing(t, role, sess, now)
		c.repeatHandoffMissing(t, role, sess, req, now)
		return false
	}
	path, pathErr := "", error(nil)
	if role.Shift.Handoff != "" {
		path, pathErr = handoffPath(role.Shift.Handoff, sess)
	}
	var read handoffProbeResult
	var haveRead bool
	if path != "" && pathErr == nil {
		read, haveRead = c.handoffProbes.complete(sess.Key(), path, role.Shift.HandoffMarker, req.RequestedAt.Truncate(time.Second), now)
		if haveRead && read.complete {
			// An automatic request, and a manual one made by --session, replaces
			// the one seat that was asked; a manual --role request shifts the
			// role (docs/design/per-seat-replace.md D1, D10), and so does a
			// repaired bus credential (docs/design/bus-credential-reports.md).
			replacing := !shiftsRole(req)
			// A role shift is refused while any replacement of the team stands.
			// Wait with the marker left where it is, so nothing announces a
			// shift that cannot start.
			if _, standing := ReplacementRefusal(t); standing && !replacing {
				return false
			}
			// Every start counts against the per-tick cap (D7).
			if c.autoShiftsThisTick >= maxAutoShiftsPerTick {
				return false // the marker stays; a later tick starts it
			}
			msg := fmt.Sprintf("cause=%s: session %s wrote its handoff (%s ends in the marker), requested %s",
				req.Cause, sess.Key(), path, req.RequestedAt.Format(time.RFC3339))
			if replacing {
				c.autoReplace(t, role, sess, req, msg)
				return false
			}
			c.handoffProbes.forget(sess.Key())
			return c.autoShift(t, role, sess.Key(), req.Cause, msg)
		}
	}
	window := role.Shift.HandoffWindowOrDefault()
	if now.Sub(req.RequestedAt) < window {
		return false
	}
	// The read is applied a tick late, so a read that began before the
	// deadline, finished or still in flight, cannot show the marker is absent:
	// the seat may have written in time. Escalate only on a finished read that
	// began at or after the deadline.
	if path != "" && pathErr == nil && (!haveRead || read.startedAt.Before(req.RequestedAt.Add(window))) {
		return false
	}

	req.Escalated = true
	req.EscalatedAt = now
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		if live.ShiftRequests == nil {
			live.ShiftRequests = make(map[string]api.ShiftRequest)
		}
		live.ShiftRequests[req.Session] = req
		return nil
	}); err != nil {
		log.Printf("shift: %s role %s: record escalation: %v", t.Key(), role.Name, err)
		return false
	}
	t.ShiftRequests[req.Session] = req
	c.deliverHandoffMissing(t, role, sess, now)
	c.emitHandoffMissing(t, role, sess, t.ShiftRequests[req.Session], now, false, false)
	return false
}

// maxDeferFor is the max_defer of the role's condition that made a request of
// this cause, and whether there is one. Only a max-age request has a max_defer
// to pass; a zero value means api.DefaultShiftMaxDefer.
func maxDeferFor(role *api.Role, cause string) (time.Duration, bool) {
	// A hibernate request has no max_defer; its stuck bound is its window.
	if cause == api.HandoffCauseHibernate {
		return role.Shift.HandoffWindowOrDefault(), true
	}
	if cause != api.ShiftTriggerMaxAge {
		return 0, false
	}
	for _, cond := range role.Shift.Conditions() {
		if cond.On != api.ShiftTriggerMaxAge {
			continue
		}
		if cond.MaxDefer > 0 {
			return cond.MaxDefer, true
		}
		return api.DefaultShiftMaxDefer, true
	}
	return 0, false
}

// noteStuckRequest emits team.shift-request-stuck, once per request, when a
// max-age request has no escalation delivered to the supervisor after its
// delivery has had its chance. An escalated request has had it: the escalation
// calls the delivery in the same step, so it counts from max_defer. An
// unescalated one has not, because the escalation comes after the handoff
// window and after a probe read that began at or after the deadline, one or
// more ticks later; it counts from the window plus max_defer, which also covers
// a request that never escalates, as when its probe read never finishes. Both
// open requests on the host-health incident sat in the delivered-nothing state
// for days with nothing said (docs/design/host-health-guard.md section 4.4
// item 2). It changes nothing about delivery or the shift.
func (c *Controller) noteStuckRequest(t *api.Team, role *api.Role, req api.ShiftRequest, sess api.Session, now time.Time) {
	maxDefer, ok := maxDeferFor(role, req.Cause)
	if !ok || req.DeliveredCount > 0 || c.stuckEmitted[sess.Key()].Equal(req.RequestedAt) {
		return
	}
	bound, boundName := maxDefer, "its max_defer"
	state := "escalated with 0 escalations delivered to the " + supervisorRoleName + " role"
	if !req.Escalated {
		bound, boundName = role.Shift.HandoffWindowOrDefault()+maxDefer, "its handoff window plus its max_defer"
		state = "has not escalated yet, with 0 escalations delivered to the " + supervisorRoleName + " role"
	}
	age := now.Sub(req.RequestedAt)
	if age < bound {
		return
	}
	if c.stuckEmitted == nil {
		c.stuckEmitted = make(map[string]time.Time)
	}
	c.stuckEmitted[sess.Key()] = req.RequestedAt
	if c.stuckAt == nil {
		c.stuckAt = make(map[string]time.Time)
	}
	c.stuckAt[sess.Key()] = now
	events.Emit(c.Events, events.Event{
		Kind:       events.KindShiftRequestStuck,
		Severity:   events.SeverityWarning,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Session:    sess.Key(),
		Generation: sess.Generation,
		Message: fmt.Sprintf("cause=%s: the handoff request for %s, made %s, is %s old, past %s of %s, and %s; nothing has told the supervisor, so the seat may never have been asked (marvel#608, marvel#955)%s",
			req.Cause, sess.Key(), req.RequestedAt.Format(time.RFC3339), age.Truncate(time.Second), boundName, bound, state, directorNote(req)),
	})
}

// handoffMissingReason says why no marker was observed, or, when present, that
// a repeat found it written after the window. When the notice never reached the
// seat it says so first: the seat may not have been asked.
func handoffMissingReason(role *api.Role, sess api.Session, req api.ShiftRequest, present bool) string {
	if present {
		path, _ := handoffPath(role.Shift.Handoff, sess)
		return fmt.Sprintf("the marker is now present at %s, written after the window", path)
	}
	never := ""
	if req.NoticeUndelivered != "" {
		never = fmt.Sprintf("the notice was never delivered (%s), so the seat may not have been asked; ", req.NoticeUndelivered)
	}
	if req.DirError != "" {
		never += req.DirError + "; "
	}
	if role.Shift.Handoff == "" {
		return never + "no handoff path is declared, so marvel cannot observe one"
	}
	path, err := handoffPath(role.Shift.Handoff, sess)
	if err != nil {
		return never + fmt.Sprintf("the handoff path cannot be resolved (%v)", err)
	}
	return never + fmt.Sprintf("no regular file at %s ends in the marker", path)
}

// directorNote says how many notices the director has had for this request, so
// "0 escalations delivered" is read beside it and not as "nobody was told".
func directorNote(req api.ShiftRequest) string {
	if req.DirectorSent == 0 {
		return ""
	}
	return fmt.Sprintf("; %d of %d notices published to the director", req.DirectorSent, directorSendCap)
}

// emitHandoffMissing emits the escalation and starts the repeat clock.
func (c *Controller) emitHandoffMissing(t *api.Team, role *api.Role, sess api.Session, req api.ShiftRequest, now time.Time, repeat, present bool) {
	if c.missingEmitted == nil {
		c.missingEmitted = make(map[string]time.Time)
	}
	c.missingEmitted[sess.Key()] = now
	again := ""
	if repeat {
		again = " (repeated: the request is still escalated)"
	}
	decision := fmt.Sprintf("the seat keeps running and the team's supervisor decides whether to call the shift (marvel shift %s --role %s)", t.Key(), role.Name)
	switch req.Cause {
	case api.HandoffCauseHibernate:
		decision = fmt.Sprintf("the seat keeps running, and the hibernate waits for it unless the operator ends it (marvel hibernate --end %s)", sess.Key())
	case api.HandoffCauseFailover:
		decision = "the seat keeps running and the move waits"
	}
	events.Emit(c.Events, events.Event{
		Kind:       events.KindShiftHandoffMissing,
		Severity:   events.SeverityWarning,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role.Name,
		Session:    sess.Key(),
		Generation: sess.Generation,
		Cause:      shiftEventCause(req.Cause),
		Reason:     "window-expired",
		Message: fmt.Sprintf("cause=%s: session %s, age %s%s, asked %s, window %s expired: %s; %s%s",
			req.Cause, sess.Key(), sess.AgeAt(now).Round(time.Second), pausedNote(sess), req.RequestedAt.Format(time.RFC3339), role.Shift.HandoffWindowOrDefault(), handoffMissingReason(role, sess, req, present), decision, again) + c.publishedClause(sess.Key()),
	})
}

// repeatHandoffMissing says it again once per handoff window while the request
// stays escalated, reporting what the handoff file holds now: a seat that
// writes after the window is held until the supervisor decides, and the repeat
// must not claim the file is absent. It reads every tick (one bounded read per
// escalated session) and speaks only from a read that began after the last
// emission. It never clears the escalation or shifts: the supervisor decides.
// The clock is in memory, so a daemon restart says it on the first tick with a
// finished read.
func (c *Controller) repeatHandoffMissing(t *api.Team, role *api.Role, sess api.Session, req api.ShiftRequest, now time.Time) {
	last, emitted := c.missingEmitted[sess.Key()]
	due := !emitted || now.Sub(last) >= role.Shift.HandoffWindowOrDefault()
	present := false
	if role.Shift.Handoff != "" {
		if path, err := handoffPath(role.Shift.Handoff, sess); err == nil {
			read, ok := c.handoffProbes.completeOver(sess.Key(), path, role.Shift.HandoffMarker, req.RequestedAt.Truncate(time.Second), req.AskedOver, now)
			if !due || !ok || !read.startedAt.After(last) {
				return
			}
			present = read.complete
			due = true
		}
	}
	if !due {
		return
	}
	c.emitHandoffMissing(t, role, sess, req, now, true, present)
}

func (c *Controller) dropShiftRequest(t *api.Team, key, reason string) {
	if req, ok := t.ShiftRequests[key]; ok {
		if reason != "" {
			c.emitHoldReleased(t, req.Role, req, reason)
		}
		c.handoffProbes.forget(req.Session)
		delete(c.missingEmitted, req.Session)
		delete(c.stuckEmitted, req.Session)
		delete(c.stuckAt, req.Session)
		delete(c.publishRecords, req.Session)
	}
	if err := c.store.UpdateTeam(t.Key(), func(live *api.Team) error {
		delete(live.ShiftRequests, key)
		return nil
	}); err != nil {
		log.Printf("shift: %s session %s: drop handoff request: %v", t.Key(), key, err)
		return
	}
	delete(t.ShiftRequests, key)
}

// handoffPath fills the declared template for one session: {session} is the
// session name the seat sees as MARVEL_SESSION, and a leading ~/ is the
// daemon user's home.
//
// The template is checked for a .. element at apply, but {session} is filled
// here from the session name, which carries the team and role names. A name
// that is not exactly one path element is refused, so it cannot steer the
// resolved path out of the directory the manifest declared (marvel#444).
func handoffPath(template string, sess api.Session) (string, error) {
	return api.ExpandHandoffPath(template, sess.Name)
}

// handoffComplete reports whether the file at path is a regular file whose
// last non-empty line is marker, with at least one non-blank line above it.
// The path is written by the seat, and this runs in a background read off the
// controller lock (marvel#444), but it must not block: a FIFO would hold a
// plain open forever and wedge that read (review 5392253372). So the path must
// be a regular file, not a symlink; it is opened non-blocking without
// following links, and the open file must be the regular file that was
// checked. It reads at most the file's last maxHandoffTail bytes (D5 step 2).
func handoffComplete(path, marker string) bool {
	return handoffCompleteSince(path, marker, time.Time{})
}

// handoffCompleteSince is handoffComplete for a file that must also have been
// written at or after notBefore (a zero notBefore asks nothing of its age). A
// handoff that ends in the marker but predates the request describes an earlier
// moment than the one the successor needs (marvel#1387). The age is read from
// the open file, so it belongs to the bytes that were checked.
func handoffCompleteSince(path, marker string, notBefore time.Time) bool {
	return handoffCompleteOver(path, marker, notBefore, api.HandoffFile{})
}

// handoffCompleteOver is handoffCompleteSince for a file that must also not be
// the version over, which was there before it was asked for.
func handoffCompleteOver(path, marker string, notBefore time.Time, over api.HandoffFile) bool {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return false
	}
	if info.ModTime().Before(notBefore) || (over != api.HandoffFile{} && handoffFile(info) == over) {
		return false
	}
	off := info.Size() - maxHandoffTail
	if off < 0 {
		off = 0
	}
	tail, err := io.ReadAll(io.NewSectionReader(f, off, maxHandoffTail))
	if err != nil {
		return false
	}
	tail = bytes.TrimRight(tail, " \t\r\n")
	i := bytes.LastIndexByte(tail, '\n')
	if strings.TrimSpace(string(tail[i+1:])) != marker {
		return false
	}
	// A file holding only the marker, or the marker behind blank lines, is a
	// template copied and left unfilled, not a handoff (marvel#612). One non-blank
	// line above the marker is enough, with no minimum length: the rule the tool
	// path already applies. Only the window is searched, so a file with more than
	// maxHandoffTail bytes of blank lines between its content and the marker reads
	// as marker-only and is refused, which fails closed.
	return hasContentAboveMarker(tail, i)
}

// handoffFile is the version of the file info describes.
func handoffFile(info os.FileInfo) api.HandoffFile {
	v := api.HandoffFile{Size: info.Size(), ModNano: info.ModTime().UnixNano()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		v.Dev, v.Ino = uint64(st.Dev), uint64(st.Ino) //nolint:unconvert // the widths differ by platform
	}
	return v
}

// handoffProbes runs the marker read off the controller lock (marvel#444).
// The tick runs under c.mu, and the handoff file is written by the seat, so a
// slow filesystem would stall every team for the read. complete starts at most
// one read per session in the background and answers from the last finished
// one, so a marker is applied one tick after it is written. The zero value is
// ready to use. The handoff file is expected on a local filesystem.
type handoffProbes struct {
	// check reads the file; nil means handoffComplete.
	check func(path, marker string) bool

	mu       sync.Mutex
	done     map[string]handoffProbeResult
	inflight map[string]*handoffRead
	wg       sync.WaitGroup
}

type handoffProbeResult struct {
	path, marker string
	notBefore    time.Time
	over         api.HandoffFile
	complete     bool
	startedAt    time.Time // when the read began, so a deadline can be checked against it
}

type handoffRead struct{ startedAt time.Time }

// complete returns the last finished read of path for session key, and whether
// there is one, and starts a fresh read at now unless one is already running.
// A file older than notBefore does not count as complete; the zero time asks
// nothing of its age.
func (p *handoffProbes) complete(key, path, marker string, notBefore, now time.Time) (handoffProbeResult, bool) {
	return p.completeOver(key, path, marker, notBefore, api.HandoffFile{}, now)
}

// completeOver is complete for a file that must also not be the version over.
func (p *handoffProbes) completeOver(key, path, marker string, notBefore time.Time, over api.HandoffFile, now time.Time) (handoffProbeResult, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	last, ok := p.done[key]
	known := ok && last.path == path && last.marker == marker && last.notBefore.Equal(notBefore) && last.over == over
	if p.inflight[key] == nil {
		if p.inflight == nil {
			p.inflight = make(map[string]*handoffRead)
		}
		token := &handoffRead{startedAt: now}
		p.inflight[key] = token
		check := p.check
		if check == nil {
			check = func(path, marker string) bool { return handoffCompleteOver(path, marker, notBefore, over) }
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			got := check(path, marker)
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.inflight[key] != token {
				return // forgotten while reading
			}
			delete(p.inflight, key)
			if p.done == nil {
				p.done = make(map[string]handoffProbeResult)
			}
			p.done[key] = handoffProbeResult{path: path, marker: marker, notBefore: notBefore, over: over, complete: got, startedAt: token.startedAt}
		}()
	}
	return last, known
}

// forget drops what is held for session key, so a request that ended leaves
// nothing behind.
func (p *handoffProbes) forget(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.done, key)
	delete(p.inflight, key)
}

// wait blocks until no read is in flight. Tests use it.
func (p *handoffProbes) wait() { p.wg.Wait() }

// Reasons a request stops holding its role's slot without a shift
// (docs/design/per-seat-replace.md D9).
const (
	holdReasonSeatGone      = "seat-gone"
	holdReasonPolicyRemoved = "policy-removed"
	holdReasonOperator      = "operator"
)

// shiftEventCause is the Cause an event names for a request's cause. Only the
// shift triggers are causes; a hibernate request's cause is not one, so its
// events carry none.
func shiftEventCause(cause string) string {
	switch cause {
	case api.ShiftTriggerMaxAge, api.ShiftTriggerContextPressure:
		return cause
	}
	return ""
}

// seatGeneration is the generation the seat itself runs at, which a shift of
// another role leaves behind the team's counter. The team's counter stands in
// only where the seat's row is missing.
func (c *Controller) seatGeneration(t *api.Team, key string) int64 {
	if sess, err := c.store.GetSession(key); err == nil {
		return sess.Generation
	}
	return t.Generation
}

// emitHoldReleased says a request stopped holding its role's slot. No policy
// declares a manual or a bus-repaired request, so one dropped for the policy
// lost its whole shift block, and the message says what to do about it.
func (c *Controller) emitHoldReleased(t *api.Team, role string, req api.ShiftRequest, reason string) {
	message := fmt.Sprintf("cause=%s: the handoff request for %s, made %s, no longer holds the role's slot (%s)", req.Cause, req.Session, req.RequestedAt.Format(time.RFC3339), reason)
	if reason == holdReasonPolicyRemoved {
		command := fmt.Sprintf("marvel shift %s --role %s", t.Key(), role)
		if req.Replace {
			command = fmt.Sprintf("marvel shift %s --session %s", t.Key(), req.Session)
		}
		switch req.Cause {
		case api.HandoffCauseManual:
			message += "; the role no longer declares a shift block, so ask for the shift again: " + command
		case api.HandoffCauseBusRepaired:
			message += "; the role no longer declares a shift block, so the credential-repair shift will not happen; run " + command
		}
	}
	events.Emit(c.Events, events.Event{
		Kind:       events.KindShiftHoldReleased,
		Severity:   events.SeverityInfo,
		Workspace:  t.Workspace,
		Team:       t.Name,
		Role:       role,
		Session:    req.Session,
		Generation: c.seatGeneration(t, req.Session),
		Cause:      shiftEventCause(req.Cause),
		Reason:     reason,
		Message:    message,
	})
}

// hasContentAboveMarker reports whether text, already trimmed of trailing
// space, has a non-blank line above its last line, which starts after index i
// (the last newline, or -1). It is the one rule the completion check and
// handoff.put share (marvel#612), so a text the put would write is never one
// the check refuses.
func hasContentAboveMarker(text []byte, i int) bool {
	return i >= 0 && len(bytes.TrimSpace(text[:i])) > 0
}
