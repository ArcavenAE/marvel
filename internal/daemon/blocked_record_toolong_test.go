package daemon

import (
	"strings"
	"testing"
	"time"
)

func TestALaterCallClearsTheCauseBeforeALineTooLongToRead(t *testing.T) {
	r := followRig(t)
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")
	r.add(recCall(r.ago(time.Minute), "c2", "Read"), strings.Repeat("x", recordPass+1))
	r.w.Once()
	r.w.Once()
	r.wantNoCause()
	if r.recordFed() {
		t.Fatal("fed past a line that cannot be read")
	}
}

// With no later call read, a line too long to read changes nothing in the cause.
func TestALineTooLongToReadWithNoLaterCallKeepsTheCause(t *testing.T) {
	r := followRig(t)
	r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	r.pass()
	r.wantCause("c1")
	r.add(strings.Repeat("x", recordPass+1))
	r.w.Once()
	r.w.Once()
	r.wantCause("c1")
	if r.recordFed() {
		t.Fatal("fed past a line that cannot be read")
	}
}
