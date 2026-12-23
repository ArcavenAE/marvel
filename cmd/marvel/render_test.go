package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/admission"
	"github.com/arcavenae/marvel/internal/api"
)

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0B"},
		{512, "512B"},
		{1024, "1.0K"},
		{1536, "1.5K"},
		{100 * 1024, "100K"},
		{4 * 1024 * 1024, "4.0M"},
		{512 * 1024 * 1024, "512M"},
		{3 * 1024 * 1024 * 1024, "3.0G"},
	}
	for _, c := range cases {
		if got := formatBytes(c.in); got != c.want {
			t.Errorf("formatBytes(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

// splitColumns splits a tabwriter-rendered line on runs of two or more
// spaces, so multi-word headers ("AGENT NAME") stay one column.
func splitColumns(line string) []string {
	var out []string
	for _, f := range regexp.MustCompile(`\s{2,}`).Split(strings.TrimSpace(line), -1) {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

func column(t *testing.T, table, name string) string {
	t.Helper()
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("table has no rows:\n%s", table)
	}
	header := splitColumns(lines[0])
	row := splitColumns(lines[1])
	if len(header) != len(row) {
		t.Fatalf("header has %d columns, row has %d:\n%s", len(header), len(row), table)
	}
	for i, h := range header {
		if h == name {
			return row[i]
		}
	}
	t.Fatalf("no %s column in:\n%s", name, table)
	return ""
}

// A session marvel has never measured has no context reading at all, and
// "0%" would read as a fresh window rather than as silence. That is the
// interactive launch, the pane adopted from a prior daemon, and the
// harness with no stream.
func TestRenderSessionTableNeverMeasured(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "forestage"},
	}})
	if got := column(t, table, "CTX%"); got != "-" {
		t.Errorf("CTX%% = %q with no reading, want %q", got, "-")
	}
}

// A measured session reporting 0% must be distinguishable from an
// unmeasured one.
func TestRenderSessionTableMeasuredIdle(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "forestage"},
		SessionContext: api.SessionContext{
			ContextPercent: 0, ContextLimit: 200_000, ContextAt: time.Now().UTC(),
		},
	}})
	if got := column(t, table, "CTX%"); got != "0%" {
		t.Errorf("CTX%% = %q for a measured empty window, want %q", got, "0%")
	}
}

// The activity-staleness advisory (aae-orc-9box) rides in the HEALTH column
// as a parenthetical: HEALTH is liveness, so a stalled session still reads
// healthy — the suffix is the "marvel has not seen it work" signal liveness
// cannot carry.
func TestRenderSessionTableStalledAdvisory(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		HealthState: api.HealthHealthy, ActivityState: api.ActivityStalled,
	}})
	if got := column(t, table, "HEALTH"); got != "healthy (stalled)" {
		t.Errorf("HEALTH = %q for a stalled running session, want %q", got, "healthy (stalled)")
	}
}

// A process-alive role reads alive, and the stalled advisory rides on it the
// same way it rides on healthy (party-t1-1).
func TestRenderSessionTableAliveCarriesTheAdvisory(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		HealthState: api.HealthAlive, ActivityState: api.ActivityStalled,
	}})
	if got := column(t, table, "HEALTH"); got != "alive (stalled)" {
		t.Errorf("HEALTH = %q for a stalled process-alive session, want %q", got, "alive (stalled)")
	}
}

// Active and Unknown add nothing — the advisory is a stalled-only annotation.
func TestRenderSessionTableActiveNoAdvisory(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		HealthState: api.HealthHealthy, ActivityState: api.ActivityActive,
	}})
	if got := column(t, table, "HEALTH"); got != "healthy" {
		t.Errorf("HEALTH = %q for an active session, want plain %q", got, "healthy")
	}
}

