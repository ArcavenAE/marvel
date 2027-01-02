package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// The session-record follower (docs/design/blocked-state.md section 4). Every
// test goes through the watchdog's pass and reads the session's record.

const (
	refusalSentence = "Permission for this action was denied by the Claude Code auto mode classifier"
	// recordPass is the most the follower reads of one seat's record in a pass.
	recordPass = 8 << 20
)

// ago is a record timestamp the given time before the rig's now.
func (r *txRig) ago(d time.Duration) string { return r.now.Add(-d).Format(time.RFC3339Nano) }

func jsonLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func recEntry(kind, at string, blocks ...map[string]any) string {
	e := map[string]any{"type": kind, "message": map[string]any{"content": blocks}}
	if at != "" {
		e["timestamp"] = at
	}
	return jsonLine(e)
}

func recCall(at, id, tool string) string {
	return recEntry("assistant", at, map[string]any{
		"type": "tool_use", "id": id, "name": tool, "input": map[string]any{"command": "SECRET-input"},
	})
}

func recDone(at, id string) string {
	return recEntry("user", at, map[string]any{"type": "tool_result", "tool_use_id": id, "content": "SECRET-output"})
}

func recFailed(at, id, text string) string {
	return recEntry("user", at, map[string]any{"type": "tool_result", "tool_use_id": id, "is_error": true, "content": text})
}

func recRefused(at, id, category string) string {
	return recFailed(at, id, refusalSentence+". Reason: ["+category+"] SECRET-explanation")
}

// add appends lines to seat a's session record.
func (r *txRig) add(lines ...string) { r.write("-proj", txSession, lines...) }

func followRig(t *testing.T) *txRig {
	t.Helper()
	r := newTXRig(t)
	r.claude("a", txSession)
	return r
}

func (r *txRig) recordFed() bool {
	b := r.get("a").Blocked
	return b != nil && slices.Contains(b.Fed, api.BlockedFromSessionRecord)
}

func (r *txRig) recordCause() (api.BlockedCause, bool) {
	if b := r.get("a").Blocked; b != nil {
		for _, c := range b.Causes {
			if c.Source == api.BlockedFromSessionRecord {
				return c, true
			}
		}
	}
	return api.BlockedCause{}, false
}

// pass runs the watchdog and requires seat a's record to be a fed source.
func (r *txRig) pass() {
	r.t.Helper()
	r.w.Once()
	if !r.recordFed() {
		r.t.Fatalf("the session record is not a fed source: %+v", r.get("a").Blocked)
	}
}

// wait runs the watchdog over a refusal that does not block yet: no cause, and
// the session record is not a fed source.
func (r *txRig) wait() {
	r.t.Helper()
	r.w.Once()
	r.wantNoCause()
	if r.recordFed() {
		r.t.Fatal("fed while a refusal stands and does not block yet")
	}
}

func (r *txRig) wantNoCause() {
	r.t.Helper()
	if c, ok := r.recordCause(); ok {
		r.t.Fatalf("session-record cause = %+v, want none", c)
	}
}

func (r *txRig) wantCause(callID string) api.BlockedCause {
	r.t.Helper()
	c, ok := r.recordCause()
	if !ok || c.CallID != callID {
		r.t.Fatalf("session-record cause = %+v (set %v), want the refusal of %s", c, ok, callID)
	}
	return c
}

func TestARecordRefusalBlocksOnceAfterFiveQuietMinutes(t *testing.T) {
	r := followRig(t)
	at := r.now.Add(-4 * time.Minute)
	r.add(recCall(r.ago(4*time.Minute), "c1", "Bash"), recRefused(at.Format(time.RFC3339Nano), "c1", "Git Destructive"))
	r.wait()

	r.now = at.Add(5 * time.Minute)
	r.pass()
	got := r.wantCause("c1")
	want := api.BlockedCause{
		Kind: api.BlockedRefusal, Source: api.BlockedFromSessionRecord,
		Reason: "Git Destructive", Tool: "Bash", CallID: "c1", Since: at,
	}
	if !got.Since.Equal(want.Since) {
		t.Fatalf("since = %s, want the refusal's own time %s", got.Since, want.Since)
	}
	got.Since, want.Since = time.Time{}, time.Time{}
	if got != want {
		t.Fatalf("cause = %+v, want %+v", got, want)
	}
	r.pass()
	r.wantEdges(1, 0)
}

