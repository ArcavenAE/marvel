package fixture

import (
	"os"
	"os/exec"
	"testing"
)

// An environment call whose result is checked on the next line is the same
// idiom as one checked in the if.

// Flagged: the result is assigned from one of the five calls and the if that
// follows tests the variable and returns bare.

func TestEarlyLookPathNextLine(t *testing.T) {
	p, err := exec.LookPath("nats-server")
	if err != nil {
		return
	}
	t.Log(p)
}

func TestEarlyGetenvNextLine(t *testing.T) {
	v := os.Getenv("NEEDS_THIS")
	if v == "" {
		return
	}
	t.Log(v)
}

// Not flagged: the controls. One reports before it returns, and one tests a
// variable that no environment call set.

func TestSkipsNextLine(t *testing.T) {
	p, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("needs nats-server")
		return
	}
	t.Log(p)
}

func TestReturnsOnAVariableNotFromTheEnvironment(t *testing.T) {
	n := len(os.Args)
	if n < 0 {
		return
	}
	t.Error("checks something")
}
