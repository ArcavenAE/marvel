package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/team"
)

// Added cases for the executor's wiring, its record files and the listing.

func leftRunning(t *testing.T, store *api.Store, at time.Time) {
	t.Helper()
	if err := store.PutFailoverMove(&api.FailoverMove{
		Workspace: "demo", Policy: "gone", Team: "alpha", Roles: []string{"builder"}, Direction: api.FailoverDirectionFailover,
		From: "ultra-a", To: "ultra-b", State: api.FailoverMoveRunning, StartedAt: at, ResetAt: at.Add(48 * time.Hour), Step: "builder",
	}); err != nil {
		t.Fatal(err)
	}
}

// Start is where the executor is set up. The other tests call
// loadFailoverMoves themselves, so leaving it out of Start must fail here.
func TestStartSetsUpTheExecutorOfMoves(t *testing.T) {
	skipIfNoTmux(t)
	switchHome(t, "")
	d, err := New()
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	t.Cleanup(d.Stop)
	now := time.Now().UTC()
	switchTeam(t, d.store)
	leftRunning(t, d.store, now)
	// Under TMPDIR and short, like the attach switch's test of Start.
	dir, err := os.MkdirTemp("", "fm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := d.Start(filepath.Join(dir, "m.sock")); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	d.evaluateFailovers(now.Add(time.Minute))
	if got := d.store.ListFailoverMoves()[0].State; got != api.FailoverMoveFault {
		t.Errorf("state = %s after an evaluation of a started daemon, want the left-over move ended as a fault", got)
	}
}

// The switch is the one of the cluster whose socket is this daemon's.
func TestAnotherClustersSwitchDoesNotCount(t *testing.T) {
	entry := func(name, sock, value string) string {
		return "  - name: " + name + "\n    socket: " + sock + "\n    failover_moves: " + value + "\n"
	}
	for _, tc := range []struct {
		name, config string
		want         int
	}{
		{"on for another only", "clusters:\n" + entry("other", "/tmp/other-switch-test.sock", "true") + entry("mine", switchSock, "false"), 0},
		{"on for this one only", "clusters:\n" + entry("other", "/tmp/other-switch-test.sock", "false") + entry("mine", switchSock, "true"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := proposing(t, tc.config)
			over(t, d, foT0)
			if got := len(d.store.ListFailoverMoves()); got != tc.want {
				t.Errorf("%d move records, want %d", got, tc.want)
			}
		})
	}
}

// With the team deleted there is no request left to drop, and clear does not
// end a running record, so the daemon has to.
func TestALeftOverMoveOfATeamThatIsGoneEnds(t *testing.T) {
	switchHome(t, "")
	store := api.NewStore()
	leftRunning(t, store, foT0)
	d := &Daemon{store: store, events: events.NewRing(16), accounts: api.NewAccountReadings(), failoverEval: newFailoverEvaluator(t.TempDir()), teamCtrl: team.NewController(store, nil)}
	d.loadFailoverMoves(switchSock)
	for i := range 3 {
		d.evaluateFailovers(foT0.Add(time.Duration(i) * time.Minute))
	}
	if got := store.ListFailoverMoves()[0].State; got != api.FailoverMoveFault {
		t.Errorf("state = %s after three evaluations, want fault", got)
	}
}

// The before record says how things stood, so it is on disk before the first
// seat is asked and is not written again.
func TestTheBeforeRecordIsWrittenFirstAndOnce(t *testing.T) {
	x, g := newGateFixture(t)
	x.r.dir = t.TempDir()
	dir := filepath.Join(x.r.dir, "demo", x.p.Name)
	first := ""
	g.ask = func(_, role string) (bool, error) {
		if first == "" {
			first = recordFile(t, dir, "before")
		}
		return false, nil
	}
	x.run(12)
	if x.state() != api.FailoverMoveDone {
		t.Fatalf("state = %s, want done", x.state())
	}
	if got := recordFile(t, dir, "before"); got != first {
		t.Errorf("the before record changed during the move:\n%s\nwas\n%s", got, first)
	}
	for _, kind := range []string{"before", "after"} {
		if text := recordFile(t, dir, kind); !json.Valid([]byte(text)) {
			t.Errorf("the %s record is not JSON: %s", kind, text)
		}
		found, err := filepath.Glob(filepath.Join(dir, "*-"+kind+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(found[0]); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the %s record: mode %v, err %v, want 0600 like the logs beside it", kind, info.Mode().Perm(), err)
		}
	}
}

var beforePath = regexp.MustCompile(`\S+-before\.json`)

// Where the record could not be written, or there is no place for one, nobody
// is sent to a file that is not there. Whether the move then starts is not
// asked here.
func TestNoEventNamesARecordThatIsNotThere(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"no directory": "", "a file in the way": blocked} {
		t.Run(name, func(t *testing.T) {
			x := newRunFixture(t)
			x.r.dir = dir
			x.run(2)
			x.hold(t, api.FailoverHold{Kind: api.FailoverHoldPolicy, Workspace: "demo", Name: x.p.Name})
			x.run(8)
			for _, ev := range x.d.events.Snapshot(events.Filter{}, 0) {
				for _, path := range beforePath.FindAllString(ev.Message, -1) {
					if _, err := os.Stat(path); err != nil {
						t.Errorf("%s names %s, which is not there: %s", ev.Kind, path, ev.Message)
					}
				}
			}
			if x.state() == api.FailoverMoveRunning {
				t.Error("the move is still running")
			}
		})
	}
}

func TestTheListingShowsThePolicysOwnLatestMove(t *testing.T) {
	d := failoverDaemon(t)
	for i, m := range []struct{ policy, detail string }{
		{"alpha-off-ultra", "first stop"}, {"alpha-off-ultra", "second stop"}, {"zeta", "another policy's stop"},
	} {
		at := foT0.Add(time.Duration(i) * time.Hour)
		if err := d.store.PutFailoverMove(&api.FailoverMove{
			Workspace: "demo", Policy: m.policy, Team: "alpha", Roles: []string{"builder"}, Direction: api.FailoverDirectionFailover,
			From: "ultra-a", To: "ultra-b", State: api.FailoverMoveStopped, Detail: m.detail, StartedAt: at, ResetAt: at.Add(48 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	listing, err := json.Marshal(d.failoverViews())
	if err != nil {
		t.Fatal(err)
	}
	if got := string(listing); !strings.Contains(got, "second stop") || strings.Contains(got, "first stop") || strings.Contains(got, "another policy") {
		t.Errorf("listing = %s, want the policy's second stop only", got)
	}
}
