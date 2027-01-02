package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemon"
	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/knownhosts"
)

// The multi-cluster read view (docs/design/multicluster-read-view-plan.md,
// sections 2, 3 and 3.1 to 3.2). `get sessions --cluster a,b` and
// `get sessions --all-clusters` read every named cluster in parallel, each
// under one timer, and print one status line per cluster. Every write still
// names one cluster.

// fanOutTimeout is the one timer over connect, handshake, auth, request and
// reply for each cluster of a fan-out (Q1: set here, not on single-cluster
// commands). A variable so a test can shorten it.
var fanOutTimeout = 10 * time.Second

// fanOutMethods are the daemon methods a fan-out may call: reads only. The
// daemon's method table declares them (daemon.FanOutMethods).
var fanOutMethods = daemon.FanOutMethods()

// outcome is how one cluster's read ended. The set is closed and pinned by a
// test.
type outcome string

const (
	outcomeAnswered       outcome = "answered"
	outcomeStarting       outcome = "starting"
	outcomeSameDaemon     outcome = "same_daemon" // set by the merge in samedaemon.go
	outcomeUnreachable    outcome = "unreachable"
	outcomeNoAnswer       outcome = "no_answer_in_time"
	outcomeAuthRefused    outcome = "auth_refused"
	outcomeHostKeyUnknown outcome = "host_key_unknown"
	outcomeHostKeyChanged outcome = "host_key_changed"
	outcomeDaemonError    outcome = "daemon_error"
	outcomeBadReply       outcome = "bad_reply"
)

var allOutcomes = []outcome{
	outcomeAnswered, outcomeStarting, outcomeSameDaemon, outcomeUnreachable, outcomeNoAnswer,
	outcomeAuthRefused, outcomeHostKeyUnknown, outcomeHostKeyChanged, outcomeDaemonError, outcomeBadReply,
}

// outcomeExit is the exit code a cluster that ended this way gives when the
// whole set ended the same way (plan section 3.2). 0 is a cluster that
// answered.
var outcomeExit = map[outcome]int{
	outcomeAnswered:       0,
	outcomeStarting:       0,
	outcomeSameDaemon:     0,
	outcomeDaemonError:    exitBadReply,
	outcomeBadReply:       exitBadReply,
	outcomeUnreachable:    exitUnreachable,
	outcomeNoAnswer:       exitTimeout,
	outcomeAuthRefused:    exitAuthRefused,
	outcomeHostKeyUnknown: exitHostKeyError,
	outcomeHostKeyChanged: exitHostKeyError,
}

const (
	exitPartial    = 10
	exitNoneMixed  = 11
	fanOutResource = "sessions"
)

// clusterRecord is the record for one cluster of a fan-out.
type clusterRecord struct {
	Cluster      string  `json:"cluster"`
	Outcome      outcome `json:"outcome"`
	Phase        string  `json:"phase,omitempty"`
	Fingerprint  string  `json:"fingerprint,omitempty"`
	Cause        string  `json:"cause,omitempty"`
	Next         string  `json:"next,omitempty"`
	AsOf         string  `json:"as_of"`
	Sessions     *int    `json:"sessions,omitempty"`
	SameDaemonAs string  `json:"same_daemon_as,omitempty"`
}

// answered reports whether the cluster gave rows: it answered, or it is
// starting and its rows may be incomplete.
func (r clusterRecord) answered() bool {
	return r.Outcome == outcomeAnswered || r.Outcome == outcomeStarting || r.Outcome == outcomeSameDaemon
}

// statusLine is the one stderr line a cluster gets. The cause may hold the
// daemon's text, so it is filtered.
func (r clusterRecord) statusLine() string {
	line := fmt.Sprintf("marvel: cluster %s: %s: %s", r.Cluster, r.Outcome, drawn(r.Cause))
	if r.Next != "" {
		line += "; " + r.Next
	}
	return line
}