func TestOnlyALaterToolCallClearsARecordRefusal(t *testing.T) {
	r := followRig(t)
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")

	// A result of some other call, and prose, leave it standing.
	r.add(recDone(r.ago(time.Second), "other"), txReply)
	r.pass()
	r.wantCause("c1")
	r.wantEdges(1, 0)

	r.add(recCall(r.ago(time.Second), "c2", "Read"))
	r.pass()
	r.wantNoCause()
	r.wantEdges(1, 1)
}

// A restarted daemon holds no record and no place in the file: a new watchdog
// over the same file must reach the same answer.
func TestARecordRefusalIsDerivedAgainAfterARestart(t *testing.T) {
	r := followRig(t)
	at := r.now.Add(-8 * time.Minute)
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(at.Format(time.RFC3339Nano), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")

	restart := func() *txRig {
		next := newTXRig(t)
		next.cfg = r.cfg
		next.claude("a", txSession)
		return next
	}
	after := restart()
	after.pass()
	if c := after.wantCause("c1"); !c.Since.Equal(at) {
		t.Fatalf("since after a restart = %s, want %s", c.Since, at)
	}
	after.wantEdges(1, 0)

	r.add(recCall(r.ago(time.Minute), "c2", "Read"))
	cleared := restart()
	cleared.pass()
	cleared.wantNoCause()
	cleared.wantEdges(0, 0)
}

func TestAnOpenCallHoldsARefusalAndAParallelOneDoneDoesNotHideIt(t *testing.T) {
	r := followRig(t)
	r.add(
		recCall(r.ago(20*time.Minute), "c1", "Bash"),
		recCall(r.ago(20*time.Minute), "c2", "Read"),
		recRefused(r.ago(19*time.Minute), "c1", "Deploy"),
	)
	r.wait()

	r.add(recDone(r.ago(2*time.Minute), "c2"))
	r.wait()

	r.now = r.now.Add(3 * time.Minute)
	r.pass()
	r.wantCause("c1")
}

// Two calls made together and both refused: the later refusal is the one shown.
func TestASecondRefusalTakesTheFirstOnesPlace(t *testing.T) {
	r := followRig(t)
	r.add(
		recCall(r.ago(20*time.Minute), "c1", "Bash"),
		recCall(r.ago(20*time.Minute), "c2", "Write"),
		recRefused(r.ago(19*time.Minute), "c1", "Deploy"),
	)
	r.wait()
	r.add(recRefused(r.ago(10*time.Minute), "c2", "Exfiltration"))
	r.pass()
	if c := r.wantCause("c2"); c.Reason != "Exfiltration" || c.Tool != "Write" {
		t.Fatalf("cause = %+v, want the second refusal's", c)
	}
	r.wantEdges(1, 0)
}

func TestALateRecordEntryCountsWhereItStands(t *testing.T) {
	r := followRig(t)
	r.add(
		recCall(r.ago(20*time.Minute), "c1", "Bash"),
		recRefused(r.ago(10*time.Minute), "c1", "Deploy"),
		// Written after the refusal with an earlier time: it still follows it.
		recCall(r.ago(15*time.Minute), "c2", "Read"),
		recDone(r.ago(15*time.Minute), "c2"),
	)
	r.pass()
	r.wantNoCause()
	r.add(recCall(r.ago(30*time.Minute/2), "c3", "Bash"), recRefused(r.ago(25*time.Minute), "c3", "Deploy"))
	r.pass()
	r.wantCause("c3")
}

// A record that a replacement resumes carries the old session's refusal as its
// newest result, from before this session was created.
func TestRecordEntriesFromBeforeTheSessionAreNotRead(t *testing.T) {
	r := followRig(t) // created 30 minutes ago
	r.add(recCall(r.ago(41*time.Minute), "old", "Bash"), recRefused(r.ago(40*time.Minute), "old", "Deploy"))
	for _, at := range []string{"", "not a time"} {
		r.add(recCall(at, "untimed", "Bash"), recRefused(at, "untimed", "Deploy"))
	}
	r.pass()
	r.wantNoCause()
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")
}

func TestAFailedResultWithoutTheSentenceIsNotARefusal(t *testing.T) {
	r := followRig(t)
	r.add(
		recCall(r.ago(20*time.Minute), "c1", "Bash"),
		recFailed(r.ago(19*time.Minute), "c1", "Exit code 1: "+refusalSentence+" Reason: [Deploy]"),
	)
	r.pass()
	r.wantNoCause()
	r.add(
		recCall(r.ago(18*time.Minute), "c2", "Bash"),
		recFailed(r.ago(17*time.Minute), "c2", "The checker gave no verdict. Reason: [Deploy]"),
	)
	r.pass()
	r.wantNoCause()
	r.add(
		recCall(r.ago(16*time.Minute), "c3", "Bash"),
		// The sentence in a result that is not marked failed.
		recEntry("user", r.ago(15*time.Minute), map[string]any{"type": "tool_result", "tool_use_id": "c3", "content": refusalSentence}),
	)
	r.pass()
	r.wantNoCause()

	// The result's content as a list of text blocks is the same text.
	r.add(
		recCall(r.ago(14*time.Minute), "c4", "Bash"),
		recEntry("user", r.ago(13*time.Minute), map[string]any{
			"type": "tool_result", "tool_use_id": "c4", "is_error": true,
			"content": []map[string]any{{"type": "text", "text": refusalSentence + ". Reason: [Deploy] x"}},
		}),
	)
	r.pass()
	r.wantCause("c4")
}

func TestTheRefusalCategoryIsKeptOnlyWhenItIsPlain(t *testing.T) {
	long := strings.Repeat("a", 65)
	for name, tc := range map[string]struct{ tail, want string }{
		"plain":      {". Reason: [Data Exfiltration] more", "Data Exfiltration"},
		"longest":    {". Reason: [" + long[:64] + "]", long[:64]},
		"too long":   {". Reason: [" + long + "]", "none"},
		"digits":     {". Reason: [rm -rf 1]", "none"},
		"empty":      {". Reason: []", "none"},
		"unclosed":   {". Reason: [Deploy", "none"},
		"no bracket": {". Reason: Deploy [x]", "none"},
		"no reason":  {".", "none"},
	} {
		t.Run(name, func(t *testing.T) {
			r := followRig(t)
			r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recFailed(r.ago(8*time.Minute), "c1", refusalSentence+tc.tail))
			r.pass()
			if c := r.wantCause("c1"); c.Reason != tc.want {
				t.Fatalf("reason = %q, want %q", c.Reason, tc.want)
			}
		})
	}
}

