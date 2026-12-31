package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/hostvitals"
)

// `get vitals` across a cluster set follows the get sessions fan-out: every
// cluster is read in parallel under its own timer, and one that cannot be read
// is reported with its outcome, never as a reading of zeros.

// clusterVitals is one cluster's snapshot in the -o json document.
type clusterVitals struct {
	Cluster  string        `json:"cluster"`
	Snapshot namedSnapshot `json:"snapshot"`
}

// vitalsFanOutDocument is what `get vitals --all-clusters -o json` prints: one
// outcome record per cluster in the order named, and a snapshot for each
// cluster that answered.
type vitalsFanOutDocument struct {
	Clusters  []clusterRecord `json:"clusters"`
	Vitals    []clusterVitals `json:"vitals"`
	Computers []computer      `json:"computers"`
}

// clusterReading is one cluster's answer: what is printed, and the values it
// is grouped by, which are not.
type clusterReading struct {
	namedSnapshot
	member vitalsMember
}

// readClusterVitals asks one cluster for its host vitals under the timer. The
// reading is nil unless the cluster answered.
func readClusterVitals(t clusterTarget, timer time.Duration) (clusterRecord, *clusterReading) {
	rec, resp, _, fp := callCluster(t, daemonrpc.Request{Method: daemonrpc.MethodHostVitals}, timer)
	if resp == nil {
		return rec, nil
	}
	var snap hostvitals.Snapshot
	if err := json.Unmarshal(resp.Result, &snap); err != nil {
		rec.Outcome, rec.Cause = outcomeBadReply, "the reply did not parse as host vitals"
		finishRecord(&rec)
		return rec, nil
	}
	rec.Outcome = outcomeAnswered
	if resp.Starting {
		rec.Outcome = outcomeStarting
	}
	// Not finishRecord: a starting cluster has figures and keeps its next step.
	rec.AsOf = time.Now().UTC().Format(time.RFC3339)
	rec.Next = nextStep(rec.Outcome)
	m := vitalsMember{cluster: t.Name, evidence: []string{"address " + addressKey(t)}}
	if k := daemonKey(t.Addr, fp); k != "" {
		m.evidence = append(m.evidence, k)
	}
	if id, ok := hostIdentityOf(resp.Result); ok {
		m.id, m.pid, m.started = id.BootIDHash, id.PID, id.StartedAt
	}
	if snap.Sampled && snap.At != nil {
		m.sampled = *snap.At
	}
	return rec, &clusterReading{namedSnapshot{Hostname: resp.DaemonHost, Snapshot: snap}, m}
}

// hostIdentityOf reads the identity beside the snapshot. A malformed or
// partial one counts as none. The decode error can quote the value, so it is
// dropped here and never reaches a cause, an error or a log.
func hostIdentityOf(result json.RawMessage) (daemonrpc.HostIdentity, bool) {
	var reply struct {
		Identity json.RawMessage `json:"identity"`
	}
	var id daemonrpc.HostIdentity
	if json.Unmarshal(result, &reply) != nil || json.Unmarshal(reply.Identity, &id) != nil || !id.Usable() {
		return daemonrpc.HostIdentity{}, false
	}
	return id, true
}

// collectFanOutVitals resolves every named cluster from its own config entry,
// then reads them all in parallel. Results come back in the order of names.
func collectFanOutVitals(names []string) ([]clusterRecord, []*clusterReading, error) {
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
	records := make([]clusterRecord, len(targets))
	readings := make([]*clusterReading, len(targets))
	timer := fanOutTimeout
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			records[i], readings[i] = readClusterVitals(t, timer)
		}()
	}
	wg.Wait()
	return records, readings, nil
}

// groupReadings groups the clusters that answered. The returned readings are
// in cluster order, and the groups index into them.
func groupReadings(readings []*clusterReading) ([]*clusterReading, []vitalsGroup) {
	var answered []*clusterReading
	var members []vitalsMember
	for _, r := range readings {
		if r != nil {
			answered = append(answered, r)
			members = append(members, r.member)
		}
	}
	return answered, groupVitals(members)
}

// runFanOutVitals is `get vitals` across a cluster set.
func runFanOutVitals(cmd *cobra.Command, names []string, format string, hasOutput, watching bool, columns string, load bool) error {
	if err := fanOutRefusals(); err != nil {
		return err
	}
	switch {
	case load:
		return errors.New("--load applies to get teams only")
	case watching:
		return errors.New("get vitals does not support --watch")
	case columns != "":
		return errors.New("--columns applies to get sessions only")
	case hasOutput && format != "json":
		return fmt.Errorf("get vitals prints json with -o json; -o %s is not supported", format)
	}
	records, readings, err := collectFanOutVitals(names)
	if err != nil {
		return err
	}
	if hasOutput {
		doc := vitalsFanOutDocument{Clusters: records, Vitals: []clusterVitals{}}
		for i, s := range readings {
			if s != nil {
				doc.Vitals = append(doc.Vitals, clusterVitals{Cluster: records[i].Cluster, Snapshot: namedSnapshot{Hostname: drawn(s.Hostname), Snapshot: s.Snapshot}})
			}
		}
		doc.Computers = computersOf(groupReadings(readings))
		out, err := renderGetOutput(doc, "json")
		if err != nil {
			return err
		}
		fmt.Print(out)
		return fanOutExitError(cmd, records)
	}
	if err := printFanOutVitals(cmd.OutOrStdout(), records, readings, time.Now()); err != nil {
		return err
	}
	return fanOutExitError(cmd, records)
}

// printFanOutVitals writes one block per computer, in the order of its first
// cluster. A cluster that gave no reading gets a gap line with its outcome and
// the next step, outside every group.
func printFanOutVitals(w io.Writer, records []clusterRecord, readings []*clusterReading, now time.Time) error {
	answered, groups := groupReadings(readings)
	first := map[*clusterReading]vitalsGroup{}
	for _, g := range groups {
		first[answered[g.members[0]]] = g
	}
	for i, r := range records {
		if readings[i] == nil {
			line := fmt.Sprintf("cluster %s: GAP %s: %s", r.Cluster, r.Outcome, drawn(r.Cause))
			if r.Next != "" {
				line += "; " + r.Next
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
			continue
		}
		g, ok := first[readings[i]]
		switch {
		case !ok: // printed with its group
		case len(g.members) > 1:
			if err := printComputer(w, answered, g, now); err != nil {
				return err
			}
		default:
			if _, err := fmt.Fprintf(w, "cluster %s:\n", r.Cluster); err != nil {
				return err
			}
			if err := printVitals(w, readings[i].Hostname, readings[i].Snapshot, now); err != nil {
				return err
			}
		}
	}
	return nil
}