// A terminated session's last advisory is not news, so the annotation is
// gated on running state: a stopped-but-stalled row reads plainly.
func TestRenderSessionTableStalledButNotRunning(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionFailed, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		HealthState: api.HealthHealthy, ActivityState: api.ActivityStalled,
	}})
	if got := column(t, table, "HEALTH"); got != "healthy" {
		t.Errorf("HEALTH = %q for a non-running stalled session, want plain %q", got, "healthy")
	}
}

func TestRenderSessionTableMeasured(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		SessionContext: api.SessionContext{
			ContextTokens: 34136, ContextLimit: 1_000_000, ContextPercent: 3.4136,
			ContextAt: time.Now().UTC(),
		},
	}})
	if got := column(t, table, "CTX%"); got != "3%" {
		t.Errorf("CTX%% = %q, want %q", got, "3%")
	}
}

// The third state: tokens are real, the window is not. A percentage here
// would be a fiction against a guessed denominator, so the cell says the
// reading exists but cannot be scaled. See orc finding-055.
func TestRenderSessionTableMeasuredWithoutLimit(t *testing.T) {
	table := renderSessionTable([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "codex"},
		SessionContext: api.SessionContext{
			ContextTokens: 13992, ContextRequests: 1, ContextLimit: 0,
			ContextAt: time.Now().UTC(),
		},
	}})
	if got := column(t, table, "CTX%"); got != "?" {
		t.Errorf("CTX%% = %q with tokens but no window, want %q", got, "?")
	}
}

// The cooperative heartbeat RPC is still a producer, and it was the only
// one before the accountant existed, so the simulator must keep lighting
// the column.
//
// Driven through the real store rather than a hand-built struct: the
// heartbeat path reports a percentage with no token count and no window,
// a shape no hand-written fixture would think to reproduce, and a
// renderer keyed on the window alone blanks it. That is exactly how this
// regressed once.
func TestRenderSessionTableWithHeartbeat(t *testing.T) {
	store := api.NewStore()
	if err := store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if err := store.CreateSession(&api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		Runtime: api.Runtime{Name: "simulator", Command: "simulator"},
		State:   api.SessionRunning, PaneID: "%3",
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := store.UpdateSessionHeartbeat(api.HeartbeatRequest{SessionKey: "ws/agent-0", ContextPercent: 55.4}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	sess, err := store.GetSession("ws/agent-0")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if sess.ContextLimit != 0 || sess.ContextTokens != 0 {
		t.Fatalf("the heartbeat path produced a window or a token count: %+v", sess.SessionContext)
	}
	table := renderSessionTable([]api.Session{sess})
	if got := column(t, table, "CTX%"); got != "55%" {
		t.Errorf("CTX%% = %q after a heartbeat reporting 55.4, want %q", got, "55%")
	}
}

func TestRenderSessionTableUnsampled(t *testing.T) {
	table := renderSessionTableCols([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "forestage"},
	}}, columnsOrFatal(t, "name,cpu,rss", nil))
	if got := column(t, table, "mCPU"); got != "-" {
		t.Errorf("mCPU = %q before the first sampler pass, want %q", got, "-")
	}
	if got := column(t, table, "RSS"); got != "-" {
		t.Errorf("RSS = %q before the first sampler pass, want %q", got, "-")
	}
}

func TestRenderSessionTableSampled(t *testing.T) {
	table := renderSessionTableCols([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "forestage"},
		SessionMetrics: api.SessionMetrics{
			CPUPercent: 12.75,
			RSSBytes:   512 * 1024 * 1024,
			MetricsAt:  time.Now().UTC(),
		},
	}}, columnsOrFatal(t, "name,cpu,rss", nil))
	if got := column(t, table, "mCPU"); got != "128" {
		t.Errorf("mCPU = %q, want %q", got, "128")
	}
	if got := column(t, table, "RSS"); got != "512M" {
		t.Errorf("RSS = %q, want %q", got, "512M")
	}
}

