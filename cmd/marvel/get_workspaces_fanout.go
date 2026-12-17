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

// get workspaces across a cluster set (aae-orc-j58qn, the workspaces slice). It
// reads every named cluster in parallel under the same timer as get sessions,
// with the same outcome set and exit codes. Each cluster gets rows in one
// merged table, led by a CLUSTER column and ended by a READ column. A cluster
// that gave no rows gets one row that holds its name and how its read ended, so
// a missing cluster shows in the table and not only on stderr.

// workspaceResource is the resource type a workspaces fan-out asks each cluster
// for, the one a single-cluster get workspaces asks for.
const workspaceResource = "workspaces"

// workspaceHeader is the get workspaces header, one cell per column of
// workspaceCells.
var workspaceHeader = []string{"NAME", "AGE"}

// workspaceCells is one workspace's row of the table: its name and the time it
// was created, to the minute, or "unknown" when it carries none.
func workspaceCells(ws api.Workspace) []string {
	age := "unknown"
	if !ws.CreatedAt.IsZero() {
		age = ws.CreatedAt.Format("2006-01-02 15:04")
	}
	return []string{ws.Name, age}
}

// readClusterWorkspaces reads one cluster's workspaces under the timer.
func readClusterWorkspaces(t clusterTarget, params json.RawMessage, timer time.Duration) (clusterRecord, []api.Workspace) {
	rec, resp, _, _ := callClusterGet(t, params, timer)
	if resp == nil {
		return rec, nil
	}
	rows := []api.Workspace{}
	if err := json.Unmarshal(resp.Result, &rows); err != nil {
		rec.Outcome, rec.Cause = outcomeBadReply, "the reply did not parse as a list of workspaces"
		finishRecord(&rec)
		return rec, nil
	}
	rec.Outcome = outcomeAnswered
	if resp.Starting {
		rec.Outcome = outcomeStarting
	}
	rec.Cause = fmt.Sprintf("%d workspaces", len(rows))
	rec.AsOf = time.Now().UTC().Format(time.RFC3339)
	rec.Next = nextStep(rec.Outcome)
	return rec, rows
}

// collectFanOutWorkspaces resolves every named cluster from its own config
// entry, then reads them all in parallel. A name that resolves to nothing is an
// error before any dial. Results come back in the order of names. A name that
// shares an address with an earlier one is not dialled again and reads
// same_daemon when the first answered; two addresses that reach one daemon are
// not merged, as get sessions merges them.
func collectFanOutWorkspaces(names []string) ([]clusterRecord, [][]api.Workspace, error) {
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
	params, err := json.Marshal(getRequest(workspaceResource, false))
	if err != nil {
		return nil, nil, err
	}
	records := make([]clusterRecord, len(targets))
	wsSets := make([][]api.Workspace, len(targets))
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
			records[i], wsSets[i] = readClusterWorkspaces(t, params, timer)
		}()
	}
	wg.Wait()
	for i, t := range targets {
		if firstAt[i] != i {
			records[i] = recordForRepeatedAddress(t.Name, records[firstAt[i]])
		}
	}
	return records, wsSets, nil
}

// runFanOutWorkspaces is `get workspaces` across a cluster set. The refusals are the ones
// get schedules gives, raised before any dial.
func runFanOutWorkspaces(cmd *cobra.Command, names []string, format string, hasOutput bool, columns string, load bool) error {
	if err := fanOutRefusals(); err != nil {
		return err
	}
	switch {
	case load:
		return errors.New("--load applies to get teams only")
	case columns != "":
		return errors.New("--columns applies to get sessions only")
	case hasOutput:
		if err := checkGetOutput(workspaceResource, format); err != nil {
			return err
		}
		return errors.New("-o is not built for get workspaces across clusters")
	}
	records, wsSets, err := collectFanOutWorkspaces(names)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprint(cmd.OutOrStdout(), renderFanOutWorkspaceTable(records, wsSets)); err != nil {
		return err
	}
	// The table leads; a status line follows it on stderr for each cluster
	// that did not answer.
	for _, r := range records {
		if r.Outcome != outcomeAnswered {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), r.statusLine())
		}
	}
	return fanOutExitError(cmd, records)
}

// renderFanOutWorkspaceTable is the merged table, one row per workspace. Its last column,
// READ, is how the cluster's read ended. A cluster with no workspaces to show,
// or none that answered, has one row with dashes in the workspace cells.
func renderFanOutWorkspaceTable(records []clusterRecord, wsSets [][]api.Workspace) string {
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	header := append(append([]string{"CLUSTER"}, workspaceHeader...), "READ")
	_, _ = fmt.Fprintln(w, strings.Join(header, "\t"))
	for i, rec := range records {
		wrote := false
		for _, ws := range wsSets[i] {
			cells := []string{rec.Cluster}
			// The cells come from another daemon, so each is drawn as get
			// sessions draws a remote name: control and bidi characters
			// become U+FFFD.
			for _, c := range workspaceCells(ws) {
				cells = append(cells, drawn(c))
			}
			_, _ = fmt.Fprintln(w, strings.Join(append(cells, string(rec.Outcome)), "\t"))
			wrote = true
		}
		if !wrote {
			cells := []string{rec.Cluster}
			for range workspaceHeader {
				cells = append(cells, "-")
			}
			_, _ = fmt.Fprintln(w, strings.Join(append(cells, string(rec.Outcome)), "\t"))
		}
	}
	_ = w.Flush()
	return buf.String()
}
