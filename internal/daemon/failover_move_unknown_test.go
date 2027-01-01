package daemon

import (
	"path/filepath"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// clear refuses a record in a state this release does not know, and changes
// nothing: the override stays.
func TestClearRefusesAnUnknownMoveState(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	s := api.NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := s.PutFailover(&api.Failover{Workspace: "demo", Name: "alpha-off-ultra", Team: "alpha", Accounts: []string{"ultra-a", "ultra-b"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutFailoverOverride(&api.FailoverOverride{Workspace: "demo", Policy: "alpha-off-ultra", Team: "alpha", From: "ultra-a", To: "ultra-b"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("failover_moves")).Put([]byte("demo/alpha-off-ultra/1767225600000000000"),
			[]byte(`{"workspace":"demo","policy":"alpha-off-ultra","from":"ultra-a","to":"ultra-b","state":"asking","team":"alpha","direction":"failover","started_at":"2026-01-01T00:00:00Z","reset_at":"2026-01-02T00:00:00Z"}`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s = api.NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.CloseBolt() }()
	d := &Daemon{store: s, events: failoverDaemon(t).events}
	resp := d.handleFailoverClear(mustParams(t, daemonrpc.FailoverParams{Policy: "demo/alpha-off-ultra"}))
	if !strings.Contains(resp.Error, "which this release does not know") {
		t.Errorf("clear: error = %q, want a refusal naming the unknown state", resp.Error)
	}
	if got := s.ListFailoverOverrides(); len(got) != 1 {
		t.Errorf("overrides = %+v, want the override kept", got)
	}
}
