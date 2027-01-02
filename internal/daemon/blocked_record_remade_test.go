package daemon

import (
	"testing"
	"time"
)

const txSession2 = "66666666-7777-8888-9999-000000000000"

func TestASeatMadeAgainUnderOneKeyReadsItsOwnRecord(t *testing.T) {
	remake := func(r *txRig) {
		r.t.Helper()
		if err := r.store.DeleteSession("ws/a"); err != nil {
			r.t.Fatal(err)
		}
		r.now = r.now.Add(time.Hour)
		r.claude("a", txSession2)
	}
	refused := func(r *txRig, id string) {
		r.write("-proj", id, recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
	}
	clean := func(r *txRig, id string) {
		r.write("-proj", id, recCall(r.ago(9*time.Minute), "c9", "Read"), recDone(r.ago(8*time.Minute), "c9"))
	}
	t.Run("the old seat was refused", func(t *testing.T) {
		r := followRig(t)
		refused(r, txSession)
		r.pass()
		r.wantCause("c1")
		remake(r)
		clean(r, txSession2)
		r.pass()
		r.wantNoCause()
	})
	t.Run("the new seat is refused", func(t *testing.T) {
		r := followRig(t)
		clean(r, txSession)
		r.pass()
		remake(r)
		refused(r, txSession2)
		r.pass()
		r.wantCause("c1")
	})
}