func TestNothingTheModelWroteReachesTheRecordAnEventOrALog(t *testing.T) {
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	r := followRig(t)
	r.add(
		`{"type":"assistant","SECRET-broken`,
		recEntry("assistant", r.ago(20*time.Minute), map[string]any{"type": "text", "text": "SECRET-prose"}),
		recCall(r.ago(9*time.Minute), "SECRET id; x", "SECRET tool; x"),
		recFailed(r.ago(8*time.Minute), "SECRET id; x", refusalSentence+". Reason: [SECRET-reason] SECRET-explanation"),
	)
	r.pass()
	c := r.wantCause("")
	if c.Tool != "" || c.Reason != "none" {
		t.Fatalf("cause = %+v, want no tool and reason none", c)
	}
	raw, _ := json.Marshal(r.get("a"))
	evs, _ := json.Marshal(r.ring.Snapshot(events.Filter{}, 0))
	for what, got := range map[string]string{"session": string(raw), "events": string(evs), "log": logs.String()} {
		if strings.Contains(got, "SECRET") {
			t.Errorf("record text reached the %s: %s", what, got)
		}
	}
}

// dialogAndRecordSeat is a quiet seat held at the trust prompt whose record
// also ends in a refusal.
func dialogAndRecordSeat(t *testing.T) (*txRig, *wdPane) {
	t.Helper()
	r := &txRig{wdRig: fullRig(t), cfg: t.TempDir()}
	r.w.client = func(string) (bool, error) { return false, nil }
	r.claude("a", txSession)
	r.setContextAt("ws/a", r.now.Add(-11*time.Minute))
	p := r.panes["%a"]
	p.screen = wdParkedScreen
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	return r, p
}

func TestADialogAndARefusalAnnounceOnceAndClearInEitherOrder(t *testing.T) {
	for _, recordFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("record cleared first %v", recordFirst), func(t *testing.T) {
			r, p := dialogAndRecordSeat(t)
			r.pass()
			r.wantCause("c1")
			if c := r.causes(); len(c) != 2 {
				t.Fatalf("causes = %+v, want the dialog and the refusal", c)
			}
			r.wantEdges(1, 0)
			if m := r.kinds(events.KindSessionBlocked)[0].Message; !strings.Contains(m, "dialog") {
				t.Fatalf("message = %q, want the dialog named", m)
			}
			clearRecord := func() { r.add(recCall(r.ago(0), "c2", "Read"), recDone(r.ago(0), "c2")) }
			clearDialog := func() { p.screen = "just chatting\n" }
			first, second := clearRecord, clearDialog
			if !recordFirst {
				first, second = clearDialog, clearRecord
			}
			first()
			r.quiet()
			r.pass()
			if c := r.causes(); len(c) != 1 {
				t.Fatalf("causes = %+v, want one left", c)
			}
			r.wantEdges(1, 0)
			second()
			r.quiet()
			r.pass()
			if c := r.causes(); len(c) != 0 {
				t.Fatalf("causes = %+v, want none", c)
			}
			r.wantEdges(1, 1)
		})
	}
}

