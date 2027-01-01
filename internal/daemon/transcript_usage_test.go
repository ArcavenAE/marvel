package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The transcript reader of I-477 slice 1. Every fixture is a synthetic file with
// typed fields only; no real seat's transcript is read.

const usageSession = "99999999-2222-3333-4444-555555555555"

type usageRig struct {
	t     *testing.T
	store *api.Store
	u     *txUsage
	cfg   string
	key   string
	reads int
}

func newUsageRig(t *testing.T) *usageRig {
	t.Helper()
	r := &usageRig{t: t, store: api.NewStore(), cfg: t.TempDir()}
	r.u = newTxUsage(r.store, func(string) (bool, error) { return false, nil })
	inner := r.u.tailRead
	r.u.tailRead = func(path string, from int64) ([]byte, error) {
		r.reads++
		return inner(path, from)
	}
	s := &api.Session{
		Name: "seat", Workspace: "ws", Team: "t", Role: "r",
		Runtime: api.Runtime{Name: "claude", Command: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": r.cfg}},
		State:   api.SessionRunning, PaneID: "%1", HarnessSessionID: usageSession,
	}
	if err := r.store.CreateSession(s); err != nil {
		t.Fatal(err)
	}
	r.key = s.Key()
	return r
}

func (r *usageRig) path() string {
	return filepath.Join(r.cfg, "projects", "proj", usageSession+".jsonl")
}

// append adds raw text to the transcript, creating it on first use.
func (r *usageRig) append(raw string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.path()), 0o700); err != nil {
		r.t.Fatal(err)
	}
	f, err := os.OpenFile(r.path(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(raw); err != nil {
		r.t.Fatal(err)
	}
}

func (r *usageRig) lines(lines ...string) {
	r.t.Helper()
	for _, l := range lines {
		r.append(l + "\n")
	}
}

// replace rewrites the file whole, as a rotation or a truncation does.
func (r *usageRig) replace(lines ...string) {
	r.t.Helper()
	tmp := r.path() + ".new"
	var body string
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	// The new file exists beside the old one, so the two cannot share an inode.
	if err := os.Rename(tmp, r.path()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *usageRig) session() api.Session {
	r.t.Helper()
	s, err := r.store.GetSession(r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// want fails unless the seat's output sum is out, with the given partial flag.
func (r *usageRig) want(out int, partial bool) {
	r.t.Helper()
	s := r.session()
	if s.SpendOut == nil {
		r.t.Fatalf("SpendOut is nil, want %d", out)
	}
	if *s.SpendOut != out {
		r.t.Errorf("SpendOut = %d, want %d", *s.SpendOut, out)
	}
	if s.SpendPartial != partial {
		r.t.Errorf("SpendPartial = %v, want %v", s.SpendPartial, partial)
	}
}

// msg is one assistant record of message id carrying output tokens.
func msg(id string, out int) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":"u-%s","message":{"id":%q,"role":"assistant","model":"claude-x","usage":{"input_tokens":3,"output_tokens":%d,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"x"}]}}`, id, id, out)
}

// A file that appears after the seat was first seen is read from byte 0, so its
// sum is exact; a record repeated under one message id counts once.
func TestTranscriptUsageCountedOncePerMessageId(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once() // first sight: no file yet
	r.lines(msg("m1", 120), msg("m1", 120), msg("m2", 80))
	r.u.Once()
	r.want(200, false)
	r.lines(msg("m2", 80), msg("m3", 5))
	r.u.Once()
	r.want(205, false)
}

// A shrunk or replaced file resets the offset, never the total, and marks the
// sum partial; ids already counted are not counted again.
func TestTranscriptShrinkRescansNotNegative(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 120), msg("m2", 80), msg("pad", 1), msg("pad2", 1))
	r.u.Once()
	r.want(202, false)
	r.replace(msg("m2", 80), msg("m3", 50))
	r.u.Once()
	s := r.session()
	if s.SpendOut == nil || *s.SpendOut < 202 {
		t.Fatalf("SpendOut = %v after a shrink, want at least 202: a shrink never lowers the total", s.SpendOut)
	}
	r.want(252, true)
}

// A line still being written is read again once it is finished.
func TestTranscriptPartialLastLineNotCounted(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 10))
	r.append(msg("m2", 300)) // no newline yet
	r.u.Once()
	r.want(10, false)
	r.append("\n")
	r.u.Once()
	r.want(310, false)
}