// An idle sampled session must be distinguishable from an unsampled one.
func TestRenderSessionTableSampledIdle(t *testing.T) {
	table := renderSessionTableCols([]api.Session{{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "forestage"},
		SessionMetrics: api.SessionMetrics{MetricsAt: time.Now().UTC()},
	}}, columnsOrFatal(t, "name,cpu,rss", nil))
	if got := column(t, table, "mCPU"); got != "0" {
		t.Errorf("mCPU = %q for a sampled idle session, want %q", got, "0")
	}
	if got := column(t, table, "RSS"); got != "0B" {
		t.Errorf("RSS = %q for a sampled idle session, want %q", got, "0B")
	}
}

func TestSortSessionsByCPUAndRSS(t *testing.T) {
	sessions := []api.Session{
		{Name: "a", SessionMetrics: api.SessionMetrics{CPUPercent: 1, RSSBytes: 300}},
		{Name: "b", SessionMetrics: api.SessionMetrics{CPUPercent: 50, RSSBytes: 100}},
		{Name: "c", SessionMetrics: api.SessionMetrics{CPUPercent: 10, RSSBytes: 200}},
	}

	sortSessions(sessions, &watchSort{column: "cpu", desc: true})
	if sessions[0].Name != "b" {
		t.Errorf("cpu desc put %q first, want b", sessions[0].Name)
	}

	sortSessions(sessions, &watchSort{column: "rss", desc: true})
	if sessions[0].Name != "a" {
		t.Errorf("rss desc put %q first, want a", sessions[0].Name)
	}
}

// budgetRow returns one rendered row keyed by column name, so a test asserts
// on cells rather than on whitespace. Every cell in this table is non-empty
// (absence renders as a dash), so splitting on fields is unambiguous.
func budgetRow(t *testing.T, table, dimension string) map[string]string {
	t.Helper()
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	header := strings.Fields(lines[0])
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < len(header) || fields[2] != dimension {
			continue
		}
		out := make(map[string]string, len(header))
		for i, h := range header {
			if h == "NOTE" {
				// The note is prose and holds spaces, so it takes the rest.
				out[h] = strings.Join(fields[i:], " ")
				break
			}
			out[h] = fields[i]
		}
		return out
	}
	t.Fatalf("no %s row in:\n%s", dimension, table)
	return nil
}

// TestRenderBudgetTable covers `marvel get budgets`, the surface that answers
// which dimension tripped and by how much. Its absence handling matters for
// the same reason CTX%'s does: a token figure nothing has measured must not
// render as headroom the operator does not have.
func TestRenderBudgetTable(t *testing.T) {
	rows := []admission.Row{
		{
			Workspace: "fanout", Team: "crew", Dimension: api.DimMaxTokens,
			Limit: 2000000, Observed: 412118, Headroom: 1587882,
			State: admission.RowOK, Window: time.Now().UTC().Add(-14 * time.Minute),
			Note: "partial: some sessions unobserved or behind, so this is a floor",
		},
		{
			Workspace: "fanout", Team: "crew", Dimension: api.DimMaxSessions,
			Limit: 6, Observed: 6, Headroom: 0, State: admission.RowAtCeiling,
		},
	}
	table := renderBudgetTable(rows)

	// Sorted by dimension within a team, so max_sessions comes first.
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d line(s), want a header and two rows:\n%s", len(lines), table)
	}
	if !strings.Contains(lines[1], string(api.DimMaxSessions)) {
		t.Errorf("first row = %q, want max_sessions (rows sort by dimension)", lines[1])
	}

	sessions := budgetRow(t, table, string(api.DimMaxSessions))
	// No headroom is not a refusal: a team whose declared replicas equal its
	// ceiling sits here permanently and refuses nothing.
	if sessions["STATE"] != admission.RowAtCeiling {
		t.Errorf("STATE = %q, want %q with no headroom and nothing refused", sessions["STATE"], admission.RowAtCeiling)
	}
	if sessions["HEADROOM"] != "0" {
		t.Errorf("HEADROOM = %q, want 0", sessions["HEADROOM"])
	}
	// A count dimension accumulates over no window, so it must render
	// absence rather than invent one.
	if sessions["WINDOW"] != "-" {
		t.Errorf("WINDOW = %q for a count dimension, want a dash", sessions["WINDOW"])
	}
	if sessions["NOTE"] != "-" {
		t.Errorf("NOTE = %q with nothing to say, want a dash", sessions["NOTE"])
	}

	tokens := budgetRow(t, table, string(api.DimMaxTokens))
	if tokens["HEADROOM"] != "1587882" {
		t.Errorf("HEADROOM = %q, want 1587882", tokens["HEADROOM"])
	}
	if tokens["WINDOW"] == "-" {
		t.Errorf("WINDOW = %q for a cumulative dimension, want the elapsed span", tokens["WINDOW"])
	}
	if !strings.Contains(tokens["NOTE"], "partial") {
		t.Errorf("NOTE = %q, want the partial-total notice", tokens["NOTE"])
	}
}