// classifyDialError sorts a failed call into an outcome by the type of the
// error, never by its text. phase is set for a timeout, fingerprint for a host
// key outcome. An error of no known type is reported as unreachable with its
// text as the cause, since nothing answered.
func classifyDialError(err error, timer time.Duration) (out outcome, phase, fingerprint, cause string) {
	var (
		unk  *knownhosts.HostKeyUnknownError
		chg  *knownhosts.HostKeyChangedError
		ref  *daemonrpc.AuthRefusedError
		noID *daemonrpc.NoIdentityError
		tmo  *daemonrpc.TimeoutError
		bad  *daemonrpc.BadReplyError
		unr  *daemonrpc.UnreachableError
	)
	cause = err.Error()
	switch {
	case errors.As(err, &chg):
		return outcomeHostKeyChanged, "", chg.Fingerprint, cause
	case errors.As(err, &unk):
		return outcomeHostKeyUnknown, "", unk.Fingerprint, cause
	case errors.As(err, &ref), errors.As(err, &noID):
		return outcomeAuthRefused, "", "", cause
	case errors.As(err, &tmo):
		return outcomeNoAnswer, tmo.Phase, "", fmt.Sprintf("no answer within %s in the %s phase", timer, tmo.Phase)
	case errors.As(err, &bad):
		return outcomeBadReply, "", "", cause
	case errors.As(err, &unr):
		return outcomeUnreachable, "", "", cause
	}
	return outcomeUnreachable, "", "", cause
}

// nextStep is the one-clause hint that closes a status line.
func nextStep(o outcome) string {
	switch o {
	case outcomeUnreachable:
		return "check that the daemon runs and the address is right"
	case outcomeNoAnswer:
		return "try again; the host may be busy or asleep"
	case outcomeAuthRefused:
		return "the daemon refused the key offered; check the entry's identity and 'marvel keys authorize'"
	case outcomeHostKeyUnknown:
		return "verify the fingerprint, then run 'marvel keys trust'"
	case outcomeHostKeyChanged:
		return "the host key differs from the recorded one; do not trust it until the change is explained"
	case outcomeDaemonError, outcomeBadReply:
		return "the daemon answered but the answer is unusable; read 'marvel daemon logs' on that cluster"
	case outcomeStarting:
		return "the daemon is still starting; rows may be incomplete"
	}
	return ""
}

// finishRecord stamps a record that ended without rows: when it was read, and
// the next step for an outcome that has one.
func finishRecord(rec *clusterRecord) {
	rec.AsOf = time.Now().UTC().Format(time.RFC3339)
	if rec.Outcome != outcomeAnswered && rec.Outcome != outcomeStarting && rec.Next == "" {
		rec.Next = nextStep(rec.Outcome)
	}
}

// callClusterGet sends one get to one cluster under the timer and sorts how it
// ended. A nil response means the cluster gave no result and the record is
// finished; otherwise the record names the cluster only, and the caller reads
// the result and finishes it. The timer is a parameter, not a read of
// fanOutTimeout, because a watch fetch can outlive its loop and a test restores
// that variable when it ends (#1093). The last result is the fingerprint of the
// host key the dial verified, empty when it verified none (a unix socket, or a
// dial that failed first).
func callClusterGet(t clusterTarget, params json.RawMessage, timer time.Duration) (clusterRecord, *daemonrpc.Response, time.Duration, string) {
	return callCluster(t, daemonrpc.Request{Method: "get", Params: params}, timer)
}

