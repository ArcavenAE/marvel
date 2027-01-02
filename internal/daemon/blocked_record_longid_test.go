package daemon

import (
	"strings"
	"testing"
	"time"
)

func TestALongCallIDIsNotHeldAsWritten(t *testing.T) {
	r := followRig(t)
	long := strings.Repeat("i", 4096)
	r.add(recCall(r.ago(9*time.Minute), long, "Bash"), recRefused(r.ago(8*time.Minute), long, "Deploy"),
		recCall(r.ago(9*time.Minute), long+"open", "Read"))
	r.pass()
	f := r.w.rec["ws/a"]
	if f == nil || f.standing != nil {
		t.Fatalf("control: want a follower whose last call cleared the refusal, got %+v", f)
	}
	if len(f.open) != 1 {
		t.Fatalf("open = %d, want the one call with no result", len(f.open))
	}
	for id := range f.open {
		if len(id) > 80 {
			t.Fatalf("a call id of %d bytes is held", len(id))
		}
	}
}
