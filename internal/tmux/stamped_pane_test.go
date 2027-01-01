package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stampedFake is a driver whose tmux logs each call and prints lines for one
// subcommand.
func stampedFake(t *testing.T, match, printed string) (*Driver, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "tmux")
	writeExecutable(t, bin, []byte("#!/bin/sh\necho \"$@\" >> '"+log+"'\n"+
		"case \"$*\" in *"+match+"*) printf '"+printed+"';; esac\n"))
	return &Driver{binary: bin}, log
}

// The window is named for its launch by the call that makes it, which is what
// identifies the pane if nothing follows. Every mark is then set on that pane by
// its id, and the window gets its title back.
func TestTheWindowIsNamedForItsLaunchAndMarkedByPaneID(t *testing.T) {
	d, log := stampedFake(t, "new-window", "%%7\\n")
	id, err := d.NewPaneStamped("sess", "claude --x", "title", "", "ws/worker-0", "launch-1", "/h", nil, true)
	if err != nil || id != "%7" {
		t.Fatalf("NewPaneStamped = %q, %v, want %%7 and no error", id, err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	window, _, _ := strings.Cut(string(calls), "\n")
	if !strings.Contains(window, " -n launch-1 ") || strings.Contains(window, "set-option") {
		t.Errorf("the window call is %s, want it named launch-1 and setting no option", window)
	}
	want := "set-option -p -t %7 " + PaneMarker + " " + paneMarkerValue +
		" ; set-option -p -t %7 " + PaneSessionMarker + " ws/worker-0" +
		" ; set-option -p -t %7 " + PaneLaunchMarker + " launch-1" +
		" ; set-option -p -t %7 " + PaneHomeMarker + " /h" +
		" ; rename-window -t %7 title"
	if !strings.Contains(string(calls), want) {
		t.Errorf("no call %q in:\n%s", want, calls)
	}
}

// A row of the listing that does not parse means the listing is not known.
func TestAMalformedPaneListingIsAnError(t *testing.T) {
	d, _ := stampedFake(t, "list-panes", "not a pane row\\n")
	if panes, err := d.ListPanes("sess"); err == nil {
		t.Errorf("ListPanes = %+v and no error", panes)
	}
}