// callCluster makes one read call to a cluster under the timer. The response
// is nil unless the daemon answered without an error; the last result is the
// fingerprint of the host key the dial verified.
func callCluster(t clusterTarget, req daemonrpc.Request, timer time.Duration) (clusterRecord, *daemonrpc.Response, time.Duration, string) {
	rec := clusterRecord{Cluster: t.Name}
	// The host key callback runs on the dial's goroutine, which can outlive the
	// timer, so the fingerprint is guarded.
	var fpMu sync.Mutex
	var fp string
	fingerprint := func() string { fpMu.Lock(); defer fpMu.Unlock(); return fp }
	opts := t.Opts
	opts.StrictHostKey = true
	opts.OfferOneKey = true
	opts.Timeout = timer
	opts.OnVerifiedHostKey = func(v string) { fpMu.Lock(); fp = v; fpMu.Unlock() }
	// Each cluster's call is timed on its own, so its rows are judged against
	// its own round trip (aae-orc-nprld).
	var resp *daemonrpc.Response
	rtt, err := measureRoundTrip(func() error {
		var e error
		resp, e = daemonrpc.SendRequestWith(t.Addr, req, opts)
		return e
	})
	if err != nil {
		rec.Outcome, rec.Phase, rec.Fingerprint, rec.Cause = classifyDialError(err, timer)
		var noID *daemonrpc.NoIdentityError
		if errors.As(err, &noID) {
			rec.Next = "no key could be loaded, so no dial was made; give the entry an identity or run 'marvel keys generate'"
		}
		finishRecord(&rec)
		return rec, nil, rtt, fingerprint()
	}
	if resp.Error != "" {
		rec.Cause = resp.Error
		rec.Outcome = outcomeDaemonError
		if resp.Starting {
			rec.Outcome = outcomeStarting
		}
		finishRecord(&rec)
		return rec, nil, rtt, fingerprint()
	}
	return rec, resp, rtt, fingerprint()
}

// readCluster reads one cluster's sessions under the timer. The third result
// is the fingerprint of the host key the dial verified.
func readCluster(t clusterTarget, params json.RawMessage, timer time.Duration) (clusterRecord, []api.Session, string) {
	rec, resp, rtt, fp := callClusterGet(t, params, timer)
	if resp == nil {
		return rec, nil, fp
	}
	var rows []api.Session
	if err := json.Unmarshal(resp.Result, &rows); err != nil {
		rec.Outcome, rec.Cause = outcomeBadReply, "the reply did not parse as a list of sessions"
		finishRecord(&rec)
		return rec, nil, fp
	}
	for i := range rows {
		rows[i].Cluster = t.Name
		rows[i].Host = resp.DaemonHost
		rows[i].ClockTolerance = rtt
	}
	rec.Outcome = outcomeAnswered
	if resp.Starting {
		rec.Outcome = outcomeStarting
	}
	n := len(rows)
	rec.Sessions = &n
	rec.Cause = fmt.Sprintf("%d sessions", n)
	rec.AsOf = time.Now().UTC().Format(time.RFC3339)
	rec.Next = nextStep(rec.Outcome)
	return rec, rows, fp
}

// collectFanOut resolves every named cluster from its own config entry, then
// reads them all in parallel. A name that resolves to nothing is an error
// before any dial. Records come back in the order of names.
func collectFanOut(names []string, composer bool) ([]clusterRecord, []api.Session, error) {
	records, rows, _, err := collectFanOutFolded(names, composer)
	return records, rows, err
}

// collectFanOutFolded is collectFanOut that also returns the names of the
// clusters that were starting when the same-daemon fold merged them into a
// leader, which the fold's overwrite of their outcome would otherwise hide.
func collectFanOutFolded(names []string, composer bool) ([]clusterRecord, []api.Session, map[string]bool, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the client config is unreadable: %w", err)
	}
	targets := make([]clusterTarget, 0, len(names))
	for _, n := range names {
		t, err := resolveCluster(cfg, n)
		if err != nil {
			return nil, nil, nil, err
		}
		targets = append(targets, t)
	}
	params, err := json.Marshal(getRequest(fanOutResource, composer))
	if err != nil {
		return nil, nil, nil, err
	}
	records := make([]clusterRecord, len(targets))
	rowSets := make([][]api.Session, len(targets))
	fingerprints := make([]string, len(targets))
	began := make([]time.Time, len(targets))
	timer := fanOutTimeout
	firstAt := firstAddress(targets)
	var wg sync.WaitGroup
	for i, t := range targets {
		if firstAt[i] != i {
			continue // an address already dialled is not dialled again
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			began[i] = time.Now()
			records[i], rowSets[i], fingerprints[i] = readCluster(t, params, timer)
		}()
	}
	wg.Wait()
	startedFolded := map[string]bool{}
	for i, t := range targets {
		if firstAt[i] != i {
			records[i] = recordForRepeatedAddress(t.Name, records[firstAt[i]])
			began[i] = began[firstAt[i]]
			if records[i].Outcome == outcomeSameDaemon && records[firstAt[i]].Outcome == outcomeStarting {
				startedFolded[t.Name] = true
			}
		}
	}
	for name := range mergeSameDaemon(targets, records, rowSets, fingerprints, began, timer) {
		startedFolded[name] = true
	}
	var rows []api.Session
	for _, rs := range rowSets {
		rows = append(rows, rs...)
	}
	return records, rows, startedFolded, nil
}

