package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/session"
)

// I-872 S3: daemon.status counts the restores by cause, and a refused beat
// never triggers one.

// repairBus names one broker user and answers its password lookup.
type repairBus struct{ pw *string }

func (repairBus) URL() string { return "nats://127.0.0.1:4222" }

func (b repairBus) Credential(team, _ string) (string, string, bool) { return team, *b.pw, true }

func (b repairBus) PasswordFor(string) (string, bool) { return *b.pw, true }

func (repairBus) GlobalRole(api.Role) string { return "" }

func TestDaemonStatusCountsRepairsByCause(t *testing.T) {
	pw := "team-pw"
	d := refusalDaemon()
	mgr := session.NewManager(d.store, nil)
	dir := filepath.Join(t.TempDir(), "tokens")
	mgr.TokenDir = dir
	mgr.Bus = repairBus{pw: &pw}
	d.sessMgr = mgr
	tok, hash, err := api.NewHeartbeatToken()
	if err != nil {
		t.Fatal(err)
	}
	sess := &api.Session{
		Name: "agent-0", Workspace: "ws", Team: "squad", Role: "worker",
		Runtime: api.Runtime{Name: "simulator", Command: "simulator"},
		State:   api.SessionRunning, CreatedAt: time.Now().UTC(),
		HeartbeatToken: tok, HeartbeatTokenHash: hash, BusUser: "squad",
		// Recorded paths, as a launch from S1 on writes them: a seat with none is
		// a legacy seat, whose token is never written in place (I-872 S6).
		TokenPath: filepath.Join(dir, "0123456789abcdef0123456789abcdef"),
		PassPath:  filepath.Join(dir, "fedcba9876543210fedcba9876543210"),
	}
	if err := d.store.CreateSession(sess); err != nil {
		t.Fatal(err)
	}

	// Neither file exists: both are written back, each a "missing" repair.
	mgr.RestoreSecretFiles()
	// The broker rotates the launched user's password: the pass file is stale.
	pw = "rotated-pw"
	mgr.RestoreSecretFiles()

	got := refusalStatusOf(t, d).SecretRepairs
	want := map[string]int{"missing": 2, "hash-changed": 1}
	if len(got) != len(want) {
		t.Fatalf("daemon.status secret_repairs = %v, want %v", got, want)
	}
	for cause, n := range want {
		if got[cause] != n {
			t.Errorf("secret_repairs[%s] = %d, want %d", cause, got[cause], n)
		}
	}
}

// Guard: a refused beat is a report, never a trigger. A wrong token on a seat
// whose token file is missing writes nothing and counts no repair.
func TestAWrongTokenRefusalNeverTriggersARestore(t *testing.T) {
	pw := "team-pw"
	d := refusalDaemon()
	dir := filepath.Join(t.TempDir(), "tokens")
	mgr := session.NewManager(d.store, nil)
	mgr.TokenDir = dir
	mgr.Bus = repairBus{pw: &pw}
	d.sessMgr = mgr
	path := filepath.Join(dir, "0123456789abcdef0123456789abcdef")
	key, _ := fileSeat(t, d, "agent-0", path) // the file is never written

	resp := d.handleHeartbeat(mustMarshal(t, heartbeatParams{SessionKey: key, SessionToken: "not-the-token", ContextPercent: 10}))

	if resp.Error == "" {
		t.Fatal("a heartbeat with a wrong token was accepted, want it refused")
	}
	if len(ofKind(d, events.KindHeartbeatRefused)) != 1 {
		t.Errorf("heartbeat.refused events = %d, want 1", len(ofKind(d, events.KindHeartbeatRefused)))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("a refusal wrote the token file (stat err = %v)", err)
	}
	if got := refusalStatusOf(t, d).SecretRepairs; len(got) != 0 {
		t.Errorf("secret_repairs = %v after a refusal, want none", got)
	}
	if rec := storedSession(t, d, key); rec.SecretRepairs != 0 {
		t.Errorf("repairs on the record = %d, want 0", rec.SecretRepairs)
	}
}
