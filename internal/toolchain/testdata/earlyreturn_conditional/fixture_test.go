package fixture

import (
	"os"
	"testing"
)

// A reassignment that may not run does not end the environment mark: on the
// path where it is skipped the variable still holds the environment result at
// the check. Only an unconditional reassignment in the block that set the mark
// ends it.

// Flagged: the reassignment sits in an if, a loop or a case.

func TestEarlyConditionalOverwrite(t *testing.T) {
	replace := len(os.Args) > 99
	v := os.Getenv("NEEDS_THIS")
	if replace {
		v = "constant"
	}
	if v == "" {
		return
	}
	t.Log(v)
}

func TestEarlyOverwriteInALoop(t *testing.T) {
	v := os.Getenv("NEEDS_THIS")
	for i := 0; i < len(os.Args)-99; i++ {
		v = "constant"
	}
	if v == "" {
		return
	}
	t.Log(v)
}

func TestEarlyOverwriteInASwitchCase(t *testing.T) {
	v := os.Getenv("NEEDS_THIS")
	switch len(os.Args) {
	case 99:
		v = "constant"
	}
	if v == "" {
		return
	}
	t.Log(v)
}

// Not flagged: the reassignment is unconditional, in the block that set the
// mark.

func TestOverwrittenUnconditionally(t *testing.T) {
	v := os.Getenv("NEEDS_THIS")
	t.Log(v)
	v = "constant"
	if v == "" {
		return
	}
	t.Error("checks something")
}