// A seat with no transcript has no token figure: nil, never zero.
func TestNoTranscriptLeavesTokensNil(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	s := r.session()
	if s.SpendOut != nil || s.SpendPartial {
		t.Errorf("a seat with no transcript has SpendOut %v, SpendPartial %v, want nil and false", s.SpendOut, s.SpendPartial)
	}
	if err := r.store.UpdateSession(r.key, func(s *api.Session) error { s.HarnessSessionID = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	r.u.Once()
	if got := r.session().SpendOut; got != nil {
		t.Errorf("a seat with no session id has SpendOut %d, want nil", *got)
	}
}

// First sight of a file that already has history starts at its end: what came
// before is not counted, and the sum says so.
func TestSumFromMidSessionBaselineIsPartial(t *testing.T) {
	r := newUsageRig(t)
	r.lines(msg("old1", 5000), msg("old2", 7000))
	r.u.Once()
	r.want(0, true)
	r.lines(msg("m3", 40))
	r.u.Once()
	r.want(40, true)
}

// A file that is still empty at first sight loses nothing, so its sum is exact.
func TestEmptyTranscriptAtFirstSightIsExact(t *testing.T) {
	r := newUsageRig(t)
	r.append("")
	r.u.Once()
	r.lines(msg("m1", 9))
	r.u.Once()
	r.want(9, false)
}

// An unchanged file is not read again.
func TestUnchangedTranscriptIsNotReadAgain(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 9))
	r.u.Once()
	before := r.reads
	r.u.Once()
	r.u.Once()
	if r.reads != before {
		t.Errorf("an unchanged transcript was read %d more times", r.reads-before)
	}
}

// Until the operator rules on client workspaces, a client seat's transcript is
// not read, and neither is one whose workspace cannot be told.
func TestClientWorkspaceTranscriptNotRead(t *testing.T) {
	for name, client := range map[string]func(string) (bool, error){
		"client":  func(string) (bool, error) { return true, nil },
		"unknown": func(string) (bool, error) { return false, fmt.Errorf("no such workspace") },
		"nil":     nil,
	} {
		r := newUsageRig(t)
		r.u.client = client
		r.u.Once()
		r.lines(msg("m1", 120))
		r.u.Once()
		if r.reads != 0 {
			t.Errorf("%s: the transcript was opened %d times", name, r.reads)
		}
		if got := r.session().SpendOut; got != nil {
			t.Errorf("%s: SpendOut = %d, want nil", name, *got)
		}
	}
}

// A seat the usage accountant meters keeps the accountant's figures.
func TestAccountantMeteredSeatKeepsItsSpend(t *testing.T) {
	r := newUsageRig(t)
	out, prompt := 999, 5000
	r.store.UpdateSessionSpend(r.key, api.SessionSpend{Out: &out, PromptTokens: &prompt})
	r.u.Once()
	r.lines(msg("m1", 120))
	r.u.Once()
	s := r.session()
	if s.SpendOut == nil || *s.SpendOut != 999 || s.SpendPartial {
		t.Errorf("a metered seat has SpendOut %v, SpendPartial %v, want 999 and false", s.SpendOut, s.SpendPartial)
	}
}

// An id repeated after the file was replaced counts once, and a changed inode
// with the same size is a replacement too.
func TestTranscriptInodeChangeKeepsTheTotal(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 100))
	r.u.Once()
	r.want(100, false)
	r.replace(msg("m1", 100)) // same size, new inode
	r.u.Once()
	r.want(100, true)
}

