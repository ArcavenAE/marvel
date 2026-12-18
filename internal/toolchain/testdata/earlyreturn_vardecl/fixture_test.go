package fixture

import (
	"os"
	"testing"
)

// A variable set by a var declaration carries the environment the same way a
// := or = does, whether the declaration is local or at package level.

// Flagged.

func TestEarlyPackageVar(t *testing.T) {
	if sharedMode != "go" {
		return
	}
	t.Log(sharedMode)
}

func TestEarlyLocalVar(t *testing.T) {
	var v string = os.Getenv("NEEDS_THIS")
	if v == "" {
		return
	}
	t.Log(v)
}

func TestEarlyLocalVarInAGroup(t *testing.T) {
	var (
		a = "fixed"
		b = os.Getenv("NEEDS_THIS")
	)
	if b == "" {
		return
	}
	t.Log(a, b)
}

// Not flagged: nothing in these comes from the environment.

func TestPackageVarFromAConstant(t *testing.T) {
	if constantMode != "go" {
		return
	}
	t.Error("checks something")
}

func TestLocalVarFromAConstant(t *testing.T) {
	var v string = "fixed"
	if v == "" {
		return
	}
	t.Error("checks something")
}
