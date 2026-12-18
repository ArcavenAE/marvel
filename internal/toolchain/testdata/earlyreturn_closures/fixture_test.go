package fixture

import (
	"os/exec"
	"testing"
)

// A return inside a closure leaves only the closure. It is an early return of
// the test only when the closure is itself a test body, a func taking a
// *testing.T or testing.TB.

// Flagged: the control. A subtest body returns bare on a missing tool and
// reports nothing, so that subtest reads as passed.

func TestEarlyInASubtestBody(t *testing.T) {
	t.Run("sub", func(sub *testing.T) {
		if _, err := exec.LookPath("nats-server"); err != nil {
			return
		}
		sub.Error("checks something")
	})
}

// Not flagged: the helper closure returns an error to its caller, and the
// test reports through t.Skip before it ever reaches the closure.

func TestHelperClosureReturnsAnError(t *testing.T) {
	_, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
		return
	}
	check := func() error {
		if err != nil {
			return err
		}
		return nil
	}
	if check() != nil {
		t.Error("checks something")
	}
}
