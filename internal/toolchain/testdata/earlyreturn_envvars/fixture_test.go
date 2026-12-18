package fixture

import (
	"os"
	"testing"
)

// A variable carries the environment only while it holds the result of one of
// the five calls. A later assignment replaces it, and an inner declaration of
// the same name is a different variable.

// Flagged: the controls that must stay flagged. The result is checked on the
// next line, and a variable that is set from a constant and then from the
// environment is environmental at the check.

func TestEarlyGetenvDirectNextLine(t *testing.T) {
	v := os.Getenv("NEEDS_THIS")
	if v == "" {
		return
	}
	t.Log(v)
}

func TestEarlyGetenvAfterAConstant(t *testing.T) {
	v := "none"
	v = os.Getenv("NEEDS_THIS")
	if v == "" {
		return
	}
	t.Log(v)
}

// Not flagged: the value tested is no longer the environment result.

func TestOverwrittenAfterTheEnvCall(t *testing.T) {
	v := os.Getenv("NEEDS_THIS")
	t.Log(v)
	v = "constant"
	if v == "" {
		return
	}
	t.Error("checks something")
}

func TestInnerScopeShadowsTheEnvVariable(t *testing.T) {
	v := os.Getenv("NEEDS_THIS")
	t.Log(v)
	{
		v := 3
		if v == 0 {
			return
		}
	}
	t.Error("checks something")
}
