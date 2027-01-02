package register

import "time"

// LoginInput is what the daemon knows of a seat's login: the login watch's
// row for the seat's account, or the reason there is none.
type LoginInput struct {
	// Code is why there is no reading. It is "" when there is one.
	Code string
	// State is logged-in, expiring or lapsed.
	State string
	// ReadAt is the last read that gave a reading.
	ReadAt time.Time
	// ExpiresAt is when the login ends. It is zero only for a lapsed login the
	// harness gave no time for.
	ExpiresAt time.Time
	// FailingSince is when the current run of failed reads began, zero while
	// the last read succeeded.
	FailingSince time.Time
}

// LoginValidFor is how long a login reading holds: the login watch's slowest
// interval of six hours, and an hour of slack.
const LoginValidFor = 7 * time.Hour

// The codes the login cell carries.
const (
	ReasonLoginWatchOff   = "login-watch-off"
	ReasonLoginUnread     = "login-unread"
	ReasonLoginUnreadable = "login-unreadable"
)

// sourceLogin is the source of a login reading: the harness's own login status.
const sourceLogin = "login-status"

// loginCell is the login reading, fresh for LoginValidFor after the read, and
// no longer than the login's expiry or the start of a run of failed reads. A
// lapsed login's expiry is behind it and does not end the reading.
func loginCell(in LoginInput) Cell {
	if in.Code != "" {
		return Cell{Source: in.Code}
	}
	c := heldCell(in.State, in.ReadAt, sourceLogin)
	if c.Value == "" {
		return c
	}
	c.ValidUntil = in.ReadAt.Add(LoginValidFor)
	ends := []time.Time{in.FailingSince}
	if in.State != stateLapsed {
		ends = append(ends, in.ExpiresAt)
	}
	for _, end := range ends {
		if !end.IsZero() && end.Before(c.ValidUntil) {
			c.ValidUntil = end
		}
	}
	return c
}

// stateLapsed is the login watch's word for a login that has ended.
const stateLapsed = "lapsed"
