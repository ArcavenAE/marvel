package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCPAuditAppendsJSONLinesWithModeAndTime(t *testing.T) {
	f := newCPFixture(t)
	for i, outcome := range []string{"intent", "written"} {
		err := f.audit.Append(cpAuditLine{
			Caller: cpTestFP, Scope: "admin", Direction: "put",
			Workspace: "ws", Path: "a/b.txt", Declared: 5, Actual: 5, Outcome: outcome,
		})
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	lines := f.auditLines()
	if len(lines) != 2 {
		t.Fatalf("%d audit lines, want 2 (append, not truncate)", len(lines))
	}
	if lines[0]["outcome"] != "intent" || lines[1]["outcome"] != "written" {
		t.Errorf("outcomes %v %v, want intent then written", lines[0]["outcome"], lines[1]["outcome"])
	}
	if lines[0]["daemon"] != "daemon-test" || lines[0]["path"] != "a/b.txt" {
		t.Errorf("line %v lacks the daemon id or the relative path", lines[0])
	}
	if ts, _ := lines[0]["time"].(string); ts != "2026-12-18T03:00:00Z" {
		t.Errorf("time %q, want the clock's RFC3339 UTC time", ts)
	}
	fi, err := os.Stat(f.auditPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("audit file mode %v, %v, want 0600", fi.Mode().Perm(), err)
	}
}

func TestCPAuditAppendFailsOnAClosedWriter(t *testing.T) {
	f := newCPFixture(t)
	if err := f.audit.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.audit.Append(cpAuditLine{Outcome: "refused"}); err == nil {
		t.Error("append to a closed audit succeeded, want an error so the call fails closed")
	}
}

func TestCPAuditOpenFailsInAnUnwritableDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ro")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root writes to a 0500 directory")
	}
	if a, err := openCPAudit(filepath.Join(dir, "cp-audit.log"), cpAuditOptions{}); err == nil {
		_ = a.Close()
		t.Error("opened an audit file in a directory the daemon cannot write")
	}
}

// The placement lock is a seam P4 fills with a flock on the reserved directory.
// A placement runs under it, and a plain append does not take it, so the intent
// and outcome lines of one placement can be written inside it.
type countingLocker struct {
	mu    sync.Mutex
	held  bool
	locks int
}

func (c *countingLocker) Lock()   { c.mu.Lock(); c.locks++; c.held = true }
func (c *countingLocker) Unlock() { c.held = false; c.mu.Unlock() }

func TestCPAuditPlacementRunsUnderTheLockSeam(t *testing.T) {
	lk := &countingLocker{}
	a, err := openCPAudit(filepath.Join(t.TempDir(), "cp-audit.log"), cpAuditOptions{Lock: lk})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	var heldInside bool
	err = a.Placement(func() error {
		heldInside = lk.held
		return a.Append(cpAuditLine{Outcome: "intent"})
	})
	if err != nil {
		t.Fatalf("placement: %v", err)
	}
	if !heldInside || lk.locks != 1 {
		t.Errorf("lock held inside %v, taken %d times, want held and taken once", heldInside, lk.locks)
	}
	if err := a.Append(cpAuditLine{Outcome: "refused"}); err != nil || lk.locks != 1 {
		t.Errorf("a plain append took the lock (%d locks), err %v", lk.locks, err)
	}
	if lk.held {
		t.Error("the lock is still held after the placement")
	}
	// The function's own error comes back, and the lock is released on it.
	if got := a.Placement(func() error { return os.ErrExist }); got != os.ErrExist || lk.held {
		t.Errorf("placement returned %v with the lock held %v, want %v and released", got, lk.held, os.ErrExist)
	}
	if lk.locks != 2 {
		t.Errorf("the second placement took the lock %d times in all, want 2", lk.locks)
	}
}

func TestCPAuditPlacementsSerialize(t *testing.T) {
	a, err := openCPAudit(filepath.Join(t.TempDir(), "cp-audit.log"), cpAuditOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	var mu sync.Mutex
	inside, overlap := 0, false
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = a.Placement(func() error {
				mu.Lock()
				inside++
				if inside > 1 {
					overlap = true
				}
				mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				inside--
				mu.Unlock()
				return nil
			})
		}()
	}
	wg.Wait()
	if overlap {
		t.Error("two placements ran at once under the default lock")
	}
}

// An event reaches every watcher and can leave the host, so it carries the
// sha256 and the length of the path and never the path (U1, U2).
func TestCPEventCarriesNoPathText(t *testing.T) {
	const path = "zz-marker-dir/zz-marker-file.txt"
	ev := cpEventFor(cpAuditLine{
		Caller: cpTestFP, Direction: "put", Workspace: "ws", Path: path,
		Outcome: "refused", Rule: "K1", Detail: "credential file name",
	})
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	noPathText(t, "event", string(b), "zz-marker", path)
	sum := sha256.Sum256([]byte(path))
	if !strings.Contains(string(b), hex.EncodeToString(sum[:])) {
		t.Errorf("event %s lacks the path's sha256", b)
	}
	if !strings.Contains(string(b), "path_len=32") {
		t.Errorf("event %s lacks the path's length (32)", b)
	}
	if string(ev.Kind) != "file.put" || ev.Workspace != "ws" {
		t.Errorf("event kind %q workspace %q, want file.put and ws", ev.Kind, ev.Workspace)
	}
	if ev.Severity != "warning" {
		t.Errorf("a refusal's severity is %q, want warning", ev.Severity)
	}
	get := cpEventFor(cpAuditLine{Direction: "get", Path: "x", Outcome: "read"})
	if string(get.Kind) != "file.get" || get.Severity != "info" {
		t.Errorf("a read is %q at %q, want file.get at info", get.Kind, get.Severity)
	}
}

func TestCPDaemonIDIsAHashOfHomeAndStart(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	id := cpDaemonID("/zz-marker-home", t0)
	if id == "" || strings.Contains(id, "zz-marker") {
		t.Fatalf("daemon id %q is empty or repeats the home", id)
	}
	if id != cpDaemonID("/zz-marker-home", t0) {
		t.Error("the id is not stable for one home and start")
	}
	if id == cpDaemonID("/other-home", t0) || id == cpDaemonID("/zz-marker-home", t0.Add(time.Second)) {
		t.Error("the id does not change with the home or the start time")
	}
}