// TestFormatWindow: a dimension that accumulates over no window renders
// absence, never a zero duration that would read as "just reset".
func TestFormatWindow(t *testing.T) {
	if got := formatWindow(time.Time{}); got != "-" {
		t.Errorf("formatWindow(zero) = %q, want %q", got, "-")
	}
	if got := formatWindow(time.Now().UTC().Add(-90 * time.Second)); got == "-" {
		t.Errorf("formatWindow(90s ago) = %q, want an elapsed duration", got)
	}
}

// TestRenderSessionTableMarksTerminalRoles is the rendering half of
// aae-orc-kj5bq. The projection annotates a saturated or frozen role's row
// with a Reason, but until the table shows it the information dies one layer
// short of the operator — which is the same defect the ticket describes,
// moved rather than fixed. The STATE cell carries a short suffix, the same
// idiom HEALTH already uses for "(stalled)".
func TestRenderSessionTableMarksTerminalRoles(t *testing.T) {
	tests := []struct {
		name    string
		session api.Session
		want    string
		notWant string
	}{
		{
			name:    "saturated role is marked",
			session: api.Session{Name: "a", State: api.SessionFailed, Reason: "saturated: max_restarts=3 reached after 3 restart(s), no replacement will be spawned"},
			want:    "failed (saturated)",
		},
		{
			name:    "frozen role is marked",
			session: api.Session{Name: "b", State: api.SessionFailed, Reason: "frozen: restart_policy=never, no replacement will be spawned"},
			want:    "failed (frozen)",
		},
		{
			// The ordinary case, and the one that must not regress: a plain
			// failure is being replaced by the reconciler and gets no suffix.
			name:    "plain failure is unmarked",
			session: api.Session{Name: "c", State: api.SessionFailed},
			want:    "failed",
			notWant: "failed (",
		},
		{
			// A live row must never be suffixed even if it somehow carries
			// Reason — terminal means terminal.
			name:    "running row is never marked",
			session: api.Session{Name: "d", State: api.SessionRunning, Reason: "saturated: ignore me"},
			want:    "running",
			notWant: "(saturated)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := renderSessionTable([]api.Session{tt.session})
			if !strings.Contains(got, tt.want) {
				t.Errorf("table missing %q:\n%s", tt.want, got)
			}
			if tt.notWant != "" && strings.Contains(got, tt.notWant) {
				t.Errorf("table unexpectedly contains %q:\n%s", tt.notWant, got)
			}
		})
	}
}

