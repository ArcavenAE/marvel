package fixture

import (
	"runtime"
	tst "testing"
)

// A testing parameter is known by the package its type comes from, not by the
// name the file imports it under.

// Flagged: a subtest body whose parameter is a *tst.T returns bare on a host
// condition.

func TestEarlyInAnAliasedSubtest(t *tst.T) {
	t.Run("sub", func(sub *tst.T) {
		if runtime.GOOS != "linux" {
			return
		}
	})
}

// Not flagged: the report is made on the aliased testing parameter.

func TestAliasedSkipReports(t *tst.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
		return
	}
}
