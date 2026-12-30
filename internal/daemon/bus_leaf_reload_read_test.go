package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/bus"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/events"
)

// readingReloader is a broker reload that succeeds, and says whether the
// broker's answer was read.
type readingReloader struct{ read bool }

func (r readingReloader) Reload() error             { return nil }
func (r readingReloader) ReloadRead() (bool, error) { return r.read, nil }

// A leaf toggle records bus.reloaded only when the broker's answer was read.
// Either way the toggle succeeds and is persisted.
func TestLeafToggleClaimsAReloadOnlyWhenTheAnswerWasRead(t *testing.T) {
	for name, tc := range map[string]struct {
		read     bool
		reloaded int
	}{
		"answered":   {true, 1},
		"unanswered": {false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			d := newHandlerDaemon(t)
			dir := filepath.Join(t.TempDir(), "nats")
			listen, port := freeBrokerPort(t)
			rb := config.ResolvedBus{Managed: true, Listen: listen, URL: "nats://" + listen, StoreDir: dir, HubURL: "nats-leaf://127.0.0.1:1"}
			m, err := bus.NewManager(dir, "t"+strconv.Itoa(port), rb, d.store, func() bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Render(); err != nil {
				t.Fatal(err)
			}
			m.Reloader = readingReloader{read: tc.read}
			d.bus, d.lifecycle = m, &fakeLifecycle{}

			if resp := d.setLeafAttached(false, "bus.leaf.disconnect"); resp.Error != "" {
				t.Fatalf("disconnect: %s", resp.Error)
			}
			if got := len(d.events.Snapshot(events.Filter{Kind: events.KindBusReloaded}, 0)); got != tc.reloaded {
				t.Errorf("%d bus.reloaded events, want %d", got, tc.reloaded)
			}
			state, err := os.ReadFile(filepath.Join(dir, bus.LeafStateName))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(state)); got != "false" {
				t.Errorf("persisted leaf state = %q, want false", got)
			}
		})
	}
}