// Account rows share the budget table. A none or stale row must not read as a
// number or as healthy: no percent sign, no "ok", and the cells that mean
// nothing for an account are dashes.
func TestRenderBudgetTableAccountRows(t *testing.T) {
	resets := time.Now().UTC().Add(49*time.Hour + 30*time.Minute)
	rows := []admission.Row{
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-", Account: "claude default - default-home",
			AccountWindow: "-", Reading: "none", Note: "no reading received for this account",
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-", Account: "codex default - /h/.codex",
			AccountWindow: "seven_day", Reading: "stale", ResetsAt: &resets, Note: "reading from ws/a at 2026-10-04T12:00:00Z",
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-", Account: "forestage default - default-home",
			AccountWindow: "seven_day", Reading: "fresh", Observed: 87, ResetsAt: &resets, Note: "reading from ws/b at 2026-10-04T12:00:00Z",
		},
	}
	table := renderBudgetTable(rows)
	lines := strings.Split(strings.TrimRight(table, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want header and 3 rows:\n%s", len(lines), table)
	}
	line := func(sub string) string {
		for _, l := range lines {
			if strings.Contains(l, sub) {
				return l
			}
		}
		t.Fatalf("no row for %q:\n%s", sub, table)
		return ""
	}
	none, stale, fresh := line("claude default"), line("codex default"), line("forestage default")
	if !strings.Contains(none, "none") || strings.Contains(none, "%") || strings.Contains(none, " ok") {
		t.Errorf("none row reads as a number or as ok: %q", none)
	}
	if !strings.Contains(stale, "stale") || strings.Contains(stale, "%") || strings.Contains(stale, " ok") {
		t.Errorf("stale row reads as a number or as ok: %q", stale)
	}
	if !strings.Contains(fresh, "87%") {
		t.Errorf("fresh row does not show the percentage: %q", fresh)
	}
	if !strings.Contains(fresh, resets.UTC().Format(time.RFC3339)) {
		t.Errorf("fresh row does not show the absolute reset time: %q", fresh)
	}
	if !strings.Contains(fresh, "seven_day") {
		t.Errorf("fresh row does not name its window: %q", fresh)
	}
	for _, l := range []string{none, stale, fresh} {
		if !strings.Contains(l, string(api.DimAccountWindow)) {
			t.Errorf("row lacks its dimension: %q", l)
		}
	}
}

// Test 2: the STATE cell reads exactly "limited" while the condition holds, the
// same width as "running", with no until-time or reason in the table. A
// terminal session is not news and keeps its state word.
func TestRenderSessionTableLimitedCell(t *testing.T) {
	limited := api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		Condition: api.ConditionLimited,
		Limit:     &api.LimitProvenance{Source: api.LimitSourceReading, Window: "seven_day", ResetsAt: time.Now().Add(time.Hour)},
	}
	table := renderSessionTable([]api.Session{limited})
	if got := column(t, table, "STATE"); got != "limited" {
		t.Errorf("STATE = %q, want exactly limited", got)
	}
	if strings.Contains(table, "seven_day") || strings.Contains(table, "until") {
		t.Errorf("the table carries the reason or until-time:\n%s", table)
	}
	if len("limited") != len(string(api.SessionRunning)) {
		t.Errorf("limited is not the width of running")
	}

	ended := limited
	ended.State = api.SessionCrashed
	if got := column(t, renderSessionTable([]api.Session{ended}), "STATE"); got != "crashed" {
		t.Errorf("a crashed session's STATE = %q, want crashed", got)
	}
}

// The harness-state watchdog's logged-out verdict rides in HEALTH as the same
// parenthetical idiom, and only for a high-confidence verdict on a running
// session: a low-confidence "unknown" shows nothing here (it is in describe).
func TestRenderSessionTableLoggedOutAdvisory(t *testing.T) {
	base := api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		HealthState: api.HealthHealthy,
	}
	cases := []struct {
		name string
		hs   *api.HarnessState
		st   api.SessionState
		want string
	}{
		{"logged-out", &api.HarnessState{State: api.HarnessStateLoggedOut, Confidence: "high"}, api.SessionRunning, "healthy (logged-out)"},
		{"low unknown", &api.HarnessState{State: "unknown", Confidence: "low"}, api.SessionRunning, "healthy"},
		{"none", nil, api.SessionRunning, "healthy"},
		{"not running", &api.HarnessState{State: api.HarnessStateLoggedOut, Confidence: "high"}, api.SessionCrashed, "healthy"},
	}
	for _, c := range cases {
		s := base
		s.HarnessState, s.State = c.hs, c.st
		if got := column(t, renderSessionTable([]api.Session{s}), "HEALTH"); got != c.want {
			t.Errorf("%s: HEALTH = %q, want %q", c.name, got, c.want)
		}
	}
}

