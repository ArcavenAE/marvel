package fixture

import (
	"runtime"
	"testing"
)

type logger struct{}

func (logger) Error(string) {}
func (logger) Skip(string)  {}
func (logger) Log(string)   {}

// A report counts only on the testing parameter it names, not on another
// variable that happens to share the name.

// Flagged: an inner declaration shadows the test's t with a logger, so the
// t.Error before the bare return is not a report.

func TestEarlyShadowedT(t *testing.T) {
	if runtime.GOOS != "linux" {
		t := logger{}
		t.Error("wrong host")
		return
	}
	t.Error("checks something")
}

// Flagged: sub is a *testing.T inside the closure only; outside it, sub is a
// logger, and its Skip does not report the test.

func TestEarlyClosureParamNameReusedOutside(t *testing.T) {
	t.Run("sub", func(sub *testing.T) {
		sub.Log("runs")
	})
	var sub logger
	if runtime.GOOS != "linux" {
		sub.Skip("wrong host")
		return
	}
	t.Error("checks something")
}

// Flagged: the shadow is declared inside a nested func literal. The name t is
// the test's parameter outside the closure and a logger inside it, so the name
// alone cannot decide; the identity of the variable does.

func TestEarlyShadowedTInASubtestBody(t *testing.T) {
	t.Run("sub", func(sub *testing.T) {
		t := logger{}
		if runtime.GOOS != "linux" {
			t.Skip("wrong host")
			return
		}
		sub.Error("checks something")
	})
}

// Not flagged: the controls. A parameter that shadows an outer name and is
// itself a *testing.T reports inside its own closure; so does the test's own
// t when no inner declaration shadows it.

func TestShadowByATestingParamReports(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("not on windows")
			return
		}
		t.Error("checks something")
	})
}

func TestReportsOnTheOwnT(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
		return
	}
	t.Error("checks something")
}
