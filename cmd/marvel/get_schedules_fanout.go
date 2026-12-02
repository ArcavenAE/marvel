package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
)

// get schedules across a cluster set (aae-orc-j58qn, the schedules slice). It
// reads every named cluster in parallel under the same timer as get sessions,
// with the same outcome set and exit codes. Each cluster gets rows in one
// merged table, led by a CLUSTER column. A cluster that gave no rows gets one
// row that holds its name and how its read ended, so a missing cluster shows
// in the table and not only on stderr.

// scheduleResource is the resource type a schedules fan-out asks each cluster
// for.
const scheduleResource = "schedules"

// readClusterSchedules reads one cluster's schedules under the timer.
func readClusterSchedules(t clusterTarget, params json.RawMessage, timer time.Duration) (clusterRecord, []api.ScheduleRow) {
	rec, resp, _, _ := callClusterGet(t, params, timer)
	if resp == nil {
		return rec, nil
	}
	rows := []api.ScheduleRow{}
	if err := json.Unmarshal(resp.Result, &rows); err != nil {
		rec.Outcome, rec.Cause = outcomeBadReply, "the reply did not parse as a list of schedules"
		finishRecord(&rec)
		return rec, nil
	}
	rec.Outcome = outcomeAnswered
	if resp.Starting {
		rec.Outcome = outcomeStarting
	}
	rec.Cause = fmt.Sprintf("%d scheduled roles", len(rows))
	rec.AsOf = time.Now().UTC().Format(time.RFC3339)
	rec.Next = nextStep(rec.Outcome)
	return rec, rows
}

// collectFanOutSchedules resolves every named cluster from its own config
// entry, then reads them all in parallel. A name that resolves to nothing is an
// error before any dial. Results come back in the order of names. A name that
// shares an address with an earlier one is not dialled again and reads
// same_daemon when the first answered; two addresses that reach one daemon are
// not merged, as get sessions merges them.
func collectFanOutSchedules(names []string) ([]clusterRecord, [][]api.ScheduleRow, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("the client config is unreadable: %w", err)
	}
	targets := make([]clusterTarget, 0, len(names))
	for _, n := range names {
		t, err := resolveCluster(cfg, n)
		if err != nil {
			return nil, nil, err
		}
		targets = append(targets, t)
	}
	params, err := json.Marshal(getRequest(scheduleResource, false))
	if err != nil {
		return nil, nil, err
	}
	records := make([]clusterRecord, len(targets))
	rowSets := make([][]api.ScheduleRow, len(targets))
	timer := fanOutTimeout
	firstAt := firstAddress(targets)
	var wg sync.WaitGroup
	for i, t := range targets {
		if firstAt[i] != i {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			records[i], rowSets[i] = readClusterSchedules(t, params, timer)
		}()
	}
	wg.Wait()
	for i, t := range targets {
		if firstAt[i] != i {
			records[i] = recordForRepeatedAddress(t.Name, records[firstAt[i]])
		}
	}
	return records, rowSets, nil
}

// runFanOutSchedules is `get schedules` across a cluster set. The refusals are
// the ones get vitals gives, raised before any dial.
func runFanOutSchedules(cmd *cobra.Command, names []string, format string, hasOutput bool, columns string, load bool) error {
	if err := fanOutRefusals(); err != nil {
		return err
	}
	switch {
	case load:
		return errors.New("--load applies to get teams only")
	case columns != "":
		return errors.New("--columns applies to get sessions only")
	case hasOutput:
		if err := checkGetOutput(scheduleResource, format); err != nil {
			return err
		}
		return errors.New("-o is not built for get schedules across clusters")
	}
	records, rowSets, err := collectFanOutSchedules(names)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprint(cmd.OutOrStdout(), renderFanOutScheduleTable(records, rowSets, time.Now())); err != nil {
		return err
	}
	// The table leads; the status line of every cluster that did not answer
	// follows it on stderr, as get sessions prints it.
	for _, r := range records {
		if r.Outcome != outcomeAnswered {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), r.statusLine())
		}
	}
	return fanOutExitError(cmd, records)
}

// renderFanOutScheduleTable is the merged table. Its last column, READ, is how
// the cluster's read ended; it is not the OUTCOME column, which is the last
// run of a scheduled role. A cluster with no scheduled roles, or none that
// answered, has one row with dashes in the role cells.
func renderFanOutScheduleTable(records []clusterRecord, rowSets [][]api.ScheduleRow, now time.Time) string {
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	header := append(append([]string{"CLUSTER"}, scheduleHeader...), "READ")
	_, _ = fmt.Fprintln(w, strings.Join(header, "\t"))
	for i, rec := range records {
		if len(rowSets[i]) == 0 {
			cells := []string{rec.Cluster}
			for range scheduleHeader {
				cells = append(cells, "-")
			}
			_, _ = fmt.Fprintln(w, strings.Join(append(cells, string(rec.Outcome)), "\t"))
			continue
		}
		for _, r := range rowSets[i] {
			cells := []string{rec.Cluster}
			// The cells come from another daemon, so each is drawn as get
			// sessions draws a remote name: control and bidi characters
			// become U+FFFD.
			for _, c := range scheduleCells(r, now) {
				cells = append(cells, drawn(c))
			}
			_, _ = fmt.Fprintln(w, strings.Join(append(cells, string(rec.Outcome)), "\t"))
		}
	}
	_ = w.Flush()
	return buf.String()
}
