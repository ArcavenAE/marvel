package toolchain

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The Tapes workflow lists the mixed-team reel (docs/media/mixed1.tape) in the
// matrix of its render job and of its drift job, and the three files the
// entries name exist.
func TestTapesRenderAndCheckTheMixedTeamReel(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	for _, job := range []string{"render", "drift"} {
		if got := tapesJobNamed(t, w, job).Strategy.Matrix.Tape; !slices.Contains(got, "mixed1") {
			t.Errorf("the %s job covers tapes %v and not mixed1", job, got)
		}
	}
	for _, f := range []string{"docs/media/mixed1.tape", "docs/media/mixed1.txt", "scripts/mixed1-transcript.sh"} {
		if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(f))); err != nil {
			t.Errorf("the workflow's mixed1 entries need %s: %v", f, err)
		}
	}
}
