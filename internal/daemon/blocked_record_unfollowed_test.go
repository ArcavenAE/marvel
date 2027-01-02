package daemon

import (
	"os"
	"testing"
	"time"
)

func TestASeatNoLongerFollowedLosesItsRecordCause(t *testing.T) {
	blockedSeat := func(t *testing.T) *txRig {
		t.Helper()
		r := followRig(t)
		r.add(recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
		r.pass()
		r.wantCause("c1")
		return r
	}
	t.Run("its workspace is now a client one", func(t *testing.T) {
		r := blockedSeat(t)
		r.w.client = func(string) (bool, error) { return true, nil }
		r.w.Once()
		r.wantNoCause()
	})
	t.Run("its workspace cannot be read in this pass", func(t *testing.T) {
		r := blockedSeat(t)
		r.w.client = func(string) (bool, error) { return false, os.ErrPermission }
		r.w.Once()
		r.wantCause("c1")
	})
}
