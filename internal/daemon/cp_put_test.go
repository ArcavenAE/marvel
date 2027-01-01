package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/arcavenae/marvel/internal/api"
)

// file.put (docs/design/marvel-cp.md, O1, O2, O4, I1, I4, I6): the write path.
// Every test builds a real jail in the test's own scratch directory and calls
// the service, which is where the guarantees live.

type putFixture struct {
	*cpFixture
	svc *cpService
}

func newPutFixture(t *testing.T) *putFixture {
	t.Helper()
	f := newCPFixture(t)
	f.daemonOwned[cpReservedDir] = true
	return &putFixture{cpFixture: f, svc: newCPService(f.guard, f.audit)}
}

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func putReq(path, body string) api.FilePutRequest {
	return api.FilePutRequest{Workspace: "ws", Path: path, Size: int64(len(body)), SHA256: digestOf(body), Content: []byte(body)}
}

func replaceReq(path, body string) api.FilePutRequest {
	r := putReq(path, body)
	r.Replace = true
	return r
}

func (f *putFixture) caller() caller { return caller{scope: ScopeAdmin, fingerprint: cpTestFP} }

func (f *putFixture) put(req api.FilePutRequest) (api.FilePutResult, error) {
	return f.svc.Put(f.caller(), req)
}

func (f *putFixture) mustPut(req api.FilePutRequest) api.FilePutResult {
	f.t.Helper()
	res, err := f.put(req)
	if err != nil {
		f.t.Fatalf("put %q: %v", req.Path, err)
	}
	return res
}

func (f *putFixture) read(rel string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.jail, rel))
	if err != nil {
		f.t.Fatalf("read %q: %v", rel, err)
	}
	return string(b)
}

func (f *putFixture) exists(rel string) bool {
	_, err := os.Lstat(filepath.Join(f.jail, rel))
	return err == nil
}

// tempLeft lists what is in the reserved directory.
func (f *putFixture) tempLeft() []string {
	f.t.Helper()
	es, err := os.ReadDir(filepath.Join(f.jail, ".marvel-cp-tmp"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		f.t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func (f *putFixture) putLines() []map[string]any {
	var out []map[string]any
	for _, l := range f.auditLines() {
		if l["direction"] == "put" {
			out = append(out, l)
		}
	}
	return out
}

func outcomes(lines []map[string]any) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l["outcome"].(string))
	}
	return out
}

func (f *putFixture) budgetPolicy(bytes string) {
	f.writePolicy(strings.Replace(f.policyDoc(), "directions = [\"put\", \"get\"]\n", "directions = [\"put\", \"get\"]\ndaily_bytes = "+bytes+"\n", 1))
}

// O1: a new file is written to a temporary name, checked, linked to its name
// under the lock between an intent line and an outcome line, and the temporary
// name is removed.
func TestCPPutPlacesANewFile(t *testing.T) {
	f := newPutFixture(t)
	res := f.mustPut(putReq("a.txt", "hello"))
	if res.Bytes != 5 || res.SHA256 != digestOf("hello") || res.Replaced {
		t.Errorf("result %+v, want 5 bytes, the receiver's digest and no replace", res)
	}
	if got := f.read("a.txt"); got != "hello" {
		t.Errorf("file reads %q, want hello", got)
	}
	fi, err := os.Lstat(filepath.Join(f.jail, "a.txt"))
	if err != nil || fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
		t.Errorf("target is %v, %v, want a regular file of mode 0600", fi, err)
	}
	if left := f.tempLeft(); len(left) != 0 {
		t.Errorf("the reserved directory still holds %v", left)
	}
	lines := f.putLines()
	if got := outcomes(lines); len(got) != 2 || got[0] != "intent" || got[1] != "written" {
		t.Fatalf("outcomes %v, want intent then written", got)
	}
	for _, l := range lines {
		if l["path"] != "a.txt" || l["workspace"] != "ws" || l["caller"] != cpTestFP || l["sha256"] != digestOf("hello") || l["actual"] != float64(5) {
			t.Errorf("line %v lacks the path, workspace, caller, digest or size", l)
		}
	}
	evs := f.events.all()
	if len(evs) != 1 || string(evs[0].Kind) != "file.put" || evs[0].Workspace != "ws" || !strings.Contains(evs[0].Message, "written") {
		t.Errorf("events %+v, want one file.put event for the written outcome", evs)
	}
	b, _ := json.Marshal(evs)
	noPathText(t, "event", string(b), "a.txt", f.jail)
}

