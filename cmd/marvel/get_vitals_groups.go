package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/hostvitals"
)

// `get vitals` across clusters groups by computer
// (docs/design/host-name-display.md section 3). The grouping is for reading:
// the boot id is each daemon's own word, and nothing gates on a group.

// oldAfter is how far behind the newest sample in its group a sample may be and
// still be added. Daemons sample once a minute. Member is compared with member,
// never with the reader's clock, which can be off.
const oldAfter = 3 * time.Minute

// vitalsMember is what one answering cluster offers for grouping, as plain
// values, so the rules are tested without a dial.
type vitalsMember struct {
	cluster string
	// evidence is what samedaemon.go merges on: the address, and the socket
	// inode or the verified host key with its remote path.
	evidence []string
	// id is the hashed boot id, empty when none came.
	id      string
	pid     int
	started time.Time
	// sampled is the sample time, zero when there is no sample.
	sampled time.Time
}

// vitalsGroup is one computer. daemons are its members that are proven to be
// one daemon, each set in cluster order. maybe pairs the first members of two
// sets that may be one daemon. figures is the newest sampled member, or -1.
type vitalsGroup struct {
	members []int
	daemons [][]int
	maybe   [][2]int
	figures int
}

// groupVitals groups members with equal, non-empty ids, in the order of each
// group's first member. A name never groups.
func groupVitals(m []vitalsMember) []vitalsGroup {
	var groups []vitalsGroup
	byID := map[string]int{}
	for i, x := range m {
		if at, ok := byID[x.id]; ok && x.id != "" {
			groups[at].members = append(groups[at].members, i)
			continue
		}
		byID[x.id] = len(groups)
		groups = append(groups, vitalsGroup{members: []int{i}})
	}
	for k := range groups {
		g := &groups[k]
		g.daemons = daemonSets(m, g.members)
		for a := range g.daemons {
			for b := a + 1; b < len(g.daemons); b++ {
				if mayBeOne(m, g.daemons[a], g.daemons[b]) {
					g.maybe = append(g.maybe, [2]int{g.daemons[a][0], g.daemons[b][0]})
				}
			}
		}
		g.figures = newest(m, g.members)
	}
	return groups
}

func sharedEvidence(a, b vitalsMember) bool {
	return slices.ContainsFunc(a.evidence, func(k string) bool { return k != "" && slices.Contains(b.evidence, k) })
}

// provenOne needs evidence the daemon cannot forge, and then the same pid and
// start time. Pid and start time alone never prove it.
func provenOne(a, b vitalsMember) bool {
	return sharedEvidence(a, b) && a.pid == b.pid && a.started.Equal(b.started)
}

// daemonSets splits members into sets proven to be one daemon.
func daemonSets(m []vitalsMember, members []int) [][]int {
	var sets [][]int
	for _, i := range members {
		joined := []int{i}
		rest := sets[:0:0]
		for _, set := range sets {
			if slices.ContainsFunc(set, func(j int) bool { return provenOne(m[i], m[j]) }) {
				joined = append(joined, set...)
			} else {
				rest = append(rest, set)
			}
		}
		slices.Sort(joined)
		sets = append(rest, joined)
	}
	slices.SortFunc(sets, func(a, b []int) int { return a[0] - b[0] })
	return sets
}

// mayBeOne reports whether two sets share the evidence or a pid, which is not
// enough to merge them and too much to add their seats.
func mayBeOne(m []vitalsMember, a, b []int) bool {
	for _, i := range a {
		for _, j := range b {
			if m[i].pid == m[j].pid || sharedEvidence(m[i], m[j]) {
				return true
			}
		}
	}
	return false
}

// newest is the member with the newest sample, the first named on a tie, or -1.
func newest(m []vitalsMember, members []int) int {
	best := -1
	for _, i := range members {
		if !m[i].sampled.IsZero() && (best < 0 || m[i].sampled.After(m[best].sampled)) {
			best = i
		}
	}
	return best
}

// computer is one entry of the JSON document's computers.
type computer struct {
	Hostname        string         `json:"hostname,omitempty"`
	Clusters        []string       `json:"clusters"`
	FiguresFrom     string         `json:"figures_from,omitempty"`
	OtherHostnames  []clusterNamed `json:"other_hostnames,omitempty"`
	SameDaemon      [][]string     `json:"same_daemon"`
	MaybeSameDaemon [][]string     `json:"maybe_same_daemon"`
	Seats           seatSum        `json:"seats"`
}

type clusterNamed struct {
	Cluster  string `json:"cluster"`
	Hostname string `json:"hostname"`
}

// seatSum is a computer's seat memory. No count means unknown; a count with
// complete false is a lower bound.
type seatSum struct {
	Count    *int    `json:"count,omitempty"`
	RSSBytes *uint64 `json:"rss_bytes,omitempty"`
	Complete bool    `json:"complete"`

	counted, missing, old []string
}