func TestAnEndedSessionReadsNotMeasurable(t *testing.T) {
	r, _ := dialogAndRecordSeat(t)
	r.pass()
	r.wantCause("c1")
	if !r.screenFed() {
		t.Fatal("the screen is not fed before the session ends")
	}
	if err := r.store.UpdateSession("ws/a", func(s *api.Session) error {
		s.State = api.SessionFailed
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.w.Once()
	if b := r.get("a").Blocked; b != nil {
		t.Fatalf("record of an ended session = %+v, want none, which reads n/m", b)
	}
	r.wantEdges(1, 1)
}

func TestOnlyAStandingClaudeSeatFeedsTheSessionRecord(t *testing.T) {
	for name, change := range map[string]func(*api.Session){
		"headless":      func(s *api.Session) { s.Runtime.Mode = api.RuntimeModeHeadless },
		"other harness": func(s *api.Session) { s.Runtime.Name, s.Runtime.Command = "codex", "codex" },
		"no session id": func(s *api.Session) { s.HarnessSessionID = "" },
		"client":        func(s *api.Session) { s.Workspace = "ws" },
	} {
		t.Run(name, func(t *testing.T) {
			r := followRig(t)
			r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
			r.pass()
			r.wantCause("c1")

			next := newTXRig(t)
			next.cfg = r.cfg
			next.claude("a", txSession)
			if err := next.store.UpdateSession("ws/a", func(s *api.Session) error {
				change(s)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if name == "client" {
				next.w.client = func(string) (bool, error) { return true, nil }
			}
			next.w.Once()
			if next.recordFed() {
				t.Fatalf("the record is fed: %+v", next.get("a").Blocked)
			}
			next.wantNoCause()
		})
	}
}

func TestALoggedOutSeatIsStillFollowed(t *testing.T) {
	r := followRig(t)
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"), txErr)
	r.pass()
	if hs := r.get("a").HarnessState; hs == nil || hs.State != api.HarnessStateLoggedOut {
		t.Fatalf("harness state = %+v, want logged out", hs)
	}
	r.wantCause("c1")
}

func TestAVersionWithoutAPatternStillReadsTheRecord(t *testing.T) {
	r := followRig(t)
	r.panes["%a"].command = "9.9.9"
	r.setContextAt("ws/a", r.now.Add(-11*time.Minute))
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	if r.screenFed() {
		t.Fatal("the screen is fed on a version with no pattern")
	}
	r.wantCause("c1")
}

// A record longer than one pass reads is not a fed source until its end is
// reached, so a refusal that a later call cleared is never shown meanwhile.
func TestALongRecordIsReadToItsEndBeforeItIsFed(t *testing.T) {
	r := followRig(t)
	filler := recDone(r.ago(20*time.Minute), strings.Repeat("f", 1<<19))
	lines := []string{recCall(r.ago(25*time.Minute), "c1", "Bash"), recRefused(r.ago(24*time.Minute), "c1", "Deploy")}
	for range 40 {
		lines = append(lines, filler)
	}
	lines = append(lines, recCall(r.ago(10*time.Minute), "c2", "Read"), recRefused(r.ago(9*time.Minute), "c2", "Deploy"))
	r.add(lines...)
	var read int
	real := r.w.recordRead
	r.w.recordRead = func(path string, from int64) ([]byte, error) {
		data, err := real(path, from)
		read += len(data)
		return data, err
	}
	r.w.Once()
	if r.recordFed() {
		t.Fatal("fed before the end of the record was read")
	}
	r.wantNoCause()
	if read > recordPass {
		t.Fatalf("the first pass read %d bytes, want at most %d", read, recordPass)
	}
	for range 5 {
		read = 0
		r.w.Once()
		if read > recordPass {
			t.Fatalf("a pass read %d bytes, want at most %d", read, recordPass)
		}
	}
	r.wantCause("c2")

	// Caught up: an unchanged file is not read, and a grown one only its new bytes.
	read = 0
	r.w.Once()
	if read != 0 {
		t.Fatalf("an unchanged record was read: %d bytes", read)
	}
	line := recCall(r.ago(0), "c3", "Read")
	r.add(line)
	r.pass()
	r.wantNoCause()
	if read > len(line)+1 {
		t.Fatalf("read %d bytes for a line of %d", read, len(line)+1)
	}
}

func TestALineLongerThanOneReadIsRead(t *testing.T) {
	r := followRig(t)
	r.add(
		recCall(r.ago(20*time.Minute), "c1", "Read"),
		recFailed(r.ago(19*time.Minute), "c1", strings.Repeat("x", 3*transcriptTailCap)),
		recCall(r.ago(10*time.Minute), "c2", "Bash"),
		recRefused(r.ago(9*time.Minute), "c2", "Deploy"),
	)
	r.pass()
	r.wantCause("c2")
}

func TestAReplacedRecordIsReadFromItsStart(t *testing.T) {
	r := followRig(t)
	path := r.write("-proj", txSession, recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")
	if err := os.WriteFile(path, []byte(txReply+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.pass()
	r.wantNoCause()
}

func TestARecordReplacedByAnotherFileIsReadFromItsStart(t *testing.T) {
	r := followRig(t)
	path := r.write("-proj", txSession, recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")
	// Longer than the first, so only the file's identity says it is another.
	next := path + ".next"
	body := strings.Repeat(txReply+"\n", 20)
	if err := os.WriteFile(next, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	r.pass()
	r.wantNoCause()
}

// A record that cannot be read changes nothing in the cause, and is not a fed
// source: the cell shows the cause that stands, or n/m.
func TestAnUnreadableRecordKeepsItsCauseAndIsNotFed(t *testing.T) {
	r := followRig(t)
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")
	real := r.w.recordRead
	r.w.recordRead = func(string, int64) ([]byte, error) { return nil, os.ErrPermission }
	r.add(recCall(r.ago(0), "c2", "Read"))
	r.w.Once()
	r.wantCause("c1")
	if r.recordFed() {
		t.Fatal("an unreadable record is a fed source")
	}
	r.wantEdges(1, 0)
	r.w.recordRead = real
	r.pass()
	r.wantNoCause()
	r.wantEdges(1, 1)
}

func TestARecordLineTooLongToReadIsNotMeasurable(t *testing.T) {
	r := followRig(t)
	r.add(
		recCall(r.ago(20*time.Minute), "c1", "Read"),
		recFailed(r.ago(19*time.Minute), "c1", strings.Repeat("x", recordPass)),
		recCall(r.ago(10*time.Minute), "c2", "Bash"),
		recRefused(r.ago(9*time.Minute), "c2", "Deploy"),
	)
	control := followRig(t)
	control.add(recCall(control.ago(9*time.Minute), "c1", "Bash"), recRefused(control.ago(8*time.Minute), "c1", "Deploy"))
	control.pass()
	control.wantCause("c1")
	for range 3 {
		r.w.Once()
	}
	if r.recordFed() {
		t.Fatal("fed past a line it could not read")
	}
	r.wantNoCause()
}

// A record not read to its end yet says nothing about the cause that stands.
func TestACauseStandsWhileAReplacedRecordIsReadAgain(t *testing.T) {
	r := followRig(t)
	path := r.write("-proj", txSession, recCall(r.ago(25*time.Minute), "c1", "Bash"), recRefused(r.ago(24*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")

	filler := recDone(r.ago(20*time.Minute), strings.Repeat("f", 1<<19))
	body := strings.Repeat(filler+"\n", 20) +
		recCall(r.ago(10*time.Minute), "c2", "Read") + "\n" + recRefused(r.ago(9*time.Minute), "c2", "Deploy") + "\n"
	next := path + ".next"
	if err := os.WriteFile(next, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	r.w.Once()
	if r.recordFed() {
		t.Fatal("fed before the end of the new record was read")
	}
	r.wantCause("c1")
	r.wantEdges(1, 0)
	for range 3 {
		r.w.Once()
	}
	r.wantCause("c2")
	r.wantEdges(1, 0)
}

// A seat that is no longer followed loses its listed refusals with its cause.
func TestASeatNoLongerFollowedLosesItsListedRefusals(t *testing.T) {
	r := followRig(t)
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	if b := r.get("a").Blocked; b == nil || len(b.Refusals) != 1 {
		t.Fatalf("record = %+v, want one listed refusal", b)
	}
	r.w.client = func(string) (bool, error) { return true, nil }
	r.w.Once()
	if b := r.get("a").Blocked; b != nil && len(b.Refusals) != 0 {
		t.Fatalf("refusals = %+v, want none", b.Refusals)
	}
}