// O1: two concurrent puts to one name cannot both land.
func TestCPPutTwoConcurrentPutsToOneNameOneLands(t *testing.T) {
	for round := 0; round < 8; round++ {
		f := newPutFixture(t)
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		bodies := []string{"first body", "second body"}
		for i := range bodies {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = f.put(putReq("same.txt", bodies[i]))
			}()
		}
		close(start)
		wg.Wait()
		landed := -1
		for i, err := range errs {
			if err == nil {
				if landed >= 0 {
					t.Fatalf("round %d: both puts landed", round)
				}
				landed = i
				continue
			}
			wantCPRefusal(t, err, "O1")
		}
		if landed < 0 {
			t.Fatalf("round %d: neither put landed: %v", round, errs)
		}
		if got := f.read("same.txt"); got != bodies[landed] {
			t.Errorf("round %d: file reads %q, want the winner's %q", round, got, bodies[landed])
		}
		if left := f.tempLeft(); len(left) != 0 {
			t.Errorf("round %d: temporary files left: %v", round, left)
		}
	}
}

// O1: a put the daemon stops after the link leaves the target and the intent
// line and no outcome line, which the audit reads as "may have landed". A retry
// meets the target and is refused, even with identical bytes.
func TestCPPutStoppedAfterTheLinkLeavesTheTargetAndTheIntent(t *testing.T) {
	f := newPutFixture(t)
	stop := errors.New("daemon stopped here")
	f.svc.hook = func(stage string) error {
		if stage == "linked" {
			return stop
		}
		return nil
	}
	_, err := f.put(putReq("a.txt", "hello"))
	if err == nil {
		t.Fatal("a put stopped after the link reported success")
	}
	if got := f.read("a.txt"); got != "hello" {
		t.Errorf("target reads %q, want the linked file", got)
	}
	got := outcomes(f.putLines())
	if len(got) != 1 || got[0] != "intent" {
		t.Errorf("outcomes %v, want the intent line and no outcome line", got)
	}
	f.svc.hook = nil
	_, err = f.put(putReq("a.txt", "hello"))
	wantCPRefusal(t, err, "O1")
}

// O1: a put with identical bytes is refused as for any existing target: a
// put-only caller must not be able to test whether the jail holds bytes it
// guessed.
func TestCPPutRetriedIdenticalPutIsRefused(t *testing.T) {
	f := newPutFixture(t)
	f.mustPut(putReq("a.txt", "hello"))
	_, err := f.put(putReq("a.txt", "hello"))
	r := wantCPRefusal(t, err, "O1")
	if f.read("a.txt") != "hello" {
		t.Error("the refused put changed the target")
	}
	if left := f.tempLeft(); len(left) != 0 {
		t.Errorf("the refused put left %v", left)
	}
	lines := f.putLines()
	last := lines[len(lines)-1]
	if last["outcome"] != "refused" || last["rule"] != "O1" || last["detail"] != r.Detail {
		t.Errorf("last line %v, want the O1 refusal with the wire detail", last)
	}
	if _, ok := last["sha256"]; ok {
		t.Errorf("a refused line carries a digest: %v", last)
	}
}