func namesOf(r []*clusterReading, idx []int) []string {
	out := make([]string, len(idx))
	for i, j := range idx {
		out[i] = r[j].member.cluster
	}
	return out
}

// figuresOf is the reading a daemon set speaks through: its newest sample, or
// nil when none of its members sampled.
func figuresOf(r []*clusterReading, set []int) *clusterReading {
	members := make([]vitalsMember, len(r))
	for i := range r {
		members[i] = r[i].member
	}
	if i := newest(members, set); i >= 0 {
		return r[i]
	}
	return nil
}

// oldBy is how far f's sample is behind the group's newest when that is too far
// to add, else zero.
func oldBy(r []*clusterReading, g vitalsGroup, f *clusterReading) time.Duration {
	if g.figures < 0 {
		return 0
	}
	if d := r[g.figures].member.sampled.Sub(f.member.sampled); d > oldAfter {
		return d
	}
	return 0
}

// ageNote says how old a member's sample is by the reader's clock. It is for
// reading only.
func ageNote(f *clusterReading, now time.Time) string {
	return fmt.Sprintf("sample %s old", now.Sub(f.member.sampled).Round(time.Second))
}

// sumSeats counts each daemon once, and never adds an old figure. A doubtful
// pair gives no figures, even when every member reported.
func sumSeats(r []*clusterReading, g vitalsGroup) seatSum {
	var s seatSum
	var count int
	var size uint64
	for _, set := range g.daemons {
		f := figuresOf(r, set)
		if f == nil || f.SeatCount == nil || f.SeatRSSBytes == nil {
			s.missing = append(s.missing, namesOf(r, set)...)
			continue
		}
		if oldBy(r, g, f) > 0 {
			s.old = append(s.old, namesOf(r, set)...)
			continue
		}
		s.counted = append(s.counted, namesOf(r, set)...)
		count += *f.SeatCount
		size += *f.SeatRSSBytes
	}
	if len(g.maybe) > 0 || len(s.counted) == 0 {
		return s
	}
	s.Count, s.RSSBytes, s.Complete = &count, &size, len(s.missing) == 0 && len(s.old) == 0
	return s
}

// hostnameOf is the member whose name a group is shown under: the one that
// supplies the figures, else the first.
func hostnameOf(r []*clusterReading, g vitalsGroup) string {
	if g.figures >= 0 {
		return drawn(r[g.figures].Hostname)
	}
	return drawn(r[g.members[0]].Hostname)
}

func otherHostnames(r []*clusterReading, g vitalsGroup) []clusterNamed {
	var out []clusterNamed
	name := hostnameOf(r, g)
	for _, i := range g.members {
		if h := drawn(r[i].Hostname); h != "" && h != name {
			out = append(out, clusterNamed{Cluster: r[i].member.cluster, Hostname: h})
		}
	}
	return out
}

func computersOf(r []*clusterReading, groups []vitalsGroup) []computer {
	out := []computer{}
	for _, g := range groups {
		c := computer{
			Hostname: hostnameOf(r, g), Clusters: namesOf(r, g.members), OtherHostnames: otherHostnames(r, g),
			SameDaemon: [][]string{}, MaybeSameDaemon: [][]string{}, Seats: sumSeats(r, g),
		}
		if g.figures >= 0 {
			c.FiguresFrom = r[g.figures].member.cluster
		}
		for _, set := range g.daemons {
			if len(set) > 1 {
				c.SameDaemon = append(c.SameDaemon, namesOf(r, set))
			}
		}
		for _, p := range g.maybe {
			c.MaybeSameDaemon = append(c.MaybeSameDaemon, namesOf(r, p[:]))
		}
		out = append(out, c)
	}
	return out
}

// computerRows are the threshold rows that describe the whole computer, taken
// from one member and never mixed. Every other row, one the client does not
// know included, is a daemon's own and prints per cluster.
var computerRows = map[string]bool{"swap used": true, "memory pressure": true, "fseventsd RSS": true, "host load": true, "host CPU": true}

// seatRow is the daemon's own seat line, which the group's sum replaces.
const seatRow = "seat memory"