// A file truncated in place keeps its inode and shrinks: the offset resets, the
// total and the seen ids stay, and the sum is partial.
func TestTranscriptInPlaceTruncationResetsTheOffset(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 100), msg("m2", 60), msg("pad", 1), msg("pad2", 1))
	r.u.Once()
	r.want(162, false)
	// Cut back to the end of the first record, a line boundary, so the next
	// record starts on its own line.
	if err := os.Truncate(r.path(), int64(len(msg("m1", 100))+1)); err != nil {
		t.Fatal(err)
	}
	r.lines(msg("m9", 40))
	r.u.Once()
	s := r.session()
	if s.SpendOut == nil || *s.SpendOut < 162 {
		t.Fatalf("SpendOut = %v after an in-place truncation, want at least 162", s.SpendOut)
	}
	r.want(202, true)
}

// Lines the reader cannot count are skipped, not fatal and not counted: text
// that is not JSON, user records, an assistant record with no message id or no
// usage, and an output count that is not a number.
func TestTranscriptIgnoresRecordsItCannotCount(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(
		"not json at all",
		`{"type":"user","uuid":"u","message":{"role":"user","content":"hello"}}`,
		`{"type":"assistant","message":{"role":"assistant","usage":{"output_tokens":500}}}`,
		`{"type":"assistant","message":{"id":"noUsage","role":"assistant","content":[]}}`,
		`{"type":"assistant","message":{"id":"badNum","role":"assistant","usage":{"output_tokens":"many"}}}`,
		`{"type":"assistant","message":{"id":"neg","role":"assistant","usage":{"output_tokens":-7}}}`,
		msg("ok", 12),
	)
	r.u.Once()
	r.want(12, false)
}

// Records of one message id can carry a growing output count as the reply is
// streamed. The id counts once, at the largest figure seen, and a smaller later
// figure never lowers it.
func TestTranscriptLaterLargerUsageForOneIdCountsTheDifference(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 10))
	r.u.Once()
	r.want(10, false)
	r.lines(msg("m1", 25))
	r.u.Once()
	r.want(25, false)
	r.lines(msg("m1", 5), msg("m1", 25))
	r.u.Once()
	r.want(25, false)
}

// Within one daemon life a partial sum stays partial, however much exact
// output follows: the earlier output was never counted.
func TestPartialFlagDoesNotClearWithinADaemonLife(t *testing.T) {
	r := newUsageRig(t)
	r.lines(msg("old", 900))
	r.u.Once()
	r.want(0, true)
	for i := range 5 {
		r.lines(msg(fmt.Sprintf("n%d", i), 10))
		r.u.Once()
	}
	r.want(50, true)
}

// The reader writes the prompt sum with the output sum (I-477 slice 2); the
// split of it is pinned in transcript_cache_split_test.go.
func TestReaderWritesThePromptSumBesideTheOutputSum(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 20))
	r.u.Once()
	r.want(20, false)
	if got := r.session().SpendPromptTokens; got == nil || *got != 3 {
		t.Errorf("SpendPromptTokens = %v, want 3 (the record's input_tokens)", got)
	}
}

// Only a running claude seat is read.
func TestReaderReadsOnlyRunningClaudeSeats(t *testing.T) {
	for name, mutate := range map[string]func(*api.Session){
		"codex runtime": func(s *api.Session) { s.Runtime.Name = "codex" },
		"succeeded":     func(s *api.Session) { s.State = api.SessionSucceeded },
		"failed":        func(s *api.Session) { s.State = api.SessionFailed },
	} {
		r := newUsageRig(t)
		if err := r.store.UpdateSession(r.key, func(s *api.Session) error { mutate(s); return nil }); err != nil {
			t.Fatal(err)
		}
		r.u.Once()
		r.lines(msg("m1", 20))
		r.u.Once()
		if r.reads != 0 {
			t.Errorf("%s: the transcript was opened %d times", name, r.reads)
		}
		if got := r.session().SpendOut; got != nil {
			t.Errorf("%s: SpendOut = %d, want nil", name, *got)
		}
	}
}