// O2: --replace swaps the file in with a rename and records the replaced file's
// size and digest.
func TestCPPutReplaceRecordsThePredecessor(t *testing.T) {
	f := newPutFixture(t)
	f.allowReplace()
	f.mustPut(putReq("a.txt", "old content"))
	res := f.mustPut(replaceReq("a.txt", "new"))
	if !res.Replaced || res.OldSize != 11 || res.OldSHA256 != digestOf("old content") || res.SHA256 != digestOf("new") {
		t.Errorf("result %+v, want a replace with the old size and digest", res)
	}
	if f.read("a.txt") != "new" {
		t.Error("the target was not replaced")
	}
	lines := f.putLines()
	got := outcomes(lines)
	if len(got) != 4 || got[2] != "intent" || got[3] != "replaced" {
		t.Fatalf("outcomes %v, want intent and replaced for the replace", got)
	}
	for _, l := range lines[2:] {
		if l["old_size"] != float64(11) || l["old_sha256"] != digestOf("old content") {
			t.Errorf("line %v lacks the replaced file's size and digest", l)
		}
	}
	if left := f.tempLeft(); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// O2: --replace over an absent name is a plain write.
func TestCPPutReplaceOfAnAbsentTargetWrites(t *testing.T) {
	f := newPutFixture(t)
	res := f.mustPut(replaceReq("a.txt", "fresh"))
	if res.Replaced || res.OldSHA256 != "" {
		t.Errorf("result %+v, want no replace", res)
	}
	if got := outcomes(f.putLines()); len(got) != 2 || got[1] != "written" {
		t.Errorf("outcomes %v, want intent then written", got)
	}
}

// C9 and C10: a target that is not a regular file, or has a second name, is
// refused with --replace, and the jail is unchanged.
func TestCPPutReplaceRefusesATargetThatIsNotOneRegularFile(t *testing.T) {
	f := newPutFixture(t)
	if err := os.Mkdir(filepath.Join(f.jail, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.jail, "one"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(f.jail, "one"), filepath.Join(f.jail, "two")); err != nil {
		t.Fatal(err)
	}
	_, err := f.put(replaceReq("dir", "new"))
	wantCPRefusal(t, err, "C9")
	_, err = f.put(replaceReq("one", "new"))
	wantCPRefusal(t, err, "C10")
	if f.read("one") != "x" || f.read("two") != "x" {
		t.Error("a refused replace changed a file")
	}
	if left := f.tempLeft(); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// O4: two concurrent replaces each record their true predecessor. The first
// replace is held after it read its predecessor; without the lock the second
// would read the same file.
func TestCPPutConcurrentReplacesRecordTheirTruePredecessor(t *testing.T) {
	f := newPutFixture(t)
	f.allowReplace()
	f.mustPut(putReq("a.txt", "v0"))
	var arrivals atomic.Int32
	f.svc.hook = func(stage string) error {
		if stage == "predecessor-read" && arrivals.Add(1) == 1 {
			time.Sleep(400 * time.Millisecond)
		}
		return nil
	}
	bodies := []string{"v1", "v2"}
	results := make([]api.FilePutResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = f.put(replaceReq("a.txt", bodies[i]))
		}()
		time.Sleep(50 * time.Millisecond)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("replace %d: %v", i, err)
		}
	}
	first, second := 0, 1
	if results[1].OldSHA256 == digestOf("v0") {
		first, second = 1, 0
	}
	if results[first].OldSHA256 != digestOf("v0") {
		t.Fatalf("neither replace recorded v0 as its predecessor: %+v", results)
	}
	if results[second].OldSHA256 != digestOf(bodies[first]) {
		t.Errorf("the second replace recorded predecessor %q, want the first replace's file %q", results[second].OldSHA256, digestOf(bodies[first]))
	}
	if f.read("a.txt") != bodies[second] {
		t.Errorf("the file reads %q, want the second replace's %q", f.read("a.txt"), bodies[second])
	}
}

// I6: at most two calls at once; a third is refused as busy, audited, and a
// slot is free again once a call ends.
func TestCPPutThirdCallIsRefusedAsBusy(t *testing.T) {
	f := newPutFixture(t)
	reached := make(chan struct{}, 2)
	release := make(chan struct{})
	f.svc.hook = func(stage string) error {
		if stage == "temp-written" {
			reached <- struct{}{}
			<-release
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, name := range []string{"one.txt", "two.txt"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.put(putReq(name, "body "+name))
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-reached:
		case <-time.After(5 * time.Second):
			t.Fatal("the first two calls never reached the hook")
		}
	}
	third := make(chan error, 1)
	go func() {
		_, err := f.put(putReq("three.txt", "body three"))
		third <- err
	}()
	select {
	case err := <-third:
		wantCPRefusal(t, err, "I6")
	case <-time.After(2 * time.Second):
		// Free the two held calls and the third, so the test ends with the
		// message below and not at the test timeout.
		close(release)
		wg.Wait()
		if err := <-third; err != nil {
			t.Logf("the third call ended with %v", err)
		}
		t.Fatal("the third call was not refused as busy: it was still running 2s later")
	}
	if f.exists("three.txt") {
		t.Error("a busy call wrote a file")
	}
	close(release)
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Errorf("held call %d: %v", i, e)
		}
	}
	f.svc.hook = nil
	f.mustPut(putReq("four.txt", "body four"))
	var busy int
	for _, l := range f.putLines() {
		if l["rule"] == "I6" {
			busy++
		}
	}
	if busy != 1 {
		t.Errorf("%d busy lines in the audit, want 1", busy)
	}
}