// A parked seat shows its reason in HEALTH, and only while it is running. The
// reason is a fixed word, never a captured row.
func TestRenderSessionTableParkedAdvisory(t *testing.T) {
	base := api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "opencode"},
		HealthState: api.HealthHealthy,
	}
	cases := []struct {
		name string
		hs   *api.HarnessState
		st   api.SessionState
		want string
	}{
		{"permission", &api.HarnessState{State: api.HarnessStateParked, Reason: "permission", Confidence: "high"}, api.SessionRunning, "healthy (parked: permission)"},
		{"trust", &api.HarnessState{State: api.HarnessStateParked, Reason: "trust", Confidence: "high"}, api.SessionRunning, "healthy (parked: trust)"},
		{"reason on another state", &api.HarnessState{State: "unknown", Reason: "trust", Confidence: "low"}, api.SessionRunning, "healthy"},
		{"not running", &api.HarnessState{State: api.HarnessStateParked, Reason: "trust", Confidence: "high"}, api.SessionCrashed, "healthy"},
	}
	for _, c := range cases {
		s := base
		s.HarnessState, s.State = c.hs, c.st
		if got := column(t, renderSessionTable([]api.Session{s}), "HEALTH"); got != c.want {
			t.Errorf("%s: HEALTH = %q, want %q", c.name, got, c.want)
		}
	}
}

// A running seat the watchdog cannot watch, because no pattern covers its
// version or every pattern failed its control, reads "(unwatched)" in HEALTH,
// so a blind seat is not mistaken for a working one. The two states stay
// distinct in describe (docs/design/watchdog-control-and-uncovered.md section 4).
func TestRenderSessionTableUnwatchedAdvisory(t *testing.T) {
	base := api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "claude"},
		HealthState: api.HealthHealthy,
	}
	cases := []struct {
		name string
		hs   *api.HarnessState
		st   api.SessionState
		want string
	}{
		{"uncovered", &api.HarnessState{State: api.HarnessStateUncovered}, api.SessionRunning, "healthy (unwatched)"},
		{"control-failed", &api.HarnessState{State: api.HarnessStateControlFailed}, api.SessionRunning, "healthy (unwatched)"},
		{"uncovered, not running", &api.HarnessState{State: api.HarnessStateUncovered}, api.SessionCrashed, "healthy"},
		{"control-failed, not running", &api.HarnessState{State: api.HarnessStateControlFailed}, api.SessionFailed, "healthy"},
		{"logged-out stays its own word", &api.HarnessState{State: api.HarnessStateLoggedOut, Confidence: "high"}, api.SessionRunning, "healthy (logged-out)"},
	}
	// (stalled) comes first, then one harness-state suffix; director's
	// dashboard grammar refuses any other order.
	stalled := base
	stalled.ActivityState = api.ActivityStalled
	stalled.HarnessState = &api.HarnessState{State: api.HarnessStateUncovered}
	if got := column(t, renderSessionTable([]api.Session{stalled}), "HEALTH"); got != "healthy (stalled) (unwatched)" {
		t.Errorf("stalled and unwatched: HEALTH = %q, want %q", got, "healthy (stalled) (unwatched)")
	}
	for _, c := range cases {
		s := base
		s.HarnessState, s.State = c.hs, c.st
		if got := column(t, renderSessionTable([]api.Session{s}), "HEALTH"); got != c.want {
			t.Errorf("%s: HEALTH = %q, want %q", c.name, got, c.want)
		}
	}
}