func seatLine(r []*clusterReading, g vitalsGroup, s seatSum, now time.Time) string {
	var doubts []string
	for _, p := range g.maybe {
		doubts = append(doubts, fmt.Sprintf("%s may be the same daemon as %s", r[p[1]].member.cluster, r[p[0]].member.cluster))
	}
	counted := strings.Join(s.counted, ", ")
	var left []string
	if len(s.missing) > 0 {
		left = append(left, "no figure from "+strings.Join(s.missing, ", "))
	}
	for _, set := range g.daemons {
		if f := figuresOf(r, set); f != nil && slices.Contains(s.old, r[set[0]].member.cluster) {
			left = append(left, fmt.Sprintf("no current figure from %s (%s)", strings.Join(namesOf(r, set), ", "), ageNote(f, now)))
		}
	}
	without := strings.Join(left, "; ")
	switch {
	case len(doubts) > 0:
		return "seat memory unknown: " + strings.Join(doubts, "; ")
	case s.Count == nil:
		return "seat memory unknown: " + without
	case !s.Complete:
		return fmt.Sprintf("seat memory: at least %d seats, %s, from %s; %s", *s.Count, rssText(*s.RSSBytes), counted, without)
	}
	of := ""
	if total := r[g.figures].Reading.MemTotal; total > 0 {
		of = fmt.Sprintf(" of %s (%d%%)", rssText(total), *s.RSSBytes*100/total)
	}
	return fmt.Sprintf("seat memory: %d seats, %s%s, added from %s", *s.Count, rssText(*s.RSSBytes), of, counted)
}

// noFigures says why a member has no sample.
func noFigures(s hostvitals.Snapshot) string {
	if !s.Enabled {
		return "vitals are off"
	}
	return "no sample yet"
}

func printRow(w io.Writer, t hostvitals.Threshold, label string) error {
	_, err := fmt.Fprintf(w, "  %-16s line: %-20s %-6s %s%s\n", t.Name, t.Line, t.State, label, t.Detail)
	return err
}

// printComputer writes a group of two or more clusters.
func printComputer(w io.Writer, r []*clusterReading, g vitalsGroup, now time.Time) error {
	name := hostnameOf(r, g)
	if name == "" {
		name = "host not reported"
	}
	head := fmt.Sprintf("computer %s (%s)", name, strings.Join(namesOf(r, g.members), ", "))
	for _, o := range otherHostnames(r, g) {
		head += fmt.Sprintf(", %s reports %s", o.Cluster, o.Hostname)
	}
	lines := []string{head}
	for _, set := range g.daemons {
		for _, i := range set[1:] {
			lines = append(lines, fmt.Sprintf("%s is the same daemon as %s", r[i].member.cluster, r[set[0]].member.cluster))
		}
	}
	if g.figures < 0 {
		var why []string
		for _, i := range g.members {
			why = append(why, r[i].member.cluster+": "+noFigures(r[i].Snapshot))
		}
		lines = append(lines, "no figures: "+strings.Join(why, "; "))
		_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
		return err
	}
	from := r[g.figures]
	lines = append(lines, fmt.Sprintf("host vitals from %s, sampled %s (%s ago)", from.member.cluster, from.member.sampled.UTC().Format(time.RFC3339), now.Sub(from.member.sampled).Round(time.Second)))
	if _, err := fmt.Fprintln(w, strings.Join(lines, "\n")); err != nil {
		return err
	}
	for _, t := range from.Thresholds {
		if computerRows[t.Name] {
			if err := printRow(w, t, ""); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprintf(w, "  %s\n", seatLine(r, g, sumSeats(r, g), now)); err != nil {
		return err
	}
	for _, set := range g.daemons {
		if err := printDaemon(w, r, g, set, now); err != nil {
			return err
		}
	}
	return nil
}

// printDaemon writes what only one daemon can know, labelled with every
// cluster name it goes by.
func printDaemon(w io.Writer, r []*clusterReading, g vitalsGroup, set []int, now time.Time) error {
	f := figuresOf(r, set)
	if f == nil {
		return nil
	}
	names := strings.Join(namesOf(r, set), ", ")
	label := names
	if oldBy(r, g, f) > 0 {
		// Everything printed for an old member says how old it is.
		label += ", " + ageNote(f, now)
	}
	orphansRead := true
	for _, t := range f.Thresholds {
		if (t.Name == "orphan CPU" || t.Name == "orphan memory") && t.State == "gap" {
			orphansRead = false
		}
		if !computerRows[t.Name] && t.Name != seatRow {
			if err := printRow(w, t, label+": "); err != nil {
				return err
			}
		}
	}
	if len(f.Top) > 0 {
		title, unmatched := "top processes, "+label+":", "-"
		if len(g.daemons) > 1 {
			// Another cluster's seat would read as not a seat.
			title, unmatched = fmt.Sprintf("top processes, %s (seats known to %s only):", label, names), "?"
		}
		if err := printTop(w, title, f.Top, unmatched); err != nil {
			return err
		}
	}
	// A daemon that cannot read the table keeps its last orphan list.
	if orphansRead && len(f.Orphans) > 0 {
		if err := printOrphans(w, "orphans, "+label+":", f.Orphans); err != nil {
			return err
		}
	}
	for _, gap := range f.Gaps {
		if _, err := fmt.Fprintf(w, "GAP %s: %s: %s (docs/design/host-vitals.md section %s)\n", label, gap.Vital, gap.Reason, gap.Section); err != nil {
			return err
		}
	}
	return nil
}