// A3: a key the policy does not name is refused, and nothing in the jail moves:
// no file, no reserved directory.
func TestCPPutKeyAbsentFromThePolicyIsRefusedAndTheJailIsUnchanged(t *testing.T) {
	f := newPutFixture(t)
	c := caller{scope: ScopeAdmin, fingerprint: "SHA256:not-in-the-policy"}
	_, err := f.svc.Put(c, putReq("a.txt", "hello"))
	wantCPRefusal(t, err, "A3")
	es, rerr := os.ReadDir(f.jail)
	if rerr != nil || len(es) != 0 {
		t.Errorf("jail holds %v (%v), want it untouched", es, rerr)
	}
	if got := outcomes(f.putLines()); len(got) != 1 || got[0] != "refused" {
		t.Errorf("outcomes %v, want one refusal", got)
	}
}

// I1: the receiver refuses a mismatch before the link, leaves nothing behind,
// and the refusal says which check.
func TestCPPutRefusesADigestOrSizeMismatch(t *testing.T) {
	for name, tc := range map[string]struct {
		mod  func(r *api.FilePutRequest)
		rule string
	}{
		"a digest of other bytes":   {func(r *api.FilePutRequest) { r.SHA256 = digestOf("other") }, "I1"},
		"a digest that is not hex":  {func(r *api.FilePutRequest) { r.SHA256 = "zz" }, "I1"},
		"no digest":                 {func(r *api.FilePutRequest) { r.SHA256 = "" }, "I1"},
		"a declared size too small": {func(r *api.FilePutRequest) { r.Size = 2 }, "I3"},
		"a declared size too large": {func(r *api.FilePutRequest) { r.Size = 99 }, "I3"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPutFixture(t)
			req := putReq("a.txt", "hello")
			tc.mod(&req)
			_, err := f.put(req)
			wantCPRefusal(t, err, tc.rule)
			if f.exists("a.txt") {
				t.Error("a refused put wrote the target")
			}
			if left := f.tempLeft(); len(left) != 0 {
				t.Errorf("temporary files left: %v", left)
			}
		})
	}
}

