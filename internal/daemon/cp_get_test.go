package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/api"
)

// file.get (docs/design/marvel-cp.md, I2, I3, C8, C10): the read path. Every
// test builds a real jail in the test's own scratch directory and calls the
// service, which is where the guarantees live.

func newGetFixture(t *testing.T) *putFixture { return newPutFixture(t) }

func (f *putFixture) get(path string) (api.FileGetResult, error) {
	return f.svc.Get(f.caller(), api.FileGetRequest{Workspace: "ws", Path: path})
}

func (f *putFixture) mustGet(path string) api.FileGetResult {
	f.t.Helper()
	res, err := f.get(path)
	if err != nil {
		f.t.Fatalf("get %q: %v", path, err)
	}
	return res
}

// plant writes a file straight into the jail, the way an owner or a seat does.
func (f *putFixture) plant(rel, body string) {
	f.t.Helper()
	p := filepath.Join(f.jail, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *putFixture) getLines() []map[string]any {
	var out []map[string]any
	for _, l := range f.auditLines() {
		if l["direction"] == "get" {
			out = append(out, l)
		}
	}
	return out
}

// jailListing names every entry under the jail, for "the jail is unchanged".
func (f *putFixture) jailListing() string {
	f.t.Helper()
	var names []string
	err := filepath.WalkDir(f.jail, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		names = append(names, p+" "+fi.Mode().String()+" "+fi.ModTime().String())
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Join(names, "\n")
}

// withJailHook rebuilds the guard and the service so the jail calls hook between
// a check and its use.
func (f *putFixture) withJailHook(hook func(stage string)) {
	f.env.Hook = hook
	f.rebuild()
	f.svc = newCPService(f.guard, f.audit)
}

// I2: the reply carries the digest of the bytes read from the opened file, and
// the call writes one outcome line, read, with that digest and the size.
func TestCPGetReturnsTheBytesAndTheDigestOfWhatItRead(t *testing.T) {
	f := newGetFixture(t)
	f.plant("dir/a.txt", "hello")
	res := f.mustGet("dir/a.txt")
	if string(res.Content) != "hello" || res.Bytes != 5 || res.Path != "dir/a.txt" {
		t.Errorf("result %+v, want the 5 bytes of dir/a.txt", res)
	}
	if res.SHA256 != digestOf("hello") {
		t.Errorf("digest %q, want the sha256 of the bytes read", res.SHA256)
	}
	lines := f.getLines()
	if got := outcomes(lines); len(got) != 1 || got[0] != "read" {
		t.Fatalf("get audit outcomes %v, want one read line", got)
	}
	if lines[0]["sha256"] != digestOf("hello") || lines[0]["actual"] != float64(5) {
		t.Errorf("read line %v, want the digest and the size", lines[0])
	}
	evs := f.events.all()
	if len(evs) == 0 || string(evs[len(evs)-1].Kind) != "file.get" {
		t.Errorf("events %v, want a file.get event", evs)
	}
}

// I2: the digest is of the bytes, not of the name or a stale value: two files
// give two digests, and an empty file is served with the digest of nothing.
func TestCPGetDigestFollowsTheBytesIncludingAnEmptyFile(t *testing.T) {
	f := newGetFixture(t)
	f.plant("a", "one")
	f.plant("b", "two")
	f.plant("empty", "")
	if a, b := f.mustGet("a"), f.mustGet("b"); a.SHA256 == b.SHA256 || a.SHA256 != digestOf("one") || b.SHA256 != digestOf("two") {
		t.Errorf("digests %q and %q do not follow the bytes", a.SHA256, b.SHA256)
	}
	e := f.mustGet("empty")
	if e.Bytes != 0 || len(e.Content) != 0 || e.SHA256 != digestOf("") {
		t.Errorf("empty file served as %+v", e)
	}
}

// C6: a link to an in-jail file at the final name is refused, and no bytes come
// back through it.
func TestCPGetRefusesALinkAtTheFinalName(t *testing.T) {
	f := newGetFixture(t)
	f.plant("real", "secret")
	if err := os.Symlink(filepath.Join(f.jail, "real"), filepath.Join(f.jail, "alias")); err != nil {
		t.Fatal(err)
	}
	before := f.jailListing()
	res, err := f.get("alias")
	wantCPRefusal(t, err, "C6")
	if len(res.Content) != 0 || res.SHA256 != "" {
		t.Errorf("a refused get returned %+v", res)
	}
	if after := f.jailListing(); after != before {
		t.Errorf("the jail changed:\n%s\n---\n%s", before, after)
	}
	lines := f.getLines()
	if len(lines) != 1 || lines[0]["outcome"] != "refused" || lines[0]["rule"] != "C6" || lines[0]["sha256"] != nil {
		t.Errorf("audit %v, want one refused C6 line with no digest", lines)
	}
}

// C6: a file swapped in at the final name between the Lstat and the open is
// refused, so the bytes served are those of the file the Lstat saw.
func TestCPGetRefusesAFileSwappedBetweenTheLstatAndTheOpen(t *testing.T) {
	f := newGetFixture(t)
	f.plant("a", "first")
	f.plant("b", "second")
	f.withJailHook(func(stage string) {
		if stage == "lstat" {
			if err := os.Rename(filepath.Join(f.jail, "b"), filepath.Join(f.jail, "a")); err != nil {
				t.Error(err)
			}
		}
	})
	res, err := f.get("a")
	wantCPRefusal(t, err, "C6")
	if len(res.Content) != 0 {
		t.Errorf("a swapped file returned %q", res.Content)
	}
}

// C10: a hard link in the jail to a file outside it passes every name check and
// reads the outside content, so a file with more than one name is refused.
func TestCPGetRefusesAHardLinkToAFileOutsideTheJail(t *testing.T) {
	f := newGetFixture(t)
	outside := filepath.Join(f.root, "outside-secret")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(f.jail, "hard")); err != nil {
		t.Fatal(err)
	}
	res, err := f.get("hard")
	wantCPRefusal(t, err, "C10")
	if len(res.Content) != 0 {
		t.Errorf("a hard link returned %q", res.Content)
	}
}

// C10: the same refusal holds for a second name made inside the jail, which is
// also what a file reads as in the window between Root.Link and the removal of
// a put's temporary name.
func TestCPGetRefusesAFileWithASecondNameInsideTheJail(t *testing.T) {
	f := newGetFixture(t)
	f.plant("a", "x")
	if err := os.Link(filepath.Join(f.jail, "a"), filepath.Join(f.jail, "b")); err != nil {
		t.Fatal(err)
	}
	_, err := f.get("a")
	wantCPRefusal(t, err, "C10")
}

// C8: a FIFO is never read (it is not opened for read at all, so the call does
// not block), nor is a directory, and a missing name is refused.
func TestCPGetRefusesWhatIsNotARegularFile(t *testing.T) {
	f := newGetFixture(t)
	if err := unix.Mkfifo(filepath.Join(f.jail, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.jail, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pipe", "dir", "missing"} {
		done := make(chan error, 1)
		go func() { _, err := f.get(name); done <- err }()
		select {
		case err := <-done:
			wantCPRefusal(t, err, "C8")
		case <-time.After(5 * time.Second):
			t.Fatalf("get of %q did not return", name)
		}
	}
}

// I3: a file whose size, base64-encoded with the reply envelope, cannot fit
// under the 32 MiB reply bound is refused before a byte is read. 24 MiB is the
// first size whose base64 form is 32 MiB, so the envelope tips it over. The file
// is sparse, and the hook shows the read never began.
func TestCPGetRefusesAFileTooLargeForTheReplyBeforeReadingAByte(t *testing.T) {
	f := newGetFixture(t)
	p := filepath.Join(f.jail, "big")
	fh, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := fh.Truncate(24 << 20); err != nil {
		t.Fatal(err)
	}
	_ = fh.Close()
	var stages []string
	f.svc.hook = func(stage string) error { stages = append(stages, stage); return nil }
	res, gerr := f.get("big")
	wantCPRefusal(t, gerr, "I3")
	if len(res.Content) != 0 {
		t.Errorf("a refused get returned %d bytes", len(res.Content))
	}
	for _, s := range stages {
		if s == "read" {
			t.Errorf("the read began (stages %v) before the size was refused", stages)
		}
	}
	lines := f.getLines()
	if len(lines) != 1 || lines[0]["rule"] != "I3" || lines[0]["sha256"] != nil {
		t.Errorf("audit %v, want one refused I3 line", lines)
	}
}

// I3: the bound is the reply bound in force, and the limit is on the encoded
// size: a file whose base64 form and envelope fit is served, the next size up is
// refused.
func TestCPGetSizeLimitIsTheEncodedReplyAgainstTheBound(t *testing.T) {
	f := newGetFixture(t)
	f.svc.replyBound = func() int64 { return 12000 }
	f.plant("fits", strings.Repeat("a", 3000))
	f.plant("over", strings.Repeat("a", 6200))
	if res := f.mustGet("fits"); res.Bytes != 3000 {
		t.Errorf("a file under the bound came back as %d bytes", res.Bytes)
	}
	_, err := f.get("over")
	wantCPRefusal(t, err, "I3")
}

// A3: a key that the policy does not name is refused, and the jail is left as it
// was.
func TestCPGetKeyAbsentFromThePolicyIsRefusedAndTheJailIsUnchanged(t *testing.T) {
	f := newGetFixture(t)
	f.plant("a", "x")
	before := f.jailListing()
	_, err := f.svc.Get(caller{scope: ScopeAdmin, fingerprint: "SHA256:not-in-the-policy"}, api.FileGetRequest{Workspace: "ws", Path: "a"})
	wantCPRefusal(t, err, "A3")
	if after := f.jailListing(); after != before {
		t.Errorf("the jail changed:\n%s\n---\n%s", before, after)
	}
	if lines := f.getLines(); len(lines) != 1 || lines[0]["outcome"] != "refused" {
		t.Errorf("audit %v, want one refused line", lines)
	}
}

// K1: a credential file name is refused, audited with the rule and no digest,
// and the file is not read.
func TestCPGetRefusesAKeyFileByK1AndAuditsIt(t *testing.T) {
	f := newGetFixture(t)
	f.plant("keys/id_ed25519", "PRIVATE")
	res, err := f.get("keys/id_ed25519")
	wantCPRefusal(t, err, "K1")
	if len(res.Content) != 0 {
		t.Errorf("a key file returned %q", res.Content)
	}
	lines := f.getLines()
	if len(lines) != 1 || lines[0]["outcome"] != "refused" || lines[0]["rule"] != "K1" {
		t.Fatalf("audit %v, want one refused K1 line", lines)
	}
	if lines[0]["sha256"] != nil {
		t.Errorf("a K1 line carries a digest %v", lines[0]["sha256"])
	}
	if strings.Contains(f.auditText(), "PRIVATE") {
		t.Error("the audit file holds the key's content")
	}
}

// C11: the reserved directory cannot be read through cp.
func TestCPGetRefusesTheReservedDirectory(t *testing.T) {
	f := newGetFixture(t)
	f.mustPut(putReq("a.txt", "x"))
	f.plant(".marvel-cp-tmp/leftover", "half a file")
	for _, p := range []string{".marvel-cp-tmp/leftover", ".MARVEL-CP-TMP/leftover"} {
		_, err := f.get(p)
		wantCPRefusal(t, err, "C11")
	}
}

// I4: a get is charged the size of the file it serves, and a spent budget
// refuses it, as it refuses a put.
func TestCPGetIsChargedTheFileSizeAndRefusedOnceTheBudgetIsSpent(t *testing.T) {
	f := newGetFixture(t)
	f.budgetPolicy("10")
	f.plant("six", "sixsix")
	f.mustGet("six")
	_, err := f.get("six")
	wantCPRefusal(t, err, "I4")
	// The refused get is not charged: a put of four bytes still fits.
	f.mustPut(putReq("four", "four"))
	_, err = f.get("six")
	wantCPRefusal(t, err, "I4")
	_, err = f.put(putReq("x", "x"))
	wantCPRefusal(t, err, "I4")
}

// I6: a get takes one of the two call slots, so a third call is refused as busy.
func TestCPGetThirdCallIsRefusedAsBusy(t *testing.T) {
	f := newGetFixture(t)
	f.plant("a", "x")
	var releases []func()
	for i := 0; i < cpMaxCalls; i++ {
		_, release, err := f.svc.Begin(f.call("file.put", "p"))
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	_, err := f.get("a")
	wantCPRefusal(t, err, "I6")
	for _, r := range releases {
		r()
	}
	f.mustGet("a")
}

// A call that is refused after the file is open leaves nothing open and nothing
// behind, and a later get still works.
func TestCPGetLeavesNoTemporaryFileAndNoLock(t *testing.T) {
	f := newGetFixture(t)
	f.plant("a", "x")
	f.mustGet("a")
	if left := f.tempLeft(); len(left) != 0 {
		t.Errorf("a get left %v in the reserved directory", left)
	}
	if f.lockHeldIfPresent() {
		t.Error("a get left the placement lock held")
	}
}

func (f *putFixture) lockHeldIfPresent() bool {
	if _, err := os.Stat(filepath.Join(f.jail, ".marvel-cp-tmp")); err != nil {
		return false
	}
	return f.lockHeld()
}

func (f *putFixture) auditText() string {
	b, err := os.ReadFile(f.auditPath)
	if err != nil {
		return ""
	}
	return string(b)
}

func TestCPGetHandler(t *testing.T) {
	d := &Daemon{}
	resp := d.handleFileGet(json.RawMessage(`{}`), caller{scope: ScopeAdmin})
	if !strings.HasPrefix(resp.Error, "refused: A2") {
		t.Errorf("a daemon with no cp service answered %q, want a refusal", resp.Error)
	}
	f := newGetFixture(t)
	d.cp = f.svc
	f.plant("a.txt", "hello")
	params, _ := json.Marshal(api.FileGetRequest{Workspace: "ws", Path: "a.txt"})
	resp = d.handleFileGet(params, f.caller())
	if resp.Error != "" {
		t.Fatalf("handler error %q", resp.Error)
	}
	var res api.FileGetResult
	if err := json.Unmarshal(resp.Result, &res); err != nil || res.SHA256 != digestOf("hello") || string(res.Content) != "hello" {
		t.Errorf("result %s (%v), want the bytes and their digest", resp.Result, err)
	}
	params, _ = json.Marshal(api.FileGetRequest{Workspace: "ws", Path: "missing"})
	resp = d.handleFileGet(params, f.caller())
	if !strings.HasPrefix(resp.Error, "refused: C8 (") {
		t.Errorf("a missing file answered %q, want the wire refusal", resp.Error)
	}
	resp = d.handleFileGet(json.RawMessage(`{not json`), f.caller())
	if !strings.HasPrefix(resp.Error, "bad params") {
		t.Errorf("bad params answered %q", resp.Error)
	}
}

// I4: a budget that is exactly spent refuses a get at admission, even of an
// empty file, since the file's size is not known until it is open.
func TestCPGetSpentBudgetRefusesEvenAnEmptyFile(t *testing.T) {
	f := newGetFixture(t)
	f.budgetPolicy("4")
	f.mustPut(putReq("four", "four"))
	f.plant("empty", "")
	_, err := f.get("empty")
	wantCPRefusal(t, err, "I4")
}

// C6: a file that grows between the size check and the read is refused, not
// served short.
func TestCPGetRefusesAFileThatGrewAfterTheSizeCheck(t *testing.T) {
	f := newGetFixture(t)
	f.plant("a", "12345")
	f.svc.hook = func(stage string) error {
		if stage == "read" {
			fh, err := os.OpenFile(filepath.Join(f.jail, "a"), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			defer func() { _ = fh.Close() }()
			_, err = fh.WriteString("6789")
			return err
		}
		return nil
	}
	res, err := f.get("a")
	wantCPRefusal(t, err, "C6")
	if len(res.Content) != 0 {
		t.Errorf("a file that grew returned %q", res.Content)
	}
}
