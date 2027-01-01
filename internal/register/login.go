package register

import "time"

// LoginInput is what the daemon knows of a seat's login: the login watch's
// row for the seat's account, or the reason there is none.
type LoginInput struct {
	// Code is why there is no reading. It is "" when there is one.
	Code string
	// State is ok, expiring or lapsed.
	State string
	// ReadAt is the last read that gave a reading.
	ReadAt time.Time
	// ExpiresAt is when the login ends, zero when the harness gave no time.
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

// ReasonTmuxUnread marks a pane cell whose tmux listing failed.
const ReasonTmuxUnread = "tmux-unread"

// PaneValidFor is how long one pane listing holds
// (docs/design/seat-register.md section 5).
const PaneValidFor = 30 * time.Second
