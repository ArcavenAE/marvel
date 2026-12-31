package tmux

import (
	"strings"
	"testing"
)

// The pane's unset prefix runs after -e, so it must not drop a seat home the
// launch itself sets; a pane whose launch sets none drops whatever the server
// holds.
func TestThePaneKeepsOnlyTheSeatHomeItsLaunchSets(t *testing.T) {
	const unset = " -u MARVEL_SEAT_HOME "
	d, log := fakeTmux(t)
	if line := newPaneArgs(t, d, log, nil); !strings.Contains(line, unset) {
		t.Errorf("a pane with no seat home of its own does not unset the name: %s", line)
	}
	d, log = fakeTmux(t)
	if line := newPaneArgs(t, d, log, map[string]string{"MARVEL_SEAT_HOME": "/h"}); strings.Contains(line, unset) {
		t.Errorf("the prefix drops the seat home the launch set: %s", line)
	}
}