// The architect's ruling for a repeated id: the largest figure seen, only the
// growth is added, and the per-id maxima outlive an offset reset.
func TestTranscriptOneIdWrittenThreeTimesAddsItsLargest(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 10), msg("m1", 40), msg("m1", 30))
	r.u.Once()
	r.want(40, false)
	// The file is replaced by the same records: nothing new, and the sum is
	// partial because the reader lost its place.
	r.replace(msg("m1", 10), msg("m1", 40), msg("m1", 30))
	r.u.Once()
	r.want(40, true)
}

// A single record longer than any scanner buffer is still counted, and an
// output figure too large for an int is skipped without wrapping the sum.
func TestTranscriptLongLineAndHugeFigure(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	long := fmt.Sprintf(`{"type":"assistant","message":{"id":"long","role":"assistant","usage":{"output_tokens":77},"content":[{"type":"text","text":%q}]}}`, strings.Repeat("x", 1<<20))
	r.lines(long, `{"type":"assistant","message":{"id":"huge","role":"assistant","usage":{"output_tokens":99999999999999999999}}}`, msg("after", 3))
	r.u.Once()
	r.want(80, false)
}

// The usage reader refuses a session id that is a path, as the transcript
// state reader does.
func TestUsageReaderRefusesASessionIdThatIsAPath(t *testing.T) {
	r := newUsageRig(t)
	if err := os.MkdirAll(filepath.Join(r.cfg, "projects", "proj"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(r.cfg, "outside.jsonl")
	if err := os.WriteFile(outside, []byte(msg("m1", 9)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../../outside", "a/b", `a\b`, "a\x00b"} {
		if err := r.store.UpdateSession(r.key, func(s *api.Session) error { s.HarnessSessionID = id; return nil }); err != nil {
			t.Fatal(err)
		}
		r.u.Once()
		if r.reads != 0 {
			t.Errorf("id %q: the transcript was opened", id)
		}
		if got := r.session().SpendOut; got != nil {
			t.Errorf("id %q: SpendOut = %d, want nil", id, *got)
		}
	}
}

// intOf prints a *int for a failure message.
func intOf(p *int) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

// restart is a new reader over the same store, as after a daemon restart.
func (r *usageRig) restart() *txUsage {
	r.t.Helper()
	u := newTxUsage(r.store, func(string) (bool, error) { return false, nil })
	inner := u.tailRead
	u.tailRead = func(path string, from int64) ([]byte, error) {
		r.reads++
		return inner(path, from)
	}
	return u
}

// A restart over the same file keeps the sum exact: the per-id figures are
// rebuilt from the file up to the stored offset, nothing is added for them, and
// growth after it is added (architect's ruling on review 5914397642, Low 1).
func TestRestartOverTheSameFileKeepsTheSumExact(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 40))
	r.u.Once()
	r.want(40, false)
	u2 := r.restart()
	u2.Once()
	r.want(40, false)
	r.lines(msg("m2", 5))
	u2.Once()
	r.want(45, false)
}

// A record seen before the restart is not counted again when the file is
// replaced with the same record after it.
func TestRestartThenReplaceWithTheSameRecordAddsNothing(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 40))
	r.u.Once()
	u2 := r.restart()
	u2.Once()
	r.replace(msg("m1", 40))
	u2.Once()
	if got := r.session().SpendOut; got == nil || *got != 40 {
		t.Errorf("SpendOut = %s, want 40", intOf(got))
	}
}

// An id seen at 10 before the restart and at 40 after it reads 40.
func TestIdAtTenBeforeARestartAndFortyAfterReadsForty(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 10))
	r.u.Once()
	r.want(10, false)
	u2 := r.restart()
	u2.Once()
	r.lines(msg("m1", 40))
	u2.Once()
	r.want(40, false)
}

