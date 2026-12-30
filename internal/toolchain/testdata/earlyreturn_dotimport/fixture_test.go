package fixture

import (
	"runtime"
	. "testing"
)

// With a dot import the parameter type is a bare T, which the lint cannot tell
// from any other type, so it must say so and not read the file.

func TestEarlyDotImport(t *T) {
	if runtime.GOOS != "linux" {
		return
	}
}
