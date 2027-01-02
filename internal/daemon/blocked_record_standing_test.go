package daemon

import (
	"testing"
	"time"
)

// A refusal that does not block yet is not a clean record.
func TestARecordWithAStandingRefusalIsNotFedUntilItBlocks(t *testing.T) {
	for name, extra := range map[string]func(r *txRig){
		"inside the quiet minutes": func(r *txRig) {
			r.add(recCall(r.ago(2*time.Minute), "c1", "Bash"), recRefused(r.ago(time.Minute), "c1", "Deploy"))
		},
		"a parallel call is open": func(r *txRig) {
			r.add(recCall(r.ago(20*time.Minute), "c1", "Bash"), recCall(r.ago(20*time.Minute), "c2", "Read"),
				recRefused(r.ago(19*time.Minute), "c1", "Deploy"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := followRig(t)
			r.add(recCall(r.ago(30*time.Minute), "c0", "Read"), recDone(r.ago(29*time.Minute), "c0"))
			r.pass()
			extra(r)
			r.w.Once()
			r.wantNoCause()
			if r.recordFed() {
				t.Fatal("fed while a refusal stands and does not block yet")
			}
		})
	}
}
