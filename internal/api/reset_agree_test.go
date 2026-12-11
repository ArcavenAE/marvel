package api

import (
	"testing"
	"time"
)

// One definition of "the same reset instant" for the series, the get_usage
// proof check and anything that compares resets across reads: within one
// second, and a missing instant agrees with nothing.
func TestResetsAgreeWithinOneSecond(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		b    time.Time
		want bool
	}{
		{"same", base, true},
		{"900ms after", base.Add(900 * time.Millisecond), true},
		{"900ms before", base.Add(-900 * time.Millisecond), true},
		{"exactly one second after", base.Add(time.Second), true},
		{"exactly one second before", base.Add(-time.Second), true},
		{"one second and a millisecond after", base.Add(time.Second + time.Millisecond), false},
		{"one second and a millisecond before", base.Add(-time.Second - time.Millisecond), false},
		{"two seconds after", base.Add(2 * time.Second), false},
		{"a week apart", base.Add(7 * 24 * time.Hour), false},
	} {
		if got := ResetsAgree(base, c.b); got != c.want {
			t.Errorf("%s: ResetsAgree(base, b) = %v, want %v", c.name, got, c.want)
		}
		if got := ResetsAgree(c.b, base); got != c.want {
			t.Errorf("%s: ResetsAgree(b, base) = %v, want %v (it is symmetric)", c.name, got, c.want)
		}
	}
	if ResetsAgree(time.Time{}, base) || ResetsAgree(base, time.Time{}) || ResetsAgree(time.Time{}, time.Time{}) {
		t.Error("a missing reset agreed with something")
	}
}

// Instants hundreds of years apart are not one window, whichever way round
// they are asked. A garbled reset (milliseconds read as seconds, say) can sit
// that far from a real one, and it must not hide a rollover.
func TestResetsAgreeNeverAgreesFarApartInstantsInEitherOrder(t *testing.T) {
	t.Parallel()
	real := time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC)
	for _, far := range []time.Time{
		time.Date(1700, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1, 1, 1, 0, 0, 1, 0, time.UTC),
		time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC),
	} {
		if ResetsAgree(real, far) {
			t.Errorf("ResetsAgree(%v, %v) = true, want false", real, far)
		}
		if ResetsAgree(far, real) {
			t.Errorf("ResetsAgree(%v, %v) = true, want false", far, real)
		}
	}
	// The control: two seconds apart is not one window, in either order.
	if ResetsAgree(real, real.Add(2*time.Second)) || ResetsAgree(real.Add(2*time.Second), real) {
		t.Error("two seconds apart agreed")
	}
}