// A file replaced while the daemon was down is seeded whole, adds nothing, and
// the sum keeps its old total with a + (a lower bound: records only in the new
// file are not counted).
func TestFileReplacedWhileDownKeepsTheTotalAndMarksPlus(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 40))
	r.u.Once()
	r.replace(msg("m1", 40), msg("m2", 25))
	u2 := r.restart()
	u2.Once()
	r.want(40, true)
	r.lines(msg("m3", 5))
	u2.Once()
	r.want(45, true)
}

// The reader stores where it stopped: the file's size and inode.
func TestTailIsStoredWithTheSum(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 40))
	r.u.Once()
	fi, err := os.Stat(r.path())
	if err != nil {
		t.Fatal(err)
	}
	tail := r.session().SpendTail
	if tail == nil {
		t.Fatal("SpendTail is nil after a read")
	}
	if tail.Offset != fi.Size() || tail.Inode == 0 {
		t.Errorf("SpendTail = %+v, want offset %d and an inode", tail, fi.Size())
	}
}

// The accountant check is made again at the write: a write the accountant made
// between the pass's snapshot and the reader's write is not replaced.
func TestPublishLeavesAnAccountantWriteAlone(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 40))
	r.u.Once()
	out, prompt := 500, 900
	r.store.UpdateSessionSpend(r.key, api.SessionSpend{Out: &out, PromptTokens: &prompt})
	t0 := r.u.seats[r.key]
	t0.total = 41
	r.u.publish(r.key, t0)
	got := r.session()
	if got.SpendOut == nil || *got.SpendOut != 500 {
		t.Errorf("SpendOut = %s after the accountant wrote 500, want 500", intOf(got.SpendOut))
	}
}

// A read that stops at the cap is continued on the next pass even when the file
// did not change.
func TestCappedReadIsContinuedOnTheNextPass(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	var lines []string
	for i := 0; i < 100; i++ {
		lines = append(lines, msg(fmt.Sprintf("id%03d", i), 1))
	}
	r.lines(lines...)
	inner := r.u.tailRead
	r.u.tailRead = func(path string, from int64) ([]byte, error) {
		b, err := inner(path, from)
		if len(b) > 2000 {
			b = b[:2000]
		}
		return b, err
	}
	for i := 0; i < 100; i++ {
		r.u.Once()
	}
	if got := r.session().SpendOut; got == nil || *got != 100 {
		t.Errorf("SpendOut = %s after 100 passes over an unchanged file, want 100", intOf(got))
	}
}

// A session with a stored sum and no stored place (written by an older daemon)
// is seeded from the whole file, adds nothing for what is there, and is marked
// +: the sum cannot be tied to an offset (architect, on review 5914397642).
func TestSessionWithoutAPlaceIsSeededWholeAndMarkedPlus(t *testing.T) {
	r := newUsageRig(t)
	r.append(msg("m1", 40) + "\n")
	forty := 40
	r.store.UpdateSessionSpend(r.key, api.SessionSpend{Out: &forty})
	u2 := r.restart()
	u2.Once()
	r.want(40, true)
	r.lines(msg("m1", 50))
	u2.Once()
	r.want(50, true)
}

// A stored place with a negative offset (a corrupt record) is not trusted: the
// file is seeded whole, adds nothing, and the sum is marked +.
func TestNegativeStoredOffsetIsNotTrusted(t *testing.T) {
	r := newUsageRig(t)
	r.u.Once()
	r.lines(msg("m1", 40))
	r.u.Once()
	fi, err := os.Stat(r.path())
	if err != nil {
		t.Fatal(err)
	}
	forty := 40
	r.store.UpdateSessionSpend(r.key, api.SessionSpend{Out: &forty, Tail: &api.SpendTail{Offset: -5, Inode: inodeOf(fi)}})
	u2 := r.restart()
	u2.Once()
	r.want(40, true)
	r.lines(msg("m1", 50))
	u2.Once()
	r.want(50, true)
}

