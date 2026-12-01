package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The totals block of the watch across clusters: docs/design/cluster-rollup-header.md,
// section 2.5, 2.8, 2.9 and ticket T4 (aae-orc-onecx).

func anyFrame(string) bool { return true }

// summaryRow is the row a cluster has in the summary table of a frame: the
// first line whose first field is the label and whose second is a count.
func summaryRow(frame, label string) []string {
	for _, l := range strings.Split(frame, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == label && strings.Trim(f[1], "0123456789") == "" {
			return f
		}
	}
	return nil
}

func answeredBoth(r *fanRig) string {
	r.t.Helper()
	r.waitStarted("a", 1)
	r.waitStarted("b", 1)
	r.answer("a", 1, "a-one")
	r.answer("b", 1, "b-one")
	return r.frame("both clusters' rows", func(f string) bool {
		return strings.Contains(f, "a-one") && strings.Contains(f, "b-one")
	})
}

// The frame carries the summary table above the merged table, with one row per
// cluster and a TOTAL row over every session. (It replaces the totals line per
// cluster, which left the reader to add the fleet up.)
func TestTotalsInTheFanOutFrame(t *testing.T) {
	r := newFanRig(t, time.Hour, time.Hour, "a", "b")
	f := answeredBoth(r)
	for label, want := range map[string]string{"a": "1", "b": "1", "TOTAL": "2"} {
		if row := summaryRow(f, label); len(row) < 2 || row[1] != want {
			t.Errorf("the %s row = %q, want %s sessions:\n%s", label, row, want, f)
		}
	}
	head, total, table := strings.Index(f, "CLUSTER  SESSIONS"), strings.Index(f, "TOTAL"), strings.Index(f, "AGENT NAME")
	if head < 0 || table < 0 || head >= total || total >= table {
		t.Errorf("the summary should sit above the table (at %d, %d, %d):\n%s", head, total, table, f)
	}
	if strings.Contains(f, "totals a") || strings.Contains(f, "cluster a:") {
		t.Errorf("the old per-cluster lines are still drawn:\n%s", f)
	}
}

// The summary counts against the screen height, so the frame never grows past
// the terminal and the last row of the table still fits when the cursor is on
// it.
func TestWatchFanTotalsCountedAsUsed(t *testing.T) {
	const height = 14
	r := newFanRigWith(t, 200, height, time.Hour, time.Hour, []fanWatchCluster{{name: "a"}, {name: "b"}})
	r.waitStarted("a", 1)
	r.waitStarted("b", 1)
	var as, bs []string
	for i := 0; i < 10; i++ {
		as = append(as, fmt.Sprintf("a%02d", i))
		bs = append(bs, fmt.Sprintf("b%02d", i))
	}
	r.answer("a", 1, as...)
	r.answer("b", 1, bs...)
	r.frame("both clusters' rows", func(f string) bool {
		return summaryRow(f, "a") != nil && summaryRow(f, "b") != nil
	})
	var frame string
	for i := 0; i < 20; i++ { // the first press selects the first row
		r.keys <- 'j'
		frame = r.frame("a frame after a key", anyFrame)
	}
	if summaryRow(frame, "a") == nil || summaryRow(frame, "b") == nil || summaryRow(frame, "TOTAL") == nil {
		t.Errorf("the frame should carry both clusters' rows and the TOTAL:\n%s", frame)
	}
	if n := frameHeight(frame); n > height {
		t.Errorf("frame is %d lines, want at most %d:\n%s", n, height, frame)
	}
	if !strings.Contains(frame, "b09") {
		t.Errorf("the last row, under the cursor, should be on screen:\n%s", frame)
	}
	if !strings.Contains(frame, "showing rows") {
		t.Errorf("fixture: the table should be cut at height %d:\n%s", height, frame)
	}
}

// A repeat address is not polled and its rows are skipped, so it gets no row.
func TestWatchFanTotalsRepeatHasNoLine(t *testing.T) {
	r := newFanRigWith(t, 200, 0, time.Hour, time.Hour, []fanWatchCluster{{name: "a"}, {name: "b", repeatOf: "a"}})
	r.waitStarted("a", 1)
	r.answer("a", 1, "a-one")
	f := r.frame("a's rows", contains("a-one"))
	if summaryRow(f, "a") == nil || summaryRow(f, "b") != nil {
		t.Errorf("want cluster a's row and none for the repeat address b:\n%s", f)
	}
}

