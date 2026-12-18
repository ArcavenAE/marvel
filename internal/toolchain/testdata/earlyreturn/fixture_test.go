package fixture

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

// Flagged: an environment condition ends the test with a bare return, so it
// reads as passed without checking anything.

func TestEarlyGOOS(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	t.Error("checks something")
}

func TestEarlyLookPath(t *testing.T) {
	if _, err := exec.LookPath("nats-server"); err != nil {
		return
	}
	t.Error("checks something")
}

func TestEarlyShort(t *testing.T) {
	if testing.Short() {
		return
	}
	t.Error("checks something")
}

func TestEarlyGeteuid(t *testing.T) {
	if os.Geteuid() != 0 {
		return
	}
	t.Error("checks something")
}

func TestEarlyGetenv(t *testing.T) {
	if os.Getenv("NEEDS_THIS") == "" {
		return
	}
	t.Error("checks something")
}

func TestEarlyInSubtest(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			return
		}
		t.Error("checks something")
	})
}

// Not flagged: the controls. TestSkipsThenReturns holds a return beside t.Skip, so
// the reporting-call rule is what keeps it out.

func TestSkips(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	t.Error("checks something")
}

func TestSkipsThenReturns(t *testing.T) {
	if _, err := exec.LookPath("nats-server"); err != nil {
		t.Skip("needs nats-server")
		return
	}
}

func TestFailsOnTheWrongHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Errorf("host %s", runtime.GOOS)
		return
	}
}

func TestReturnsOnANonEnvironmentCondition(t *testing.T) {
	n := 3
	if n > 2 {
		return
	}
	t.Error("unreachable")
}

// checkHost is a helper, not a Test func, and may return early.
func checkHost(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
}