// A stored sum whose file is missing at the first pass and appears later is
// seeded from that file, not read as new: the ids it holds are not counted
// again.
func TestFileThatAppearsAfterARestartIsSeededNotAdded(t *testing.T) {
	r := newUsageRig(t)
	forty := 40
	r.store.UpdateSessionSpend(r.key, api.SessionSpend{Out: &forty, Tail: &api.SpendTail{Offset: 99, Inode: 7}})
	u2 := r.restart()
	u2.Once() // no file yet
	r.lines(msg("m1", 40))
	u2.Once()
	r.want(40, true)
}

// The sum and the reader's place go to the store in one write. A reader that
// published them in two could be stopped between them, leaving a sum ahead of
// its place; a restart would then seed to the older place and count the gap
// twice (architect's condition on review 5914397642). This names that write:
// every spend write the reader makes carries the sum and the place together.
func TestReaderPublishesTheSumAndThePlaceInOneWrite(t *testing.T) {
	r := newUsageRig(t)
	var writes []api.SessionSpend
	store := r.store
	r.u.write = func(key string, sp api.SessionSpend) {
		writes = append(writes, sp)
		store.UpdateSessionSpend(key, sp)
	}
	r.u.Once()
	r.lines(msg("m1", 40))
	r.u.Once()
	r.lines(msg("m2", 5))
	r.u.Once()
	if len(writes) == 0 {
		t.Fatal("the reader made no spend write")
	}
	for i, w := range writes {
		if w.Out == nil || w.Tail == nil {
			t.Errorf("write %d carries sum %s and place %v, want both", i, intOf(w.Out), w.Tail)
		}
	}
	last := writes[len(writes)-1]
	if last.Out == nil || *last.Out != 45 {
		t.Errorf("the last write carries sum %s, want 45", intOf(last.Out))
	}
}