// A cluster that failed after a good read keeps its row and its held rows, and
// a note says when that read was; a cluster that answered says nothing of the
// kind; the next good poll drops the note.
func TestWatchFanTotalsHeldClusterCarriesAsOf(t *testing.T) {
	r := newFanRig(t, time.Hour, time.Hour, "a", "b")
	r.setNow(watchT0.Add(time.Second))
	answeredBoth(r)

	r.setNow(watchT0.Add(5 * time.Second))
	r.tick()
	r.waitStarted("a", 2)
	r.waitStarted("b", 2)
	r.gate(fanKey{"a", 2}) <- fanFetch{rec: clusterRecord{Cluster: "a", Outcome: outcomeUnreachable, Cause: "connection refused"}}
	r.answer("b", 2, "b-one")
	f := r.frame("a held and b fresh", func(f string) bool {
		// Both facts: b's answer and a's failure arrive on separate goroutines.
		return strings.Contains(f, "a is not answering (unreachable: connection refused); its row is from 12:00:01.") &&
			strings.Contains(f, "Data as of: b 12:00:05.")
	})
	if row := summaryRow(f, "a"); len(row) < 2 || row[1] != "1" {
		t.Errorf("held cluster a keeps its row with its held session, got %q:\n%s", row, f)
	}
	if strings.Contains(f, "b is not answering") {
		t.Errorf("fresh cluster b must not be called old:\n%s", f)
	}
	if !strings.Contains(f, "Data as of: b 12:00:05.") {
		t.Errorf("the fresh cluster says when it was read:\n%s", f)
	}

	r.setNow(watchT0.Add(9 * time.Second))
	r.tick()
	r.waitStarted("a", 3)
	r.waitStarted("b", 3)
	r.answer("a", 3, "a-one")
	r.answer("b", 3, "b-one")
	f = r.frame("a answering again", func(f string) bool {
		return strings.Contains(f, "data as of 12:00:09")
	})
	if strings.Contains(f, "is not answering") {
		t.Errorf("a good poll should drop the note, got:\n%s", f)
	}
}

// On the default view the fit draws columns the operator never listed, and the
// summary carries a column for each summable one the table drew and none for a
// column the width dropped (design section 2.1; the T1 defect).
func TestWatchFanTotalsCarryTheDrawnColumns(t *testing.T) {
	keepBlankColumns(t)
	for _, c := range []struct {
		width int
		drawn []string
		not   []string
	}{
		{120, []string{"TOUT", "RATE"}, []string{"mCPU", "RSS"}},
		{200, []string{"mCPU", "RSS", "TOUT", "RATE"}, nil},
	} {
		r := newFanRigWith(t, c.width, 0, time.Hour, time.Hour, []fanWatchCluster{{name: "a"}, {name: "b"}})
		f := answeredBoth(r)
		table := frameLineHolding(f, "AGENT NAME")
		head := frameLineHolding(f, "CLUSTER  SESSIONS")
		if head == "" || table == "" {
			t.Errorf("width %d: the summary header and the table should both print:\n%s", c.width, f)
			continue
		}
		for _, h := range c.drawn {
			if !strings.Contains(table, h) {
				t.Errorf("width %d: fixture: the table should draw %s:\n%s", c.width, h, table)
			}
			if !strings.Contains(head, h) {
				t.Errorf("width %d: the table draws %s but the summary has no column for it:\n%s", c.width, h, head)
			}
		}
		for _, h := range c.not {
			if strings.Contains(table, h) || strings.Contains(head, h) {
				t.Errorf("width %d: %s is not drawn, so the summary must not carry it:\ntable: %s\nsummary: %s", c.width, h, table, head)
			}
		}
	}
}

// sameDaemon makes every cluster of the rig read as one daemon.
func sameDaemon(cfg *fanWatchConfig) {
	cfg.keyOf = func(string, string) string { return "one-daemon" }
}

// answerOf releases a cluster's first fetch with the rows named, the outcome given and the one
// daemon stamp the same-daemon fold needs.
func (r *fanRig) answerOf(c string, outcome outcome, names ...string) {
	var rows []api.Session
	for _, n := range names {
		rows = append(rows, api.Session{Name: n, Workspace: "ws", Team: "squad", Role: "worker", State: api.SessionRunning})
	}
	cnt := len(rows)
	r.gate(fanKey{c, 1}) <- fanFetch{
		rec:         clusterRecord{Cluster: c, Outcome: outcome, Sessions: &cnt},
		rows:        rows,
		fingerprint: "fp",
		stamp:       daemonStamp{PID: 4242, StartedAt: watchT0},
		stampOK:     true,
	}
}

// Two names that reach one daemon are one load: the member gets no row, its
// kept rows count on the leader's row, and a note names it.
func TestWatchFanTotalsFoldSameDaemon(t *testing.T) {
	r := newFanRigWith(t, 200, 0, time.Hour, time.Hour, []fanWatchCluster{{name: "a"}, {name: "b"}}, sameDaemon)
	r.waitStarted("a", 1)
	r.waitStarted("b", 1)
	r.answerOf("a", outcomeAnswered, "a-one", "shared")
	r.answerOf("b", outcomeAnswered, "shared", "b-only")
	f := r.frame("both clusters answered and folded", func(f string) bool {
		return strings.Contains(f, "b is the same daemon as a") && strings.Contains(f, "b-only")
	})
	if a := summaryRow(f, "a"); len(a) < 2 || a[1] != "3" {
		t.Errorf("the leader's row = %q, want 3 sessions:\n%s", a, f)
	}
	if b := summaryRow(f, "b"); b != nil {
		t.Errorf("the folded member gets no row, got %q:\n%s", b, f)
	}
	if !strings.Contains(f, "its sessions count on the a row.") {
		t.Errorf("the note should say where the member's sessions count:\n%s", f)
	}
}

