package daemon

import (
	"os"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/session"
)

// The daemon reads the allowed checks and their ceiling from the client config.
// No list allows nothing, and a ceiling that cannot be read is an error.
func TestTheLibraryHostReadsTheAllowedChecks(t *testing.T) {
	host, ok := NewLibraryHost().(session.CheckHost)
	if !ok {
		t.Fatal("the daemon's library host says nothing about pre-flight checks")
	}
	// Under /tmp: a home under a long TMPDIR leaves no room for the socket path.
	home, err := os.MkdirTemp("/tmp", "mh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv(paths.HomeEnv, home)
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(layout.Config(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("companies: {}\n")
	checks, max, err := host.Checks()
	if err != nil || len(checks) != 0 || max != 5*time.Minute {
		t.Errorf("with no list: %v, %v, %v", checks, max, err)
	}
	write("companies:\n  checks:\n    - path: /opt/acme/bin/check\n      env: [DIRECTOR_ROLE]\n  check_timeout_max: 90s\n")
	checks, max, err = host.Checks()
	if err != nil || len(checks) != 1 || checks[0].Path != "/opt/acme/bin/check" || len(checks[0].Env) != 1 || max != 90*time.Second {
		t.Errorf("with a list: %v, %v, %v", checks, max, err)
	}
	write("companies:\n  check_timeout_max: soon\n")
	if _, _, err := host.Checks(); err == nil {
		t.Error("an unreadable ceiling was accepted")
	}
}