// fanOutExit is the exit code of a set (plan section 3.2): 0 when every
// cluster answered; 10 when some answered and some did not, or when any is
// starting; the failures' own code when none answered for one reason; 11 when
// none answered and the reasons differ.
func fanOutExit(records []clusterRecord) int {
	var anyAnswered, anyStarting bool
	codes := map[int]bool{}
	for _, r := range records {
		if r.Outcome == outcomeStarting {
			anyStarting = true
		}
		if r.answered() {
			anyAnswered = true
			continue
		}
		codes[outcomeExit[r.Outcome]] = true
	}
	switch {
	case len(codes) == 0 && anyStarting:
		return exitPartial
	case len(codes) == 0:
		return 0
	case anyAnswered:
		return exitPartial
	case len(codes) == 1:
		for c := range codes {
			return c
		}
	}
	return exitNoneMixed
}

// fanOutKeyColumn is the KEY cell of a view that reads several clusters:
// <cluster>:<workspace>/<name>.
func fanOutKeyColumn() sessionColumn {
	c, _ := lookupSessionColumn("key")
	return c
}

// joinAnd is a list in words: "a", "a and b", "a, b and c".
func joinAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// clusterSet reads the cluster flags of get. It returns the clusters the
// command names and whether it is a cluster set (a fan-out): --all-clusters,
// or --cluster with two or more names. A single --cluster is not a set and
// keeps today's behavior (R4). Every refusal is a command error, raised
// before any dial.
func clusterSet(resource string, all bool) (names []string, fan bool, err error) {
	list := strings.Contains(clusterName, ",")
	if kind, ok := daemonrpc.FindGetKind(resource); (all || list) && (!ok || !kind.FanOut) {
		var fanning []string
		for _, name := range daemonrpc.FanOutKindNames() {
			fanning = append(fanning, "get "+name)
		}
		return nil, false, fmt.Errorf("--cluster with a list and --all-clusters apply to %s only; name one cluster", joinAnd(fanning))
	}
	if all && clusterFlagGiven {
		return nil, false, errors.New("--all-clusters and --cluster cannot be combined")
	}
	if all {
		cfg, err := config.Load()
		if err != nil {
			return nil, false, fmt.Errorf("the client config is unreadable: %w", err)
		}
		for _, c := range cfg.Clusters {
			names = append(names, c.Name)
		}
		if len(names) == 0 {
			return nil, false, errors.New("--all-clusters: the client config names no clusters")
		}
		return names, true, nil
	}
	if !list {
		return nil, false, nil
	}
	seen := map[string]bool{}
	for _, n := range strings.Split(clusterName, ",") {
		n = strings.TrimSpace(n)
		switch {
		case n == "":
			return nil, false, errors.New("--cluster: an empty cluster name in the list")
		case seen[n]:
			return nil, false, fmt.Errorf("--cluster: %q is named twice", n)
		}
		seen[n] = true
		names = append(names, n)
	}
	return names, true, nil
}

// fanOutRefusals are the rules that hold for a view that reads several
// clusters (plan section 2): not inside a seat, and no single-daemon flags.
func fanOutRefusals() error {
	if os.Getenv("MARVEL_SESSION") != "" {
		return errors.New("a view across clusters is refused inside a marvel seat (MARVEL_SESSION is set); run it as the operator")
	}
	if socketPath != "" || identityPath != "" {
		return errors.New("--socket and --identity name one daemon and cannot be used with more than one cluster; each cluster uses its own config entry")
	}
	return nil
}

