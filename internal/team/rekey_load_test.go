package team

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A store an earlier daemon wrote keys requests by role. A seat that runs
// handoff.put before the first reconcile tick is still the seat asked.
func TestARoleKeyedStoreAnswersHandoffPutBeforeAnyTick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marvel.db")
	dir := realTempDir(t)
	store := api.NewStore()
	if err := store.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	createTeamFixture(t, store, "ws", "squad", []api.Role{maxAgeRole(dir)})
	tok, hash, err := api.NewHeartbeatToken()
	if err != nil {
		t.Fatal(err)
	}
	sess := api.Session{
		Name: "squad-" + testShiftRole + "-g1-0", Workspace: "ws", Team: "squad",
		Role: testShiftRole, Generation: 1, State: api.SessionRunning,
		CreatedAt: listEpoch.Add(-10 * time.Hour), HeartbeatToken: tok, HeartbeatTokenHash: hash,
	}
	seedSession(t, store, sess)
	// Ask as the controller does, then store the request the way an earlier
	// version did: under the role name, with no role on it.
	asker := NewController(store, nil)
	asker.Notify = func(api.Session, string, string) error { return nil }
	team, err := store.GetTeam("ws/squad")
	if err != nil {
		t.Fatal(err)
	}
	asker.requestHandoff(&team, &team.Roles[0], team.Roles[0].Shift.Any[0], sess, handoffAsk{notice: handoffNotice, origin: NoticeMaxAge, detail: "test"}, listEpoch)
	old, ok := team.ShiftRequests[sess.Key()]
	if !ok {
		t.Fatal("setup: no request recorded")
	}
	old.Role = ""
	if err := store.UpdateTeam("ws/squad", func(live *api.Team) error {
		live.ShiftRequests = map[string]api.ShiftRequest{testShiftRole: old}
		live.Shift.HandoffRequests = map[string]api.ShiftRequest{testShiftRole: old}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseBolt(); err != nil {
		t.Fatal(err)
	}

	reopened := api.NewStore()
	if err := reopened.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.CloseBolt() })
	got, err := reopened.GetTeam("ws/squad")
	if err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]map[string]api.ShiftRequest{"ShiftRequests": got.ShiftRequests, "Shift.HandoffRequests": got.Shift.HandoffRequests} {
		if req, ok := m[sess.Key()]; !ok || len(m) != 1 || req.Role != testShiftRole {
			t.Errorf("%s after load = %+v, want one keyed by %s with role %s", name, m, sess.Key(), testShiftRole)
		}
	}
	ctrl := NewController(reopened, nil)
	ctrl.now = newTestClock(listEpoch.Add(time.Minute)).Now
	if _, err := ctrl.PutHandoff(tok, "notes"); err != nil {
		t.Fatalf("handoff.put before any tick: %v", err)
	}
}
