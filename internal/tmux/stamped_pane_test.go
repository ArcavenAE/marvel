package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// When the window is made and a mark fails in the same call, the pane would run
// with no mark at all, so both are set once more by the pane's id.
func TestAFailedMarkIsSetAgainByPaneID(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "tmux")
	writeExecutable(t, bin, []byte("#!/bin/sh\necho \"$@\" >> '"+log+"'\n"+
		"case \"$*\" in *new-window*) echo %7; echo 'set-option refused by the test'; exit 1;; esac\n"))
	d := &Driver{binary: bin}

	id, err := d.NewPaneStamped("sess", "claude --x", "title", "", "ws/worker-0", "launch-1", "", nil, true)
	if err != nil || id != "%7" {
		t.Fatalf("NewPaneStamped = %q, %v, want %%7 and no error", id, err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	// The window call itself carries the launch id, for a daemon that stops
	// before the second marking.
	window, _, _ := strings.Cut(string(calls), "\n")
	if !strings.Contains(window, "new-window") || !strings.Contains(window, PaneLaunchMarker+" launch-1") {
		t.Errorf("the window call does not carry the launch id: %s", window)
	}
	// One call, by the pane's id.
	want := "set-option -p -t %7 " + PaneMarker + " " + paneMarkerValue +
		" ; set-option -p -t %7 " + PaneSessionMarker + " ws/worker-0"
	if !strings.Contains(string(calls), want) {
		t.Errorf("no call %q in:\n%s", want, calls)
	}
}