// launched sets when the seat's record was created, relative to now.
func (r *usageRig) launched(d time.Duration) {
	r.t.Helper()
	if err := r.store.UpdateSession(r.key, func(s *api.Session) error {
		s.CreatedAt = time.Now().UTC().Add(d)
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
}

// A seat this daemon launched has only its own replies in its transcript, so
// what is there at first sight is counted and the sum is exact.
func TestSeatLaunchedByThisDaemonIsReadFromTheStart(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	r.lines(msg("m1", 1000), msg("m2", 457))
	r.u.Once()
	r.want(1457, false)
	s := r.session()
	if s.SpendFresh == nil {
		t.Fatal("SpendFresh is nil, want 6 (both records)")
	}
	if *s.SpendFresh != 6 {
		t.Errorf("SpendFresh = %d, want 6 (both records)", *s.SpendFresh)
	}
	r.lines(msg("m3", 3))
	r.u.Once()
	r.want(1460, false)
}

// A record older than the daemon may be a seat that was running before it
// started, or one it adopted, so its history is not counted.
func TestSeatOlderThanTheDaemonKeepsTheLowerBound(t *testing.T) {
	r := newUsageRig(t)
	r.launched(-time.Hour)
	r.lines(msg("m1", 1000))
	r.u.Once()
	r.want(0, true)
}

// A first read that cannot reach the end would publish a low figure as exact.
func TestLaunchedSeatWithMoreThanOneReadKeepsTheLowerBound(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	r.lines(msg("m1", 1000), `{"type":"user","text":"`+strings.Repeat("x", usageReadCap)+`"}`)
	r.u.Once()
	r.want(0, true)
}

// The daemon's start time, not the reader's, is the line: a seat launched
// between the two is still one this daemon launched.
func TestReaderTakesTheDaemonStartTimeAsItsLine(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	d := &Daemon{store: api.NewStore(), startedAt: started}
	if got := d.newTxUsageReader().since; !got.Equal(started) {
		t.Errorf("since = %v, want the daemon start %v", got, started)
	}
}

// A record created at the very instant the daemon started is not counted as
// one the daemon launched.
func TestSeatCreatedAtTheDaemonStartKeepsTheLowerBound(t *testing.T) {
	r := newUsageRig(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	r.u.since = at
	if err := r.store.UpdateSession(r.key, func(s *api.Session) error {
		s.CreatedAt = at
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.lines(msg("m1", 1000))
	r.u.Once()
	r.want(0, true)
}

// A stored sum may already hold what the file says, so it is never added to a
// read from byte 0.
func TestLaunchedSeatWithAStoredSumDoesNotCountItAgain(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	n := 500
	r.store.UpdateSessionSpend(r.key, api.SessionSpend{Out: &n})
	r.lines(msg("m1", 1000))
	r.u.Once()
	r.want(500, true)
}

// A reply half written at the first visit is counted once, whole, at the next.
func TestLaunchedSeatCountsAHalfWrittenLineOnce(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	last := msg("m2", 457)
	r.lines(msg("m1", 1000))
	r.append(last[:40])
	r.u.Once()
	r.want(1000, false)
	r.append(last[40:] + "\n")
	r.u.Once()
	r.want(1457, false)
	r.u.Once()
	r.want(1457, false)
}

// A launch always makes a new record. A seat relaunched under the same name
// between two passes meets a reader that still holds the old seat's place, so
// the sum carries on as a lower bound.
func TestRelaunchUnderTheSameNameBetweenPassesKeepsTheLowerBound(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	r.u.Once() // no file yet
	r.lines(msg("m1", 100))
	r.u.Once()
	const next = "99999999-2222-3333-4444-666666666666"
	s := r.session()
	if err := r.store.DeleteSession(r.key); err != nil {
		t.Fatal(err)
	}
	s.HarnessSessionID = next
	s.SpendOut, s.SpendPromptTokens, s.SpendFresh, s.SpendCacheRead, s.SpendCacheWrite, s.SpendTail = nil, nil, nil, nil, nil, nil
	s.SpendPartial = false
	if err := r.store.CreateSession(&s); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(r.path()), next+".jsonl")
	if err := os.WriteFile(path, []byte(msg("n1", 7)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.u.Once()
	r.want(107, true)
}

// A file of exactly one read is still counted whole.
func TestLaunchedSeatWithExactlyOneReadIsExact(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	first := msg("m1", 1000) + "\n"
	const head, tail = `{"type":"user","text":"`, `"}` + "\n"
	r.append(first + head + strings.Repeat("x", usageReadCap-len(first)-len(head)-len(tail)) + tail)
	r.u.Once()
	r.want(1000, false)
}

// A file that passes one read between the size check and the read is not all
// read, so its sum is a lower bound.
func TestFileThatOutgrowsOneReadBeforeItIsReadKeepsTheLowerBound(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	r.lines(msg("m1", 1000))
	inner := r.u.tailRead
	grown := false
	r.u.tailRead = func(path string, from int64) ([]byte, error) {
		if !grown {
			grown = true
			r.lines(`{"type":"user","text":"`+strings.Repeat("x", usageReadCap)+`"}`, msg("m2", 457))
		}
		return inner(path, from)
	}
	r.u.Once()
	r.want(1000, true)
	// The long record takes a read of its own, so the last reply is two
	// passes on.
	r.u.Once()
	r.u.Once()
	r.want(1457, true)
}

// Nothing is published as exact before a read has succeeded.
func TestFailedFirstReadPublishesNoExactZero(t *testing.T) {
	r := newUsageRig(t)
	r.launched(time.Minute)
	r.lines(msg("m1", 1000))
	inner := r.u.tailRead
	r.u.tailRead = func(string, int64) ([]byte, error) { return nil, os.ErrPermission }
	r.u.Once()
	if got := r.session().SpendOut; got != nil {
		t.Errorf("SpendOut = %d after a failed read, want none", *got)
	}
	r.u.tailRead = inner
	r.u.Once()
	r.want(1000, false)
}
