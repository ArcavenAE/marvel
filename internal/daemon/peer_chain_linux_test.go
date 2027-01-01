package daemon

import (
	"errors"
	"testing"
	"time"
)

// Every process is dated from one reading of the boot time, so a clock step
// between two reads cannot reorder a parent and child.
func TestBootClockKeepsItsFirstReading(t *testing.T) {
	reads := 0
	c := bootClock{read: func() (time.Time, error) {
		reads++
		return time.Unix(int64(1000+reads), 0), nil
	}}
	first, err := c.time()
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.time()
	if err != nil {
		t.Fatal(err)
	}
	if !first.Equal(second) || reads != 1 {
		t.Errorf("two readings = %v and %v after %d reads, want one base", first, second, reads)
	}
}

// A failed read is tried again: keeping it would leave every caller unknown
// until the daemon restarts.
func TestBootClockRetriesAFailedRead(t *testing.T) {
	reads := 0
	c := bootClock{read: func() (time.Time, error) {
		if reads++; reads == 1 {
			return time.Time{}, errors.New("unreadable")
		}
		return time.Unix(1000, 0), nil
	}}
	if _, err := c.time(); err == nil {
		t.Fatal("the first read's failure was not returned")
	}
	got, err := c.time()
	if err != nil || !got.Equal(time.Unix(1000, 0)) {
		t.Errorf("second reading = %v, %v, want the retried read", got, err)
	}
}