// fanOutRow is a session row of the -o document: the row as the daemon sent
// it, with the cluster it was read from. The embedded Session keeps its own
// cluster out of the encoding (it is not on the wire), so this field is the
// only one.
type fanOutRow struct {
	Cluster string `json:"cluster"`
	api.Session
	// ClockSkew says why a cell of this row reads ?: a stamp later than the
	// client's now plus this cluster's round trip. Omitted when there is none.
	ClockSkew []stampSkew `json:"clock_skew,omitempty"`
}

// fanOutDocument is what `get sessions -o` prints for a cluster set: one
// outcome record per cluster, in the order named, and the rows of the
// clusters that gave rows, sorted as the table sorts them. Nothing is
// replaced for display.
type fanOutDocument struct {
	Clusters []clusterRecord `json:"clusters"`
	Sessions []fanOutRow     `json:"sessions"`
}

func buildFanOutDocument(records []clusterRecord, rows []api.Session) fanOutDocument {
	// An older daemon sends Env values unredacted, and a cluster set is where
	// one is most likely, so every row goes through api.Redact.
	rows = api.Redact(rows)
	sort.SliceStable(rows, func(i, j int) bool { return sessionTieLess(rows[i], rows[j]) })
	doc := fanOutDocument{Clusters: records, Sessions: make([]fanOutRow, 0, len(rows))}
	now := lastActiveClock()
	for _, r := range rows {
		doc.Sessions = append(doc.Sessions, fanOutRow{
			Cluster: r.Cluster, Session: r, ClockSkew: skewNotes(r, now, rowTolerance(r)),
		})
	}
	return doc
}

// runFanOutGet is `get sessions` across a cluster set. With -o it prints the
// document instead of the table and the status lines, and exits as the table
// does.
func runFanOutGet(cmd *cobra.Command, names []string, columns, format string, noTrunc, watching bool, interval time.Duration, hasOutput, load bool) error {
	if err := fanOutRefusals(); err != nil {
		return err
	}
	switch {
	case load:
		return errors.New("--load applies to get teams only")
	case watching && hasOutput:
		return errors.New("-o and --watch cannot be combined")
	case watching:
		return runFanWatch(names, columns, noTrunc, interval)
	}
	if hasOutput {
		if err := checkGetOutput(fanOutResource, format); err != nil {
			return err
		}
		records, rows, err := collectFanOut(names, false)
		if err != nil {
			return err
		}
		out, err := renderGetOutput(buildFanOutDocument(records, rows), format)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return fanOutExitError(cmd, records)
	}
	cols, explicit, err := loadSessionColumnsSel(columns)
	if err != nil {
		return err
	}
	records, rows, startedFolded, err := collectFanOutFolded(names, wantsComposer(cols))
	if err != nil {
		return err
	}
	sort.SliceStable(rows, func(i, j int) bool { return sessionTieLess(rows[i], rows[j]) })
	// The totals block is header chrome on the header's stream, so it prints
	// under the same rule as the daemon header: on a terminal or with --header.
	// A fan-out read has no daemon header, so the block is the first thing out.
	force, _ := cmd.Flags().GetBool("header")
	out, errOut := renderFanOutScreen(records, rows, cols, explicit, noTrunc, terminalWidth(), wantHeader(force), rateClock(), startedFolded)
	// The table leads; what is left on stderr follows it.
	fmt.Print(out)
	_, _ = fmt.Fprint(cmd.ErrOrStderr(), errOut)
	return fanOutExitError(cmd, records)
}

