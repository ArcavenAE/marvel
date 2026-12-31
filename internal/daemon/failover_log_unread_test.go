package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// What the logs hold after a restart that could not read them for a while
// (aae-orc-5wsvf, 6qj42, 62kzy).

// foUnreadable takes every permission off the policy's logs and returns the call
// that gives them back.
func foUnreadable(t *testing.T, dir string) func() {
	t.Helper()
	var logs []string
	for _, file := range []string{"decisions.jsonl", "proposals.jsonl"} {
		p := filepath.Join(dir, "demo", "alpha-off-ultra", file)
		if _, err := os.Stat(p); err == nil {
			logs = append(logs, p)
		}
	}
	mode := func(m os.FileMode) {
		for _, p := range logs {
			if err := os.Chmod(p, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	mode(0)
	t.Cleanup(func() { mode(0o600) })
	if _, err := os.ReadFile(logs[0]); err == nil {
		t.Skip("this user can read a file with no permissions")
	}
	return func() { mode(0o600) }
}

// A proposal that ended while the logs could not be read is recorded as ended,
// even when the same move is proposed again before they can be.
func TestFailoverAProposalThatEndedWhileUnreadIsRecordedAsEnded(t *testing.T) {
	dir := t.TempDir()
	first := evalDaemon(t, nil, dir)
	foPolicy(t, first, nil)
	over(t, first, foT0)

	restore := foUnreadable(t, dir)
	second := evalDaemon(t, first.store, dir)
	below(t, second, foT0.Add(5*time.Minute))
	over(t, second, foT0.Add(7*time.Minute))
	restore()
	over(t, second, foT0.Add(8*time.Minute))

	if got, want := foStamped(t, dir, "proposals.jsonl"), []string{"entered@0s", "left@5m0s", "entered@7m0s"}; !slices.Equal(got, want) {
		t.Errorf("proposal lines = %q, want %q", got, want)
	}
}

// An evaluation that took its time just before another one's is no clock step.
func TestFailoverASmallStepBackWritesNoExtraLine(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	below(t, d, foT0)
	d.accounts = api.NewAccountReadings()
	below(t, d, foT0.Add(-10*time.Second))

	if got, want := foStamped(t, dir, "decisions.jsonl"), []string{"hold: below@0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines = %q, want %q", got, want)
	}
}

// The limit drops old lines of a log that has not been read, and the proposal
// log still alternates once it is.
func TestFailoverDroppedProposalLinesLeaveTheLogAlternating(t *testing.T) {
	dir := t.TempDir()
	first := evalDaemon(t, nil, dir)
	foPolicy(t, first, nil)
	over(t, first, foT0)

	restore := foUnreadable(t, dir)
	second := evalDaemon(t, first.store, dir)
	// Holds first, then 1001 proposal lines, one past the limit.
	const evals = 1002
	for i := range evals {
		at := foT0.Add(time.Duration(i+1) * time.Second)
		if i%2 == 0 {
			below(t, second, at)
		} else {
			over(t, second, at)
		}
	}
	restore()
	over(t, second, foT0.Add((evals+1)*time.Second))

	got := foRecords(t, dir, "proposals.jsonl")
	for i := 1; i < len(got); i++ {
		if got[i].Event == got[i-1].Event {
			t.Errorf("proposal lines %d and %d of %d are both %q", i-1, i, len(got), got[i].Event)
			break
		}
	}
}

// A restart that reads the log late does not write the unchanged decision again.
func TestFailoverAnUnchangedDecisionIsNotRepeatedAfterALateRead(t *testing.T) {
	dir := t.TempDir()
	first := evalDaemon(t, nil, dir)
	foPolicy(t, first, nil)
	below(t, first, foT0)

	restore := foUnreadable(t, dir)
	second := evalDaemon(t, first.store, dir)
	below(t, second, foT0.Add(5*time.Minute))
	restore()
	below(t, second, foT0.Add(6*time.Minute))

	if got, want := foStamped(t, dir, "decisions.jsonl"), []string{"hold: below@0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines = %q, want %q", got, want)
	}
}

// When the logs stay unreadable past the hour, the hourly line was due and is
// written.
func TestFailoverALongUnreadStretchKeepsItsDecisionLine(t *testing.T) {
	dir := t.TempDir()
	first := evalDaemon(t, nil, dir)
	foPolicy(t, first, nil)
	below(t, first, foT0)

	restore := foUnreadable(t, dir)
	second := evalDaemon(t, first.store, dir)
	below(t, second, foT0.Add(5*time.Minute))
	below(t, second, foT0.Add(61*time.Minute))
	restore()
	below(t, second, foT0.Add(62*time.Minute))

	if got, want := foStamped(t, dir, "decisions.jsonl"), []string{"hold: below@0s", "hold: below@5m0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines = %q, want %q", got, want)
	}
}

// The limit reached while a write is running keeps the line being written, once,
// and the newest ones, and the proposal log still alternates.
func TestFailoverTheLimitDuringAWriteLosesNeitherEnd(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	d.failoverEval.closeLog = func(f *os.File) error {
		once.Do(func() {
			close(entered)
			<-release
		})
		return f.Close()
	}
	foRead(t, d, "ultra-a", 95, foT0)
	foRead(t, d, "ultra-b", 10, foT0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.evaluateFailovers(foT0)
	}()
	<-entered
	const more = 1101
	for i := 1; i <= more; i++ {
		at := foT0.Add(time.Duration(i) * time.Second)
		if i%2 == 0 {
			over(t, d, at)
		} else {
			below(t, d, at)
		}
	}
	close(release)
	<-done

	got := foStamped(t, dir, "decisions.jsonl")
	if len(got) != 1000 || got[0] != "propose: failover@0s" || got[1] == got[0] || got[len(got)-1] != "hold: below@18m21s" {
		t.Errorf("decision lines = %d, first %q, last %q; want 1000 from the one being written to the newest", len(got), got[:min(2, len(got))], got[max(0, len(got)-1):])
	}
	lines := foRecords(t, dir, "proposals.jsonl")
	for i := 1; i < len(lines); i++ {
		if lines[i].Event == lines[i-1].Event {
			t.Errorf("proposal lines %d and %d of %d are both %q", i-1, i, len(lines), lines[i].Event)
			break
		}
	}
	if n := len(lines); n == 0 || n > 1000 {
		t.Errorf("proposal lines = %d, want at most the limit", n)
	}
}
