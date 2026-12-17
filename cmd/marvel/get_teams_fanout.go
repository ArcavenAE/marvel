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

// get teams across a cluster set (aae-orc-j58qn, the teams slice). It reads
// every named cluster in parallel under the same timer as get sessions, with the
// same outcome set and exit codes. Each cluster gets rows in one merged table,
// led by a CLUSTER column and ended by a READ column. A cluster that gave no
// rows gets one row that holds its name and how its read ended, so a missing
// cluster shows in the table and not only on stderr.

// teamResource is the resource type a teams fan-out asks each cluster for, the
// one a single-cluster get teams asks for.
const teamResource = "teams"

// teamHeader is the get teams header, one cell per column of teamCells.
var teamHeader = []string{"WORKSPACE", "TEAM", "ROLE", "REPLICAS", "RUNTIME"}

// teamCells is one role's row of the table: the team it belongs to, the role,
// its replicas and the runtime it names.
func teamCells(t api.Team, r api.Role) []string {
	return []string{t.Workspace, t.Name, r.Name, fmt.Sprintf("%d", r.Replicas), roleRuntime(r)}
}

// roleRuntime is the runtime a role names: its name, or its command when it
// names none.
func roleRuntime(r api.Role) string {
	if r.Runtime.Name != "" {
		return r.Runtime.Name
	}
	return r.Runtime.Command
}

// readClusterTeams reads one cluster's teams under the timer.
func readClusterTeams(t clusterTarget, params json.RawMessage, timer time.Duration) (clusterRecord, []api.Team) {
	rec, resp, _, _ := callClusterGet(t, params, timer)
	if resp == nil {
		return rec, nil
	}
	rows := []api.Team{}
	if err := json.Unmarshal(resp.Result, &rows); err != nil {
		rec.Outcome, rec.Cause = outcomeBadReply, "the reply did not parse as a list of teams"
		finishRecord(&rec)
		return rec, nil
	}
	rec.Outcome = outcomeAnswered
	if resp.Starting {
		rec.Outcome = outcomeStarting
	}
	rec.Cause = fmt.Sprintf("%d teams", len(rows))
	rec.AsOf = time.Now().UTC().Format(time.RFC3339)
	rec.Next = nextStep(rec.Outcome)
	return rec, rows
}

// collectFanOutTeams resolves every named cluster from its own config
// entry, then reads them all in parallel. A name that resolves to nothing is an
// error before any dial. Results come back in the order of names. A name that
// shares an address with an earlier one is not dialled again and reads
// same_daemon when the first answered; two addresses that reach one daemon are
// not merged, as get sessions merges them.
func collectFanOutTeams(names []string) ([]clusterRecord, [][]api.Team, error) {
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
	params, err := json.Marshal(getRequest(teamResource, false))
	if err != nil {
		return nil, nil, err
	}
	records := make([]clusterRecord, len(targets))
	teamSets := make([][]api.Team, len(targets))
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
			records[i], teamSets[i] = readClusterTeams(t, params, timer)
		}()
	}
	wg.Wait()
	for i, t := range targets {
		if firstAt[i] != i {
			records[i] = recordForRepeatedAddress(t.Name, records[firstAt[i]])
		}
	}
	return records, teamSets, nil
}

// runFanOutTeams is `get teams` across a cluster set. The refusals are the ones
// get schedules gives, raised before any dial; --load was refused with the whole
// list before this slice and stays refused.
func runFanOutTeams(cmd *cobra.Command, names []string, format string, hasOutput bool, columns string, load bool) error {
	if err := fanOutRefusals(); err != nil {
		return err
	}
	switch {
	case load:
		return errors.New("--load is not built for get teams across clusters; name one cluster")
	case columns != "":
		return errors.New("--columns applies to get sessions only")
	case hasOutput:
		if err := checkGetOutput(teamResource, format); err != nil {
			return err
		}
		return errors.New("-o is not built for get teams across clusters")
	}
	records, teamSets, err := collectFanOutTeams(names)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprint(cmd.OutOrStdout(), renderFanOutTeamTable(records, teamSets)); err != nil {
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

// renderFanOutTeamTable is the merged table, one row per role. Its last column,
// READ, is how the cluster's read ended. A cluster with no roles to show, or
// none that answered, has one row with dashes in the role cells.
func renderFanOutTeamTable(records []clusterRecord, teamSets [][]api.Team) string {
	var buf bytes.Buffer
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	header := append(append([]string{"CLUSTER"}, teamHeader...), "READ")
	_, _ = fmt.Fprintln(w, strings.Join(header, "\t"))
	for i, rec := range records {
		wrote := false
		for _, t := range teamSets[i] {
			for _, r := range t.Roles {
				cells := []string{rec.Cluster}
				// The cells come from another daemon, so each is drawn as get
				// sessions draws a remote name: control and bidi characters
				// become U+FFFD.
				for _, c := range teamCells(t, r) {
					cells = append(cells, drawn(c))
				}
				_, _ = fmt.Fprintln(w, strings.Join(append(cells, string(rec.Outcome)), "\t"))
				wrote = true
			}
		}
		if !wrote {
			cells := []string{rec.Cluster}
			for range teamHeader {
				cells = append(cells, "-")
			}
			_, _ = fmt.Fprintln(w, strings.Join(append(cells, string(rec.Outcome)), "\t"))
		}
	}
	_ = w.Flush()
	return buf.String()
}
