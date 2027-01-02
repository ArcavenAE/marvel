package daemon

import (
	"os"
	"testing"
	"time"
)

// A last line still being written may be a refusal or a later call.
func TestAnUnfinishedLastLineIsNotReadYet(t *testing.T) {
	r := followRig(t)
	path := r.write("-proj", txSession, recCall(r.ago(9*time.Minute), "c1", "Bash"), recDone(r.ago(8*time.Minute), "c1"))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(`{"type":"assistant",`); err != nil {
		t.Fatal(err)
	}
	r.w.Once()
	if r.recordFed() {
		t.Fatal("fed with a line that is not finished")
	}
}