// C7 and K1: a missing parent is refused (no directories are created), and a
// credential name is refused, each before anything is written.
func TestCPPutRefusesAMissingParentAndACredentialName(t *testing.T) {
	f := newPutFixture(t)
	_, err := f.put(putReq("no/such/a.txt", "x"))
	wantCPRefusal(t, err, "C7")
	if f.exists("no") {
		t.Error("a put created a directory")
	}
	_, err = f.put(putReq("keys/id_ed25519", "x"))
	wantCPRefusal(t, err, "K1")
	if err := os.Mkdir(filepath.Join(f.jail, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.mustPut(putReq("d/a.txt", "x"))
	if f.read("d/a.txt") != "x" {
		t.Error("a put into an existing parent failed")
	}
}

// O1: each call first removes regular files in the reserved directory older
// than an hour, through the verified descriptor, and leaves newer ones and
// anything that is not a regular file.
func TestCPPutSweepsOldTemporaryFiles(t *testing.T) {
	f := newPutFixture(t)
	f.clock = time.Now()
	tmp := filepath.Join(f.jail, ".marvel-cp-tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	mk := func(name string, age time.Duration, dir bool) {
		p := filepath.Join(tmp, name)
		var err error
		if dir {
			err = os.Mkdir(p, 0o700)
		} else {
			err = os.WriteFile(p, []byte("x"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		when := f.clock.Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	mk("old-file", 2*time.Hour, false)
	mk("fresh-file", 10*time.Minute, false)
	mk("old-dir", 2*time.Hour, true)
	f.mustPut(putReq("a.txt", "hello"))
	left := f.tempLeft()
	got := strings.Join(left, ",")
	if got != "fresh-file,old-dir" {
		t.Errorf("reserved directory holds %q, want fresh-file and old-dir only", got)
	}
}

// I4: a spent budget refuses both methods until the next UTC day.
func TestCPPutDailyBudgetRefusesBothMethodsUntilTheNextUTCDay(t *testing.T) {
	f := newPutFixture(t)
	f.budgetPolicy("10")
	f.mustPut(putReq("a.txt", "sixsix"))
	_, err := f.put(putReq("b.txt", "fives"))
	wantCPRefusal(t, err, "I4")
	if f.exists("b.txt") {
		t.Error("a put past the budget wrote a file")
	}
	f.mustPut(putReq("c.txt", "four"))
	_, err = f.put(putReq("d.txt", "x"))
	wantCPRefusal(t, err, "I4")
	// The other method meets the same counter.
	get := f.call("file.get", "c.txt")
	get.Declared = 1
	if _, release, err := f.svc.Begin(get); err == nil {
		release()
		t.Error("file.get was admitted past the spent budget")
	} else {
		wantCPRefusal(t, err, "I4")
	}
	f.clock = time.Date(2026, 12, 19, 0, 0, 5, 0, time.UTC)
	f.mustPut(putReq("e.txt", "again"))
}

// I4: the counter is in memory, so the first budgeted call after a start writes
// one daemon-log line saying the counters start at zero, and only one. A
// workspace with no budget writes none.
func TestCPPutBudgetResetLineIsWrittenOnceAtTheFirstBudgetedCall(t *testing.T) {
	count := func(f *putFixture) int {
		n := 0
		for _, l := range f.logLines() {
			if strings.Contains(l, "counters start at zero") {
				n++
			}
		}
		return n
	}
	f := newPutFixture(t)
	f.mustPut(putReq("plain.txt", "no budget"))
	if got := count(f); got != 0 {
		t.Errorf("%d reset lines for a workspace with no budget, want 0", got)
	}
	f.budgetPolicy("1000")
	f.mustPut(putReq("a.txt", "one"))
	f.mustPut(putReq("b.txt", "two"))
	if got := count(f); got != 1 {
		t.Errorf("%d reset lines after two budgeted calls, want 1", got)
	}
	g := newPutFixture(t)
	g.budgetPolicy("1000")
	g.mustPut(putReq("a.txt", "one"))
	if got := count(g); got != 1 {
		t.Errorf("%d reset lines after a fresh start, want 1", got)
	}
}

// The method answers through the daemon's handler: no cp service refuses, a
// refusal reads as the wire text (U4), and a placed file answers with the
// receiver's digest.
func TestCPPutHandler(t *testing.T) {
	d := &Daemon{}
	resp := d.handleFilePut(json.RawMessage(`{}`), caller{scope: ScopeAdmin})
	if !strings.HasPrefix(resp.Error, "refused: A2") {
		t.Errorf("a daemon with no cp service answered %q, want a refusal", resp.Error)
	}
	f := newPutFixture(t)
	d.cp = f.svc
	params, _ := json.Marshal(putReq("a.txt", "hello"))
	resp = d.handleFilePut(params, f.caller())
	if resp.Error != "" {
		t.Fatalf("handler error %q", resp.Error)
	}
	var res api.FilePutResult
	if err := json.Unmarshal(resp.Result, &res); err != nil || res.SHA256 != digestOf("hello") || res.Bytes != 5 {
		t.Errorf("result %s (%v), want the receiver's digest and 5 bytes", resp.Result, err)
	}
	resp = d.handleFilePut(params, f.caller())
	if !strings.HasPrefix(resp.Error, "refused: O1 (") {
		t.Errorf("a second put answered %q, want the wire refusal", resp.Error)
	}
	resp = d.handleFilePut(json.RawMessage(`{not json`), f.caller())
	if !strings.HasPrefix(resp.Error, "bad params") {
		t.Errorf("bad params answered %q", resp.Error)
	}
}

// lockProbe reports whether the placement lock on the jail's reserved directory
// is held by another open file description right now.
func (f *putFixture) lockHeld() bool {
	f.t.Helper()
	d, err := os.Open(filepath.Join(f.jail, ".marvel-cp-tmp"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	err = unix.Flock(int(d.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		_ = unix.Flock(int(d.Fd()), unix.LOCK_UN)
		return false
	}
	if !errors.Is(err, unix.EWOULDBLOCK) {
		f.t.Fatalf("probing the placement lock: %v", err)
	}
	return true
}

// holdLock takes the placement lock from outside the service and returns the
// release function.
func (f *putFixture) holdLock() func() {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Join(f.jail, ".marvel-cp-tmp"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	d, err := os.Open(filepath.Join(f.jail, ".marvel-cp-tmp"))
	if err != nil {
		f.t.Fatal(err)
	}
	if err := unix.Flock(int(d.Fd()), unix.LOCK_EX); err != nil {
		f.t.Fatal(err)
	}
	var once sync.Once
	return func() { once.Do(func() { _ = d.Close() }) }
}

// O4: the temporary name goes while the placement lock is still held, on every
// return after the lock is taken, so a put that waited never meets a target with
// two names (C10). The hook runs at each removal and asks whether the lock is held.
func TestCPPutRemovesTheTemporaryNameUnderTheLockOnEveryPath(t *testing.T) {
	for _, stage := range []string{"predecessor-read", "linked"} {
		t.Run(stage, func(t *testing.T) {
			f := newPutFixture(t)
			f.allowReplace()
			f.mustPut(putReq("seen.txt", "v0"))
			var removals, underLock int
			f.svc.hook = func(s string) error {
				switch s {
				case stage:
					return errors.New("stopped by the test")
				case "temp-removed":
					removals++
					if f.lockHeld() {
						underLock++
					}
				}
				return nil
			}
			req := putReq("new.txt", "body")
			if stage == "predecessor-read" {
				req = replaceReq("seen.txt", "v1")
			}
			if _, err := f.put(req); err == nil {
				t.Fatal("the stopped put returned no error")
			}
			if removals != 1 || underLock != 1 {
				t.Errorf("the temporary name was removed %d time(s), %d of them under the lock; want 1 and 1", removals, underLock)
			}
			if left := f.tempLeft(); len(left) != 0 {
				t.Errorf("temporary files left: %v", left)
			}
		})
	}
}

// O4: a placement lock that cannot be taken is refused as O4, audited, and
// places nothing.
func TestCPPutRefusesAsO4WhenThePlacementLockCannotBeTaken(t *testing.T) {
	f := newPutFixture(t)
	f.svc.flock = func(*os.File, time.Duration) error { return errors.New("lock failed") }
	_, err := f.put(putReq("a.txt", "body"))
	wantCPRefusal(t, err, "O4")
	if f.exists("a.txt") {
		t.Error("a put whose lock failed wrote a file")
	}
	if left := f.tempLeft(); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	var refused int
	for _, l := range f.putLines() {
		if l["rule"] == "O4" {
			refused++
		}
	}
	if refused != 1 {
		t.Errorf("%d O4 lines in the audit, want 1", refused)
	}
}

// O4: the wait for the placement lock has a deadline. A holder that never lets
// go refuses the waiter as O4 once the deadline passes, and a holder that lets
// go inside it lets the waiter place its file.
func TestCPPutLockWaitIsBoundedAndRefusesAsO4(t *testing.T) {
	f := newPutFixture(t)
	f.mustPut(putReq("seed.txt", "seed"))
	f.svc.lockWait = 300 * time.Millisecond
	release := f.holdLock()
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := f.put(putReq("a.txt", "body"))
		done <- err
	}()
	select {
	case err := <-done:
		wantCPRefusal(t, err, "O4")
	case <-time.After(5 * time.Second):
		release()
		if err := <-done; err != nil {
			t.Logf("the waiting put ended with %v", err)
		}
		t.Fatal("a put waiting on a held placement lock was still waiting 5s later")
	}
	if f.exists("a.txt") {
		t.Error("a put refused at the lock deadline wrote a file")
	}
	if left := f.tempLeft(); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestCPPutLockWaitSucceedsWhenTheHolderLetsGoInsideTheDeadline(t *testing.T) {
	f := newPutFixture(t)
	f.mustPut(putReq("seed.txt", "seed"))
	f.svc.lockWait = 5 * time.Second
	release := f.holdLock()
	defer release()
	time.AfterFunc(300*time.Millisecond, release)
	if _, err := f.put(putReq("a.txt", "body")); err != nil {
		t.Fatalf("a put that waited for a lock released inside the deadline: %v", err)
	}
	if f.read("a.txt") != "body" {
		t.Error("the waiting put did not place its file")
	}
}

// I4: the budget is charged for the bytes a put carries. A put that declares
// the rest of the budget and carries a few bytes is refused as I3 and does not
// spend the workspace's day.
func TestCPPutBudgetIsNotSpentByADeclaredSizeTheBodyDoesNotCarry(t *testing.T) {
	f := newPutFixture(t)
	f.budgetPolicy("10")
	liar := putReq("liar.txt", "abc")
	liar.Size = 10
	_, err := f.put(liar)
	wantCPRefusal(t, err, "I3")
	// The refused put carried 3 bytes and spent 3 of the 10; the declared 10 was not charged.
	f.mustPut(putReq("a.txt", "sixsix"))
	f.mustPut(putReq("b.txt", "x"))
	_, err = f.put(putReq("c.txt", "y"))
	wantCPRefusal(t, err, "I4")
}
