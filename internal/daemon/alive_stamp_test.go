package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// RB3 of docs/design/resume-on-boot.md section 3: a clean shutdown writes the
// daemon's alive stamp. The start-time reconcile tick may already have written
// one, and ticks inside a minute write once, so the stamp must be no earlier
// than the moment the shutdown began.
func aliveStampAfterShutdown(t *testing.T, stop func(d *Daemon)) {
	t.Helper()
	skipIfNoTmux(t)
	boltPath := filepath.Join(t.TempDir(), "marvel.bolt")
	d, err := NewWithOptions(Options{StateBolt: boltPath})
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	sock := testSocket(t, "alive")
	if err := d.Start(sock); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(sock) })
	time.Sleep(300 * time.Millisecond)

	shutdownBegan := time.Now().UTC()
	stop(d)

	store := api.NewStore()
	if err := store.OpenBolt(boltPath); err != nil {
		t.Fatalf("reopen bolt: %v", err)
	}
	t.Cleanup(func() { _ = store.CloseBolt() })
	got, ok, err := store.AliveStamp()
	if err != nil {
		t.Fatalf("AliveStamp: %v", err)
	}
	if !ok {
		t.Fatal("no alive stamp after a clean shutdown, want one")
	}
	if got.Before(shutdownBegan) {
		t.Errorf("alive stamp %v is before the shutdown began at %v, want the shutdown to write it", got, shutdownBegan)
	}
}

func TestStopWritesTheAliveStamp(t *testing.T) {
	aliveStampAfterShutdown(t, func(d *Daemon) { d.Stop() })
}

func TestDetachWritesTheAliveStamp(t *testing.T) {
	aliveStampAfterShutdown(t, func(d *Daemon) { d.Detach() })
}
