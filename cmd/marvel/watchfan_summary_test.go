package main

// The cluster-set watch frame prints the same summary the one-shot read does:
// one aligned row per cluster, a TOTAL row, and each caveat said once in words
// (operator ask I-936, marvel#1576). Before this, the frame printed a status
// line for every cluster, then a totals line for each, in a different form from
// the one-shot read, and the TOTAL was left for the reader to add up.
//
// The fixtures use cluster names alpha, beta and gamma and a fixed clock; they
// touch no daemon and no broker.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// summaryFixture is a watch on three clusters. alpha and beta answered with two
// sessions each; gamma has not answered. height 0 means no cut.
func summaryFixture(t *testing.T, height int, edit func(states []*fanState)) string {
	t.Helper()
	withRateClock(t)
	setWidth(t, 120)
	cols, explicit, err := loadSessionColumnsSel("")
	if err != nil {
		t.Fatal(err)
	}
	ws := newWatchState(cols)
	ws.explicit = explicit
	ws.height = height
	cfg := fanWatchConfig{interval: 2 * time.Second, keyOf: func(c, fp string) string { return c }}
	var states []*fanState
	for _, c := range []string{"alpha", "beta", "gamma"} {
		var rows []api.Session
		for i := 0; i < 2; i++ {
			s := sampled(fmt.Sprintf("builder-%d", i), api.SessionRunning, 12, 300<<20)
			s.Cluster = c
			rows = append(rows, s)
		}
		states = append(states, &fanState{
			fanWatchCluster: fanWatchCluster{name: c},
			rec:             clusterRecord{Cluster: c, Outcome: outcomeAnswered},
			rows:            rows, asOf: rateNow, have: true, fetched: true,
		})
	}
	states[2].rows, states[2].have, states[2].failed = nil, false, true
	states[2].rec = clusterRecord{Cluster: "gamma", Outcome: outcomeNoAnswer, Cause: "no answer in time"}
	if edit != nil {
		edit(states)
	}
	return renderFanFrame(ws, cfg, states, rateNow)
}

func TestTheWatchFrameDrawsTheSummaryTableWithATotalRow(t *testing.T) {
	frame := summaryFixture(t, 0, nil)
	for _, want := range []string{
		"CLUSTER  SESSIONS",
		"alpha ",
		"beta ",
		"TOTAL ",
		"gamma did not answer (no answer in time), so it has no row and its sessions are not in TOTAL.",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("the frame lacks %q:\n%s", want, frame)
		}
	}
	// TOTAL is the sum over the clusters that answered: four sessions.
	var total string
	for _, l := range strings.Split(frame, "\n") {
		if strings.HasPrefix(l, "TOTAL") {
			total = l
		}
	}
	if f := strings.Fields(total); len(f) < 2 || f[1] != "4" {
		t.Errorf("the TOTAL row must count the 4 sessions of the answering clusters: %q", total)
	}
	// The status lines and the per-cluster totals lines of the old frame are gone.
	for _, gone := range []string{"cluster alpha:", "cluster beta:", "cluster gamma:", "totals alpha", "totals beta"} {
		if strings.Contains(frame, gone) {
			t.Errorf("the frame still carries the old line %q:\n%s", gone, frame)
		}
	}
	// What each column counts is said by the one-shot read, not on every frame.
	if strings.Contains(frame, "output tokens each session has produced") {
		t.Errorf("the per-column legend belongs to the one-shot read, not the watch frame:\n%s", frame)
	}
}

// The time the data was read is shown once when the answering clusters agree,
// not once per cluster.
func TestTheWatchFrameShowsTheAsOfTimeOnceWhenTheClustersAgree(t *testing.T) {
	frame := summaryFixture(t, 0, nil)
	if n := strings.Count(frame, "as of 12:00:00"); n != 1 {
		t.Errorf("the as-of time must appear once, appeared %d times:\n%s", n, frame)
	}
}

// A cluster that failed but holds rows from an earlier read keeps its row and its
// rows in the table, and the frame says in words that the row is old.
func TestAHeldClusterKeepsItsRowAndSaysItsRowIsOld(t *testing.T) {
	frame := summaryFixture(t, 0, func(states []*fanState) {
		a := states[0]
		a.failed = true
		a.asOf = rateNow.Add(-90 * time.Second)
		a.rec = clusterRecord{Cluster: "alpha", Outcome: outcomeNoAnswer, Cause: "no answer in time"}
	})
	if !strings.Contains(frame, "alpha is not answering") || !strings.Contains(frame, "11:58:30") {
		t.Errorf("the frame must say alpha is not answering and give the time of its row:\n%s", frame)
	}
	var row string
	for _, l := range strings.Split(frame, "\n") {
		if strings.HasPrefix(l, "alpha ") && row == "" {
			row = l
		}
	}
	if f := strings.Fields(row); len(f) < 2 || f[1] != "2" {
		t.Errorf("alpha keeps its row with its 2 held sessions: %q", row)
	}
	if strings.Contains(frame, "as of 12:00:00") {
		t.Errorf("clusters no longer agree, so no single as-of time is shown:\n%s", frame)
	}
}

// A cluster still waiting for its first answer is named once, in words.
func TestAClusterWaitingForItsFirstAnswerIsNamed(t *testing.T) {
	frame := summaryFixture(t, 0, func(states []*fanState) {
		g := states[2]
		g.fetched, g.failed = false, false
		g.rec = clusterRecord{Cluster: "gamma"}
	})
	if !strings.Contains(frame, "gamma is waiting for its first answer") {
		t.Errorf("the frame must name the cluster that has not answered yet:\n%s", frame)
	}
	if strings.Contains(frame, "gamma did not answer") {
		t.Errorf("a cluster that has not been heard from yet did not fail:\n%s", frame)
	}
}

// The summary counts against the height of the screen (marvel#1600): a frame
// cut to a short screen still fits it.
func TestTheSummaryCountsAgainstTheWatchHeight(t *testing.T) {
	const h = 14
	frame := summaryFixture(t, h, nil)
	if got := physicalRows(frame, 120); got > h {
		t.Errorf("the frame takes %d physical rows on a 120x%d terminal:\n%s", got, h, frame)
	}
}
