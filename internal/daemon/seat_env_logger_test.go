package daemon

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux"
)

// loadSeatEnv starts a goroutine that strips the secret names from the tmux
// server environment and logs a failure when it ends. That line can come after
// the test that started it. Written through the process-wide logger it lands in
// whatever buffer the next test installed with log.SetOutput, which that test
// then reads: a race on the buffer and a line in the wrong test's log. These
// tests state the fix: a daemon writes its seat env lines to its own logger.

// lockedBuf is a log sink that a test can read while a goroutine writes it.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// slowFailingDaemon is a daemon whose tmux answers a set-environment after a
// short wait with an error that is not an absence, so the strip goroutine ends
// in a logged failure some time after loadSeatEnv has returned.
func slowFailingDaemon(t *testing.T, own *lockedBuf) *Daemon {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".marvel"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".marvel", "config.yaml"), []byte(seatSecretYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep 0.3\necho stripboom >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv(seatSecretVar, "mxfake-0042")
	drv, err := tmux.NewDriver()
	if err != nil {
		t.Fatal(err)
	}
	return &Daemon{driver: drv, store: api.NewStore(), logger: log.New(own, "", 0)}
}

// The line the strip goroutine writes late belongs to the daemon that started
// it. The process-wide logger, here pointed at the next test's buffer, never
// sees it.
func TestALateStripFailureIsWrittenToTheDaemonsOwnLogger(t *testing.T) {
	var own, next lockedBuf
	d := slowFailingDaemon(t, &own)
	d.loadSeatEnv(seatSecretSock)

	// The test is over as far as the daemon knows; the next one installs its
	// own sink on the shared logger.
	log.SetOutput(&next)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	d.seatStrip.Wait()

	if strings.Contains(next.String(), "stripboom") || strings.Contains(next.String(), "seat env:") {
		t.Errorf("a line from another daemon reached the process-wide log: %q", next.String())
	}
	if !strings.Contains(own.String(), "stripboom") {
		t.Errorf("the daemon's own logger did not get the strip failure: %q", own.String())
	}
}

// Every seat env line the start writes goes to the daemon's logger, so a test
// that reads it needs no global.
func TestLoadSeatEnvWritesItsLinesToTheDaemonsOwnLogger(t *testing.T) {
	var own, global lockedBuf
	d := slowFailingDaemon(t, &own)
	t.Setenv(seatSecretVar, "")
	os.Unsetenv(seatSecretVar) //nolint:errcheck // an unset variable is the case
	log.SetOutput(&global)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	d.loadSeatEnv(seatSecretSock)
	d.seatStrip.Wait()

	if !strings.Contains(own.String(), seatSecretVar) || !strings.Contains(own.String(), "not set") {
		t.Errorf("the daemon's logger does not say %s is not set: %q", seatSecretVar, own.String())
	}
	if strings.Contains(global.String(), "seat env:") {
		t.Errorf("a seat env line went to the process-wide log: %q", global.String())
	}
}

// Control: with no logger set a daemon still writes to the process-wide logger,
// as the production daemon does.
func TestADaemonWithNoLoggerWritesToTheProcessWideLog(t *testing.T) {
	var global lockedBuf
	d := slowFailingDaemon(t, new(lockedBuf))
	d.logger = nil
	t.Setenv(seatSecretVar, "")
	os.Unsetenv(seatSecretVar) //nolint:errcheck // an unset variable is the case
	log.SetOutput(&global)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	d.loadSeatEnv(seatSecretSock)
	d.seatStrip.Wait()

	if !strings.Contains(global.String(), "not set") {
		t.Errorf("the process-wide log did not get the line: %q", global.String())
	}
}
