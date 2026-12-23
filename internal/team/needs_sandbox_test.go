package team

import (
	"os"
	"strings"
	"testing"
)

// Each place the controller builds a session from a role marks whether the role
// calls for a sandbox.
func TestControllerMarksSessionsThatNeedASandbox(t *testing.T) {
	t.Parallel()
	for file, want := range map[string]int{"controller.go": 2, "replace.go": 1} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if built, marked := strings.Count(string(b), "&api.Session{"), strings.Count(string(b), "NeedsSandbox: "); built != want || marked != want {
			t.Errorf("%s builds %d sessions and marks %d, want %d of each", file, built, marked, want)
		}
	}
}