// renderFanOutScreen is what a one-shot fan-out read prints: the text for
// stdout (the totals block when header is set, then the merged table) and the
// text for stderr (a status line per cluster that the summary does not cover).
// rows are already sorted.
func renderFanOutScreen(records []clusterRecord, rows []api.Session, cols []sessionColumn, explicit, noTrunc bool, width int, header bool, now time.Time, startedFolded map[string]bool) (stdout, stderr string) {
	fit := fitOptions{
		width:    width,
		explicit: explicit,
		noTrunc:  noTrunc,
		lead:     fanOutLead(explicit),
	}
	pre, table, post, shown := renderSessionsPartsShown(rows, cols, "", fit)
	var o strings.Builder
	summary := ""
	if header {
		summary = fanOutSummary(records, rows, shown, now, fit.width, startedFolded)
		o.WriteString(summary)
	}
	o.WriteString(pre + table + post)
	// With the summary on screen, a cluster that answered has its row there and
	// needs no status line. Every other outcome keeps its line, which holds the
	// cause and the next step.
	var e strings.Builder
	for _, r := range records {
		if summary != "" && r.Outcome == outcomeAnswered {
			continue
		}
		e.WriteString(r.statusLine() + "\n")
	}
	return o.String(), e.String()
}

// fanOutExitError is nil when every cluster answered, and otherwise the exit
// error that carries the set's code (plan section 3.2).
func fanOutExitError(cmd *cobra.Command, records []clusterRecord) error {
	if code := fanOutExit(records); code != 0 {
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		return &exitError{Code: code, Msg: "not every cluster answered"}
	}
	return nil
}

// typedKey returns the session or team key an operator typed as an argument
// of a command that takes one, and whether the command takes one. A key
// holding ':' reads as qualified (plan section 2), and qualified keys wait
// for #829.
func typedKey(cmd *cobra.Command, args []string) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	i, ok := keyArgCommands[cmd.CommandPath()]
	if !ok {
		return "", false
	}
	if i < 0 {
		i = len(args) - 1
	}
	return args[i], true
}

// qualifiedReads and qualifiedWrites are the commands that accept a key
// written cluster:workspace/name (#829). A read may use the qualified key
// alone; a write also needs a typed --cluster that matches, so a cluster
// copied out of a view cannot change a different one by accident. Every
// other command that takes a key still refuses a key holding ':'.
var (
	qualifiedReads  = map[string]bool{"marvel describe": true, "marvel capture": true}
	qualifiedWrites = map[string]bool{"marvel inject": true}
)

// applyQualifiedKey handles a typed key holding ':'. It splits at the first
// ':', points the command at the named cluster and puts the bare key back in
// args, so the daemon never sees the cluster. A key holding U+FFFD is
// refused: the placeholder stands for bytes marvel could not draw, so the
// key cannot name a real session.
func applyQualifiedKey(cmd *cobra.Command, args []string, key string) error {
	path := cmd.CommandPath()
	if !qualifiedReads[path] && !qualifiedWrites[path] {
		return fmt.Errorf("the key %q holds ':', which reads as a qualified key; qualified keys are not supported yet (#829), so name the cluster with --cluster", drawn(key))
	}
	if strings.ContainsRune(key, '\ufffd') {
		return fmt.Errorf("the key %q holds U+FFFD, which stands for bytes marvel could not draw, so it cannot name a session; read the raw name with get sessions -o json", drawn(key))
	}
	cluster, bare, _ := strings.Cut(key, ":")
	if cluster == "" || bare == "" {
		return fmt.Errorf("the key %q is qualified as <cluster>:<workspace>/<name>; one side of the ':' is empty", drawn(key))
	}
	// --socket outranks any cluster in the resolver and names none, so the
	// key and the address could disagree and the write or read would go to the
	// socket's daemon without a word.
	if socketPath != "" {
		return fmt.Errorf("the key %q names cluster %q but --socket names no cluster; drop --socket and use --cluster %s", drawn(key), drawn(cluster), drawn(cluster))
	}
	if qualifiedWrites[path] && !clusterFlagGiven {
		return fmt.Errorf("a write given the qualified key %q needs --cluster %s typed as well", drawn(key), drawn(cluster))
	}
	if clusterFlagGiven && clusterName != cluster {
		return fmt.Errorf("the key %q names cluster %q but --cluster is %q; they must match", drawn(key), drawn(cluster), drawn(clusterName))
	}
	clusterName, clusterFlagGiven = cluster, true
	i := keyArgCommands[path]
	if i < 0 {
		i = len(args) - 1
	}
	args[i] = bare
	return nil
}

