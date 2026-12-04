package api

import "time"

// ResetsAgree reports whether two reset instants name one window: both
// present and no more than a second apart. resets_at jitters by up to a second
// across reads of one window, so Equal would read that jitter as a rollover.
// A missing instant agrees with nothing. Declaration only: no behavior yet.
func ResetsAgree(a, b time.Time) bool { return false }
