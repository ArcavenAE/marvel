package session

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// A test that wraps a secret and starts no pane leaves Deliver waiting. Its
// log line then lands in the capture of whichever test runs next
// (TestCheckHomeSocketReportsAnOverlongPath reads its own as empty).
func TestNoSecretHandOverOutlivesItsTest(t *testing.T) {
	held := fakeSecrets{"bedrock": {freehandKey, "delivered-marker"}}
	logs := captureLog(t)
	t.Run("sandbox rig", func(t *testing.T) {
		r, _ := secretRig(t, held)
		r.mgr.SeatSecretWait = time.Second
		plan := launchPlan{command: "echo hi", env: map[string]string{}}
		r.mgr.wrapSeatSecrets(r.session(), api.Role{Name: "seat", SeatSecrets: []string{"bedrock"}}, &plan)
	})
	t.Run("freehand launch", func(t *testing.T) {
		_, plan := freehandLaunch(t, held, time.Second)
		plan("seat-g1-0")
	})
	t.Run("freehand command", func(t *testing.T) {
		wrapFreehandSecretsWait(t, time.Second, "bd")
	})
	// Each rig above waits one second and Deliver one more, so an unended
	// hand-over has logged by now.
	time.Sleep(2500 * time.Millisecond)
	if strings.Contains(logs.String(), "hand-over") {
		t.Errorf("a hand-over outlived the test that started it: %s", logs.String())
	}
}

// finishHandOvers ends, before the test does, every hand-over no pane read: it
// opens each FIFO under dir for reading, so Deliver writes and returns without
// a log line, and waits until Deliver has removed the directory. Call it after
// dir is made, so its cleanup runs before dir is removed.
func finishHandOvers(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		readers := map[string]*os.File{}
		defer func() {
			for _, f := range readers {
				_ = f.Close()
			}
		}()
		deadline := time.Now().Add(15 * time.Second)
		for {
			left, err := os.ReadDir(dir)
			if err != nil || len(left) == 0 {
				return
			}
			for _, e := range left {
				if readers[e.Name()] != nil {
					continue
				}
				if f, err := os.OpenFile(filepath.Join(dir, e.Name(), "v"), os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
					readers[e.Name()] = f
				}
			}
			if time.Now().After(deadline) {
				t.Errorf("%d secret hand-overs under %s still open", len(left), dir)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}