// keyArgCommands maps each command that takes a session or team key to the
// position of that argument; -1 is the last one. A test walks the command
// tree and fails for a command whose Use line takes a key and is missing here.
var keyArgCommands = map[string]int{
	"marvel kill": 0, "marvel session revoke": 0, "marvel inject": 0, "marvel capture": 0, "marvel wait": 0,
	"marvel scale": 0, "marvel shift": 0, "marvel reset-health": 0,
	"marvel plan": 0, "marvel converge": 0, "marvel backend verify": 0,
	"marvel exposure add": 0, "marvel exposure end": 0, "marvel exposure void": 0,
	"marvel view refresh": 0, "marvel attach": 0,
	"marvel hibernate": 0, "marvel wake": 0,
	"marvel failover hold": 0, "marvel failover release": 0, "marvel failover clear": 0,
	"marvel describe": -1, "marvel delete": -1,
}

// fanGroup is one line of the totals: a cluster that answered, or is held from
// an earlier read, with the rows that count on it.
type fanGroup struct {
	rec      clusterRecord
	opts     totalsOpts
	own      []api.Session
	members  []string
	starting bool
}

// fanGroups is the clusters that get a line, in the order of the records
// (docs/design/cluster-rollup-header.md sections 2.5 and 2.9). A member folded
// into a leader gets no group: its rows count on the leader's, which names it.
// A group is starting when its leader, or any member folded into it, was
// starting. startedFolded names the clusters that were starting when the fold
// merged them, because the fold overwrites a member's outcome; the marker stays
// off clusterRecord (the architect's choice b, section 2.9). held maps a
// cluster that holds rows from an earlier read to the time of that read; its
// group is kept whatever its record says.
func fanGroups(records []clusterRecord, rows []api.Session, startedFolded map[string]bool, held map[string]time.Time) []fanGroup {
	var out []fanGroup
	for _, rec := range records {
		asOf, isHeld := held[rec.Cluster]
		if rec.Outcome != outcomeAnswered && rec.Outcome != outcomeStarting && !isHeld {
			continue
		}
		g := fanGroup{rec: rec, starting: rec.Outcome == outcomeStarting}
		g.opts = totalsOpts{label: rec.Cluster, asOf: asOf}
		mine := map[string]bool{rec.Cluster: true}
		for _, m := range records {
			if m.Outcome == outcomeSameDaemon && m.SameDaemonAs == rec.Cluster {
				g.members = append(g.members, m.Cluster)
				mine[m.Cluster] = true
				if startedFolded[m.Cluster] {
					g.starting = true
				}
			}
		}
		g.opts.members, g.opts.starting = g.members, g.starting
		for _, r := range rows {
			if mine[r.Cluster] {
				g.own = append(g.own, r)
			}
		}
		out = append(out, g)
	}
	return out
}

// fanTotalsBlock is the block of totals lines the watch frame prints, where a
// cluster can hold rows from an earlier read: held maps such a cluster to the
// time of that read, and its line is drawn whatever its record says (design
// sections 2.5 and 2.8). cut says the table is cut, so each line ends with the
// count of its own cluster's rows. Each line breaks between fields at width, as
// the single-cluster line does. The one-shot read prints the summary table of
// fanout_summary.go instead.
func fanTotalsBlock(records []clusterRecord, rows []api.Session, shown []sessionColumn, now time.Time, width int, startedFolded map[string]bool, held map[string]time.Time, cut bool) string {
	var b strings.Builder
	for _, g := range fanGroups(records, rows, startedFolded, held) {
		if cut {
			g.opts.covered = len(g.own)
		}
		b.WriteString(wrapTotals(renderTotals(g.own, shown, now, g.opts), width))
	}
	return b.String()
}
