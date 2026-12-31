package daemon

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// What the failover logs do on a disk that is slow, fails or cannot be read
// (aae-orc-p7tmr, 5tpgu, 6qj42, 62kzy, 5wsvf).

func foStamped(t *testing.T, dir, file string) []string {
	t.Helper()
	var out []string
	for _, r := range foRecords(t, dir, file) {
		what := r.Event
		if what == "" {
			what = r.Decision
		}
		out = append(out, what+"@"+r.At.Sub(foT0).String())
	}
	return out
}

// within reports whether f returns before the deadline.
func within(f func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
		return true
	case <-time.After(2 * time.Second):
		return false
	}
}

// A log write that hangs holds up neither get failovers nor the next
// evaluation, and the lines still land in order.
func TestFailoverASlowLogWriteDoesNotBlockReadersOrEvaluations(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	entered, release := make(chan struct{}, 16), make(chan struct{})
	d.failoverEval.closeLog = func(f *os.File) error {
		entered <- struct{}{}
		<-release
		return f.Close()
	}
	foRead(t, d, "ultra-a", 95, foT0)
	foRead(t, d, "ultra-b", 10, foT0)
	first := make(chan struct{})
	go func() {
		defer close(first)
		d.evaluateFailovers(foT0)
	}()
	<-entered

	if !within(func() { d.failoverViews() }) {
		t.Error("get failovers waited on a log write that had not finished")
	}
	foRead(t, d, "ultra-a", 40, foT0.Add(time.Minute))
	second := make(chan struct{})
	go func() {
		defer close(second)
		d.evaluateFailovers(foT0.Add(time.Minute))
	}()
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Error("the next evaluation waited on a log write that had not finished")
	}

	close(release)
	<-first
	<-second
	if got, want := foStamped(t, dir, "decisions.jsonl"), []string{"propose: failover@0s", "hold: below@1m0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines = %q, want %q", got, want)
	}
	if got, want := foStamped(t, dir, "proposals.jsonl"), []string{"entered@0s", "left@1m0s"}; !slices.Equal(got, want) {
		t.Errorf("proposal lines = %q, want %q", got, want)
	}
}

// A close that fails after the write succeeded leaves the line in the file, so
// it is not written again.
func TestFailoverACloseErrorDoesNotWriteTheLineTwice(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	d.failoverEval.closeLog = func(f *os.File) error {
		return errors.Join(f.Close(), errors.New("close failed"))
	}
	over(t, d, foT0)
	below(t, d, foT0.Add(time.Minute))
	below(t, d, foT0.Add(2*time.Minute))

	if got, want := foStamped(t, dir, "decisions.jsonl"), []string{"propose: failover@0s", "hold: below@1m0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines = %q, want %q", got, want)
	}
	if got, want := foStamped(t, dir, "proposals.jsonl"), []string{"entered@0s", "left@1m0s"}; !slices.Equal(got, want) {
		t.Errorf("proposal lines = %q, want %q", got, want)
	}
}

// Lines owed to a log that cannot be written are kept up to a limit of 1000 per
// log. The oldest are dropped, and the daemon log says how many.
func TestFailoverOwedLinesHaveALimit(t *testing.T) {
	var said bytes.Buffer
	log.SetOutput(&said)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	blocker := filepath.Join(dir, "demo", "alpha-off-ultra")
	if err := os.MkdirAll(filepath.Dir(blocker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const changes = 1100
	for i := range changes {
		at := foT0.Add(time.Duration(i) * time.Second)
		if i%2 == 0 {
			over(t, d, at)
		} else {
			below(t, d, at)
		}
	}
	var owed int
	for _, v := range d.failoverViews() {
		owed += v.OwedLines
	}
	if owed > 2000 {
		t.Errorf("owed lines = %d, want at most 1000 for each of the two logs", owed)
	}
	if !strings.Contains(said.String(), "dropped 100 ") {
		t.Error("the daemon log never says that 100 owed lines were dropped")
	}
	if err := os.Rename(blocker, blocker+".aside"); err != nil {
		t.Fatal(err)
	}
	below(t, d, foT0.Add(changes*time.Second))
	got := foStamped(t, dir, "decisions.jsonl")
	if len(got) == 0 || got[len(got)-1] != "hold: below@18m19s" {
		t.Errorf("newest written decision of %d = %q, want the last change, at 18m19s", len(got), got[max(0, len(got)-1):])
	}
}

// With the clock set back, the hourly repeat does not wait for it to catch up.
func TestFailoverAClockSetBackDoesNotStopTheHourlyRepeat(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	below(t, d, foT0)
	// A new readings store: one refuses a reading older than the one it holds.
	d.accounts = api.NewAccountReadings()
	below(t, d, foT0.Add(-3*time.Hour))
	below(t, d, foT0.Add(-3*time.Hour+time.Minute))

	if got, want := foStamped(t, dir, "decisions.jsonl"), []string{"hold: below@0s", "hold: below@-3h0m0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines = %q, want %q", got, want)
	}
}

// A log that cannot be read when first looked at is read again later: the older
// changes come back and the open proposal is not entered a second time.
func TestFailoverAnUnreadableLogIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	first := evalDaemon(t, nil, dir)
	foPolicy(t, first, nil)
	below(t, first, foT0)
	over(t, first, foT0.Add(time.Minute))
	logs := []string{
		filepath.Join(dir, "demo", "alpha-off-ultra", "decisions.jsonl"),
		filepath.Join(dir, "demo", "alpha-off-ultra", "proposals.jsonl"),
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

	second := evalDaemon(t, first.store, dir)
	over(t, second, foT0.Add(2*time.Minute))
	// The evaluator still decides and proposes; only the logs wait.
	if v := foView(t, second); v.Decision != "propose: failover" {
		t.Errorf("decision while the logs cannot be read = %q, want a proposal", v.Decision)
	}
	if n := len(failoverEvents(second, events.KindFailoverProposed)); n != 1 {
		t.Errorf("failover.proposed events while the logs cannot be read = %d, want 1", n)
	}
	mode(0o600)
	over(t, second, foT0.Add(3*time.Minute))

	if got, want := foStamped(t, dir, "proposals.jsonl"), []string{"entered@1m0s"}; !slices.Equal(got, want) {
		t.Errorf("proposal lines = %q, want %q", got, want)
	}
	if v := foView(t, second); !v.ProposedSince.Equal(foT0.Add(time.Minute)) {
		t.Errorf("proposed since %v, want the time the log holds, %v", v.ProposedSince, foT0.Add(time.Minute))
	}
	got, err := second.describeFailover(foKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Recent) == 0 || got.Recent[0].Decision != "hold: below" {
		t.Errorf("recent decisions = %+v, want the older change first", got.Recent)
	}
}