// A starting cluster may not have returned every row, so a note says so; and a
// starting member folded into an answered leader marks the leader, the mark
// taken from the fold's own marker because the fold overwrites the member's
// outcome.
func TestWatchFanTotalsStartingMarked(t *testing.T) {
	r := newFanRigWith(t, 200, 0, time.Hour, time.Hour, []fanWatchCluster{{name: "a"}, {name: "b"}, {name: "c"}}, func(cfg *fanWatchConfig) {
		cfg.keyOf = func(c, _ string) string {
			if c == "c" {
				return ""
			}
			return "one-daemon"
		}
	})
	r.waitStarted("a", 1)
	r.waitStarted("b", 1)
	r.waitStarted("c", 1)
	r.answerOf("a", outcomeAnswered, "a-one")
	r.answerOf("b", outcomeStarting, "b-only")
	r.answerOf("c", outcomeStarting, "c-one")
	f := r.frame("all three read", func(f string) bool {
		return strings.Contains(f, "b is the same daemon as a") && strings.Contains(f, "c-one")
	})
	if !strings.Contains(f, "a and c were still starting, so their figures may be low.") {
		t.Errorf("the leader a (through its starting member b) and cluster c should both be named as starting:\n%s", f)
	}
}

// TOTAL covers every session of every cluster that answered, whether or not the
// table is cut, and the summary that is counted in the height is the summary
// drawn. A table that is not cut says nothing about rows shown.
func TestWatchFanTotalsCoverEveryRowWhenTheTableIsCut(t *testing.T) {
	const height = 14
	fill := func(r *fanRig) {
		r.waitStarted("a", 1)
		r.waitStarted("b", 1)
		var as, bs []string
		for i := 0; i < 10; i++ {
			as = append(as, fmt.Sprintf("a%02d", i))
		}
		for i := 0; i < 6; i++ {
			bs = append(bs, fmt.Sprintf("b%02d", i))
		}
		r.answer("a", 1, as...)
		r.answer("b", 1, bs...)
	}
	both := func(f string) bool { return summaryRow(f, "a") != nil && summaryRow(f, "b") != nil }

	cut := newFanRigWith(t, 200, height, time.Hour, time.Hour, []fanWatchCluster{{name: "a"}, {name: "b"}})
	fill(cut)
	f := cut.frame("both clusters' rows", both)
	for label, want := range map[string]string{"a": "10", "b": "6", "TOTAL": "16"} {
		if row := summaryRow(f, label); len(row) < 2 || row[1] != want {
			t.Errorf("the %s row = %q, want %s sessions even though the table is cut:\n%s", label, row, want, f)
		}
	}
	if n := frameHeight(f); n > height {
		t.Errorf("frame is %d lines, want at most %d:\n%s", n, height, f)
	}
	if !strings.Contains(f, "showing rows") {
		t.Errorf("fixture: the table should be cut at height %d:\n%s", height, f)
	}

	whole := newFanRigWith(t, 200, 0, time.Hour, time.Hour, []fanWatchCluster{{name: "a"}, {name: "b"}})
	fill(whole)
	f = whole.frame("both clusters' rows", both)
	if strings.Contains(f, "showing rows") {
		t.Errorf("a table that is not cut says nothing about rows shown:\n%s", f)
	}
}

// A cluster whose fetch is past the stale interval holds its last good rows, so
// a note carries that read's time, as a failed cluster's does; its answer drops
// the note.
func TestWatchFanTotalsLateClusterCarriesAsOf(t *testing.T) {
	r := newFanRig(t, 10*time.Millisecond, time.Hour, "a", "b")
	r.waitStarted("a", 1)
	r.waitStarted("b", 1)
	r.setNow(watchT0.Add(time.Second))
	r.answer("a", 1, "a-one")
	r.answer("b", 1, "b-one")
	r.frame("both clusters' rows", func(f string) bool {
		return strings.Contains(f, "a-one") && strings.Contains(f, "b-one")
	})

	r.setNow(watchT0.Add(11 * time.Second))
	r.tick()
	r.waitStarted("a", 2)
	r.waitStarted("b", 2)
	r.answer("b", 2, "b-one")
	var sawStale, sawResult bool
	r.waitEvent("a's stale mark and b's second result", func(e fanEvent) bool {
		sawStale = sawStale || (e.Kind == "stale" && e.Cluster == "a" && e.Applied)
		sawResult = sawResult || (e.Kind == "result" && e.Cluster == "b" && e.Seq == 2 && e.Applied)
		return sawStale && sawResult
	})
	f := r.redraw()
	if !strings.Contains(f, "a is not answering; its row is from 12:00:01.") {
		t.Errorf("late cluster a should say its row is from 12:00:01:\n%s", f)
	}
	if strings.Contains(f, "b is not answering") {
		t.Errorf("answering cluster b must not be called old:\n%s", f)
	}

	r.answer("a", 2, "a-one")
	f = r.frame("a answering again", contains("data as of 12:00:11"))
	if strings.Contains(f, "is not answering") {
		t.Errorf("an answer should drop the note, got:\n%s", f)
	}
}
