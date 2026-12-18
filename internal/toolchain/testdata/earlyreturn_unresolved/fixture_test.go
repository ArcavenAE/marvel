package fixture

import (
	"runtime"
	"testing"
)

// The receiver u is declared nowhere, so no type check can say what it is. A
// lint that cannot tell must say so, not pass the test.

func TestEarlyReceiverNobodyDeclared(t *testing.T) {
	if runtime.GOOS != "linux" {
		u.Skip("wrong host")
		return
	}
	t.Error("checks something")
}
