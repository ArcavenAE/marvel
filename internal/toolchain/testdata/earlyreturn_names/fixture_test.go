package fixture

import (
	"runtime"
	"testing"
)

// Go runs a function as a test when its name is "Test" followed by the end of
// the name or a character that is not a lowercase letter. The lint reads the
// same set.

// Flagged: names Go runs. Test_Snake and Test0 follow "Test" with a character
// that is not a lowercase letter, and Test alone ends there. These are the
// controls that must be flagged before and after the name rule is tightened.

func Test_Snake(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	t.Error("checks something")
}

func Test0(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	t.Error("checks something")
}

func Test(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	t.Error("checks something")
}

// Not flagged: a lowercase letter after "Test" makes it a helper that go test
// never runs, however it is shaped.

func Testhelper(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	t.Error("checks something")
}