// A session that was sampled and then lost its process keeps the sampler's last
// reading in memory (the sampler skips states that do not count as alive, so
// nothing clears or refreshes it). A crashed, failed or succeeded row has no
// process to measure, so it renders absence, not the frozen reading or an
// idle-looking 0.0 / 0B (aae-orc-wtavi, finding-038 follow-on 4).
func TestRenderSessionTableEndedRowRendersAbsence(t *testing.T) {
	for _, st := range []api.SessionState{api.SessionCrashed, api.SessionFailed, api.SessionSucceeded} {
		t.Run(string(st), func(t *testing.T) {
			table := renderSessionTableCols([]api.Session{{
				Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
				State: st, Runtime: api.Runtime{Name: "forestage"},
				SessionMetrics: api.SessionMetrics{MetricsAt: time.Now().UTC()},
			}}, columnsOrFatal(t, "name,cpu,rss", nil))
			if got := column(t, table, "mCPU"); got != "-" {
				t.Errorf("mCPU = %q for a %s row, want %q", got, st, "-")
			}
			if got := column(t, table, "RSS"); got != "-" {
				t.Errorf("RSS = %q for a %s row, want %q", got, st, "-")
			}
		})
	}
}

// An account row that the daemon marked near-limit shows it in the STATE
// column; a row with no state to report keeps the dash, and never reads ok.
func TestRenderBudgetTableAccountStateColumn(t *testing.T) {
	rows := []admission.Row{
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "near-limit",
			Account: "claude default - /h/a", AccountWindow: "seven_day", Reading: "fresh", Observed: 91,
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-",
			Account: "claude default - /h/b", AccountWindow: "seven_day", Reading: "fresh", Observed: 12,
		},
	}
	table := renderBudgetTable(rows)
	var near, quiet string
	for _, line := range strings.Split(strings.TrimRight(table, "\n"), "\n") {
		switch {
		case strings.Contains(line, "/h/a"):
			near = line
		case strings.Contains(line, "/h/b"):
			quiet = line
		}
	}
	if !strings.Contains(near, "91%") || !strings.Contains(near, "near-limit") {
		t.Errorf("the near-limit row = %q, want 91%% and the word near-limit", near)
	}
	if strings.Contains(quiet, "near-limit") || strings.Contains(quiet, " ok ") {
		t.Errorf("the other row = %q, want no near-limit and no ok", quiet)
	}
}

// A stale reading prints its last value with its age instead of the bare word,
// and says stale in STATE. A stale row from a daemon that sends no age, and a
// row with no reading, keep the words.
func TestRenderBudgetTableStaleReadingShowsValueAndAge(t *testing.T) {
	rows := []admission.Row{
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "stale",
			Account: "claude default - /h/a", AccountWindow: "seven_day", Reading: "stale", Observed: 62, ReadingAgeSeconds: 34 * 60,
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "stale",
			Account: "claude default - /h/b", AccountWindow: "seven_day", Reading: "stale", Observed: 0, ReadingAgeSeconds: 65 * 60,
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-",
			Account: "claude default - /h/c", AccountWindow: "seven_day", Reading: "stale",
		},
		{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-",
			Account: "claude default - /h/d", AccountWindow: "-", Reading: "none",
		},
	}
	table := renderBudgetTable(rows)
	line := func(home string) string {
		for _, l := range strings.Split(table, "\n") {
			if strings.Contains(l, home) {
				return l
			}
		}
		t.Fatalf("no row for %s in:\n%s", home, table)
		return ""
	}
	if l := line("/h/a"); !strings.Contains(l, "62% (34m ago)") || !strings.Contains(l, " stale ") {
		t.Errorf("stale 62%% row = %q, want \"62%% (34m ago)\" and STATE stale", l)
	}
	if l := line("/h/b"); !strings.Contains(l, "0% (1h5m ago)") {
		t.Errorf("stale 0%% row = %q, want \"0%% (1h5m ago)\"", l)
	}
	if l := line("/h/c"); strings.Contains(l, "ago)") || !strings.Contains(l, "stale") {
		t.Errorf("stale row with no age = %q, want the word stale and no age", l)
	}
	if l := line("/h/d"); !strings.Contains(l, "none") {
		t.Errorf("no-reading row = %q, want the word none", l)
	}
}

