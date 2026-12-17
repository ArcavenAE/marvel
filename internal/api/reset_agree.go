package api

import "time"

// ResetJitter is how far two reads of one reset instant may sit apart and
// still be one instant: resets_at jitters by up to a second across reads of
// one window (finding-marvel-s8ej).
const ResetJitter = time.Second

// ResetsAgree reports whether two reset instants name one window: both
// present and no more than ResetJitter apart. Equal would read the jitter as a
// rollover. A missing instant agrees with nothing.
func ResetsAgree(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return false
	}
	// Compare instants, never subtract them: Sub saturates for instants about
	// 292 years apart, and negating the saturated minimum overflows back to it,
	// so a difference test agrees in one argument order and not the other.
	return !b.Before(a.Add(-ResetJitter)) && !b.After(a.Add(ResetJitter))
}

// sameReset is ResetsAgree for a window that may carry no reset time at all:
// two missing instants are the same window, as they were under Equal, and a
// missing one against a present one is not.
func sameReset(a, b time.Time) bool {
	return (a.IsZero() && b.IsZero()) || ResetsAgree(a, b)
}
