package register

import (
	"testing"
	"time"
)

// Each login state renders from the watch's record: a state only while the
// read behind it holds, and a "-" with its reason where there is none.
func TestLoginCell(t *testing.T) {
	read := renderNow.Add(-time.Hour)
	far := renderNow.Add(30 * 24 * time.Hour)
	for _, tc := range []struct {
		name  string
		in    *LoginInput
		want  Cell
		shows string
	}{
		{"nothing known", nil, Cell{Source: SourceUnmeasured}, "- unmeasured"},
		{
			"logged in", &LoginInput{State: "logged-in", ReadAt: read, ExpiresAt: far},
			Cell{Value: "logged-in", ObservedAt: read, ValidUntil: read.Add(7 * time.Hour), Source: "login-status"},
			"logged-in",
		},
		{
			"expiring", &LoginInput{State: "expiring", ReadAt: read, ExpiresAt: far},
			Cell{Value: "expiring", ObservedAt: read, ValidUntil: read.Add(7 * time.Hour), Source: "login-status"},
			"expiring",
		},
		{
			"lapsed, with its expiry behind it", &LoginInput{State: "lapsed", ReadAt: read, ExpiresAt: read.Add(-time.Minute)},
			Cell{Value: "lapsed", ObservedAt: read, ValidUntil: read.Add(7 * time.Hour), Source: "login-status"},
			"lapsed",
		},
		{
			"ok whose expiry passed since the read", &LoginInput{State: "logged-in", ReadAt: read, ExpiresAt: renderNow.Add(-time.Minute)},
			Cell{Value: "logged-in", ObservedAt: read, ValidUntil: renderNow.Add(-time.Minute), Source: "login-status"},
			"?",
		},
		{
			"expiring whose expiry passed since the read", &LoginInput{State: "expiring", ReadAt: read, ExpiresAt: renderNow.Add(-time.Minute)},
			Cell{Value: "expiring", ObservedAt: read, ValidUntil: renderNow.Add(-time.Minute), Source: "login-status"},
			"?",
		},
		{
			"reads failing since", &LoginInput{State: "logged-in", ReadAt: read, ExpiresAt: far, FailingSince: renderNow.Add(-time.Minute)},
			Cell{Value: "logged-in", ObservedAt: read, ValidUntil: renderNow.Add(-time.Minute), Source: "login-status"},
			"?",
		},
		{"watch off", &LoginInput{Code: ReasonLoginWatchOff}, Cell{Source: "login-watch-off"}, "- login-watch-off"},
		{"not read yet", &LoginInput{Code: ReasonLoginUnread}, Cell{Source: "login-unread"}, "- login-unread"},
		{"never readable", &LoginInput{Code: ReasonLoginUnreadable}, Cell{Source: "login-unreadable"}, "- login-unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Build(Input{Seat: "ws/seat", Login: tc.in}).LoginState
			if got != tc.want {
				t.Errorf("login.state = %+v, want %+v", got, tc.want)
			}
			if shows := RenderCell(got, renderNow); shows != tc.shows {
				t.Errorf("renders %q, want %q", shows, tc.shows)
			}
		})
	}
}
