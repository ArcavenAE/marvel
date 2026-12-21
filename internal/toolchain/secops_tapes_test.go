package toolchain

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The Tapes workflow lists reel 1 of the secops demo reels
// (docs/media/secops1.tape) in the matrix of its render job and of its drift
// job, and the three files the entries name exist. Whether those jobs then run
// and pass is the workflow's own result on a pull request, which this test does
// not read.
func TestTapesRenderAndCheckSecopsReel1(t *testing.T) {
	t.Parallel()
	w, _ := loadTapes(t)
	for _, job := range []string{"render", "drift"} {
		if got := tapesJobNamed(t, w, job).Strategy.Matrix.Tape; !slices.Contains(got, "secops1") {
			t.Errorf("the %s job covers tapes %v and not secops1", job, got)
		}
	}
	for _, f := range []string{"docs/media/secops1.tape", "docs/media/secops1.txt", "scripts/secops1-transcript.sh"} {
		if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(f))); err != nil {
			t.Errorf("the workflow's secops1 entries need %s: %v", f, err)
		}
	}
}

// The transcript dispatch guard takes lowercase letters and digits, which is
// why the reel's files are named secops1 and not secops-1.
func TestTapesTranscriptGuardTakesTheReelNames(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", tapesFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `^[a-z0-9]+$`) {
		t.Error("the transcript dispatch guard is no longer ^[a-z0-9]+$; the reel names secops1 to secops3 need it")
	}
}

// runStep runs a step in the system bash, so on macOS it is bash 3.2.
func TestRunStepShellIsTheSystemBash(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	code, out := runStep(t, dir, `echo "$BASH_VERSION"; echo "$BASH"`, "PATH=/opt/homebrew/bin:/usr/bin:/bin")
	if code != 0 {
		t.Fatalf("the step failed with %d: %q", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[1] != "/bin/bash" {
		t.Errorf("the step ran under %q, want /bin/bash", lines)
	}
	if runtime.GOOS == "darwin" && !strings.HasPrefix(lines[0], "3.2") {
		t.Errorf("the step's shell is bash %s on macOS, want 3.2", lines[0])
	}
	src := readRepoFile(t, "internal", "toolchain", "tapes_test.go")
	if !strings.Contains(src, `exec.Command("/bin/bash", "-e", "-c", script)`) {
		t.Error("runStep does not name /bin/bash, so a bash first on PATH would run the step")
	}
}
