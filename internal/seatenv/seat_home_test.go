package seatenv

import "testing"

// MARVEL_SEAT_HOME is on the list of variables a seat does not inherit.
func TestTheSeatHomeIsNotInherited(t *testing.T) {
	t.Parallel()
	got := ScrubInheritedSessionEnv([]string{"MARVEL_SEAT_HOME=/h", "KEEP=1"})
	if len(got) != 1 || got[0] != "KEEP=1" {
		t.Errorf("scrubbed env = %v, want only KEEP", got)
	}
}