// The OBSERVED cell prints one decimal of the raw value when the daemon sends it,
// and the rounded integer from a daemon that predates the raw value.
func TestRenderBudgetTableObservedOneDecimal(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	acct := func(home, reading string, mod func(*admission.Row)) admission.Row {
		r := admission.Row{
			Workspace: "-", Team: "-", Dimension: api.DimAccountWindow, State: "-",
			Account: "claude default - /h/" + home, AccountWindow: "seven_day", Reading: reading,
		}
		mod(&r)
		return r
	}
	rows := []admission.Row{
		acct("a", "fresh", func(r *admission.Row) { r.Observed, r.ObservedPercent = 80, pct(79.6) }),
		acct("d", "fresh", func(r *admission.Row) { r.Observed = 87 }),
		acct("f", "fresh", func(r *admission.Row) { r.Observed, r.ObservedPercent = 80, pct(79.96) }),
		acct("i", "fresh", func(r *admission.Row) { r.Observed, r.ObservedPercent = 80, pct(80.04) }),
		acct("g", "fresh", func(r *admission.Row) { r.Observed, r.ObservedPercent = 87, pct(87.3) }),
		acct("h", "fresh", func(r *admission.Row) { r.Observed, r.ObservedPercent = 100, pct(100) }),
		acct("e", "stale", func(r *admission.Row) {
			r.State, r.Observed, r.ObservedPercent, r.ReadingAgeSeconds = "stale", 62, pct(62.4), 34*60
		}),
	}
	table := renderBudgetTable(rows)
	line := func(home string) string {
		for _, l := range strings.Split(table, "\n") {
			if strings.Contains(l, "/h/"+home) {
				return l
			}
		}
		t.Fatalf("no row for %s in:\n%s", home, table)
		return ""
	}
	if l := line("a"); !strings.Contains(l, "79.6%") || strings.Contains(l, "80%") {
		t.Errorf("fresh with a value = %q, want 79.6%% and not 80%%", l)
	}
	if l := line("d"); !strings.Contains(l, "87%") || strings.Contains(l, "87.") {
		t.Errorf("a row from an older daemon = %q, want 87%% as before", l)
	}
	// The value is floored to the decimal, so a reading under the level never
	// prints at it. 87.3 and 100 are the controls: a value already on one
	// decimal, and a whole one, print as they are.
	if l := line("f"); !strings.Contains(l, "79.9%") || strings.Contains(l, "80.0%") {
		t.Errorf("79.96 = %q, want 79.9%% and not 80.0%%", l)
	}
	if l := line("i"); !strings.Contains(l, "80.0%") {
		t.Errorf("80.04 = %q, want 80.0%%: over the level it prints at the level", l)
	}
	if l := line("g"); !strings.Contains(l, "87.3%") {
		t.Errorf("87.3 = %q, want 87.3%%", l)
	}
	if l := line("h"); !strings.Contains(l, "100.0%") {
		t.Errorf("100 = %q, want 100.0%%", l)
	}
	if l := line("e"); !strings.Contains(l, "62.4% (34m ago)") {
		t.Errorf("stale with a value = %q, want \"62.4%% (34m ago)\"", l)
	}
}

// mCPU reads in millicpu as Kubernetes does: 1000 is one core, as an integer.
func TestRenderSessionTableMillicpu(t *testing.T) {
	for _, c := range []struct {
		percent float64
		want    string
	}{{968.1, "9681"}, {0.1, "1"}, {100, "1000"}} {
		table := renderSessionTableCols([]api.Session{{
			Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
			State: api.SessionRunning, PaneID: "%3", Runtime: api.Runtime{Name: "forestage"},
			SessionMetrics: api.SessionMetrics{CPUPercent: c.percent, MetricsAt: time.Now().UTC()},
		}}, columnsOrFatal(t, "name,cpu", nil))
		if got := column(t, table, "mCPU"); got != c.want {
			t.Errorf("mCPU for %v%% = %q, want %q", c.percent, got, c.want)
		}
	}
}
