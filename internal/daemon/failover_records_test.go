package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
)

// The decision and proposal logs are what a week of dry run is judged from
// (aae-orc-s4gir), so they may not lose a line or show an unevaluated stretch
// as a decision that held.

// foRecords parses every line of a log that is one record.
func foRecords(t *testing.T, dir, file string) []api.FailoverRecord {
	t.Helper()
	var out []api.FailoverRecord
	for _, l := range foLines(t, dir, file) {
		var r api.FailoverRecord
		if json.Unmarshal([]byte(l), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

func foDecisions(t *testing.T, dir string) string {
	t.Helper()
	var out []string
	for _, r := range foRecords(t, dir, "decisions.jsonl") {
		out = append(out, r.Decision)
	}
	return strings.Join(out, "|")
}

// below puts the primary under the bar, then evaluates.
func below(t *testing.T, d *Daemon, at time.Time) {
	t.Helper()
	foRead(t, d, "ultra-a", 40, at)
	d.evaluateFailovers(at)
}

// A line that could not be written is owed: it is written, in order, at a later
// evaluation, and nothing is said twice for it.
func TestFailoverALineThatCannotBeWrittenIsWrittenLaterInOrder(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	// A plain file where the policy's directory belongs fails every write.
	blocker := filepath.Join(dir, "demo", "alpha-off-ultra")
	if err := os.MkdirAll(filepath.Dir(blocker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	over(t, d, foT0)
	below(t, d, foT0.Add(time.Minute))
	if err := os.Rename(blocker, blocker+".aside"); err != nil {
		t.Fatal(err)
	}
	below(t, d, foT0.Add(2*time.Minute))
	// Once more: a line that was owed is written once.
	below(t, d, foT0.Add(3*time.Minute))

	var decisions []string
	for _, r := range foRecords(t, dir, "decisions.jsonl") {
		decisions = append(decisions, r.Decision+"@"+r.At.Sub(foT0).String())
	}
	if want := []string{"propose: failover@0s", "hold: below@1m0s"}; !slices.Equal(decisions, want) {
		t.Errorf("recorded decisions = %q, want %q", decisions, want)
	}
	var got []string
	for _, r := range foRecords(t, dir, "proposals.jsonl") {
		got = append(got, r.Event+"@"+r.At.Sub(foT0).String())
	}
	if want := []string{"entered@0s", "left@1m0s"}; !slices.Equal(got, want) {
		t.Errorf("proposal log = %q, want %q", got, want)
	}
	if n := len(failoverEvents(d, events.KindFailoverProposed)); n != 1 {
		t.Errorf("failover.proposed events = %d, want 1: a retried write says nothing", n)
	}
	if n := len(failoverEvents(d, events.KindFailoverProposalEnded)); n != 1 {
		t.Errorf("proposal-ended events = %d, want 1: a retried write says nothing", n)
	}
}

// A write cut short leaves a line with no newline. The next record goes on a
// line of its own.
func TestFailoverATornLastLineDoesNotTakeTheNextRecord(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	over(t, d, foT0)
	for _, file := range []string{"decisions.jsonl", "proposals.jsonl"} {
		f, err := os.OpenFile(filepath.Join(dir, "demo", "alpha-off-ultra", file), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"at":"2026`); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	below(t, d, foT0.Add(time.Minute))

	if got, want := foDecisions(t, dir), "propose: failover|hold: below"; got != want {
		t.Errorf("readable decisions = %q, want %q", got, want)
	}
	if got := foRecords(t, dir, "proposals.jsonl"); len(got) != 2 || got[1].Event != "left" {
		t.Errorf("readable proposal log = %+v, want entered then left", got)
	}
}

// Disabling a policy is recorded once, and enabling it again records the
// decision even when it is the one from before.
func TestFailoverDisableAndEnableAreRecorded(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	over(t, d, foT0)
	foPolicy(t, d, func(p *api.Failover) { p.Enabled = false })
	d.evaluateFailovers(foT0.Add(time.Minute))
	d.evaluateFailovers(foT0.Add(2 * time.Minute))
	foPolicy(t, d, nil)
	over(t, d, foT0.Add(3*time.Minute))

	if got, want := foDecisions(t, dir), "propose: failover|disabled|propose: failover"; got != want {
		t.Errorf("recorded decisions = %q, want %q", got, want)
	}
}

// An unchanged decision is written again when its last line is over an hour
// old, so that a longer gap means no evaluation.
func TestFailoverAnUnchangedDecisionIsWrittenAgainAfterAnHour(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	for _, after := range []time.Duration{0, time.Hour, time.Hour + time.Minute, time.Hour + 2*time.Minute} {
		below(t, d, foT0.Add(after))
	}
	var got []string
	for _, r := range foRecords(t, dir, "decisions.jsonl") {
		got = append(got, r.At.Sub(foT0).String())
	}
	if want := []string{"0s", "1h1m0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines at %q, want %q", got, want)
	}
}

// The hour is counted from the last line in the log, across a restart too.
func TestFailoverAnUnchangedDecisionIsWrittenAgainAfterARestart(t *testing.T) {
	dir := t.TempDir()
	first := evalDaemon(t, nil, dir)
	foPolicy(t, first, nil)
	below(t, first, foT0)

	second := evalDaemon(t, first.store, dir)
	below(t, second, foT0.Add(time.Hour+time.Minute))
	var got []string
	for _, r := range foRecords(t, dir, "decisions.jsonl") {
		got = append(got, r.At.Sub(foT0).String())
	}
	if want := []string{"0s", "1h1m0s"}; !slices.Equal(got, want) {
		t.Errorf("decision lines at %q, want %q", got, want)
	}
}

// The same decision for another reason is a change.
func TestFailoverANewReasonUnderTheSameDecisionIsRecorded(t *testing.T) {
	dir := t.TempDir()
	d := evalDaemon(t, nil, dir)
	foPolicy(t, d, nil)
	// Too old at first.
	foRead(t, d, "ultra-a", 40, foT0.Add(-20*time.Minute))
	d.evaluateFailovers(foT0)
	// Then a newer one whose window has reset since it was taken.
	var key api.AccountKey
	for _, a := range d.store.ListAccounts() {
		if a.Name == "ultra-a" {
			key = a.AccountKey()
		}
	}
	pct, at := 40.0, foT0.Add(30*time.Second)
	w := api.AccountWindow{Name: "seven_day", UsedPercent: &pct, ResetsAt: foT0.Add(time.Minute)}
	if !d.accounts.RecordObserved(key, []api.AccountWindow{w}, "demo/seat", at, at) {
		t.Fatal("reading was not stored")
	}
	d.evaluateFailovers(foT0.Add(2 * time.Minute))

	var got []string
	for _, r := range foRecords(t, dir, "decisions.jsonl") {
		got = append(got, r.Decision+": "+r.Detail)
	}
	want := []string{
		"hold: stale: the reading of ultra-a is too old",
		"hold: stale: the seven_day window of ultra-a reset after the reading",
	}
	if !slices.Equal(got, want) {
		t.Errorf("recorded decisions = %q, want %q", got, want)
	}
}
