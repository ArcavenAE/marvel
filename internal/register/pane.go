package register

import "time"

// PaneInput is what the daemon's pane listing said about a seat's pane.
type PaneInput struct {
	// Code is why there is no reading. It is "" when there is one.
	Code string
	// Listed says the seat's pane was in the listing taken at At.
	Listed bool
	At     time.Time
}

// ReasonTmuxUnread marks a pane cell whose tmux listing failed.
const ReasonTmuxUnread = "tmux-unread"

// PaneValidFor is how long one pane listing holds
// (docs/design/seat-register.md section 5).
const PaneValidFor = 30 * time.Second

// The source of the pane cell and its two readings. They say what the listing
// showed, not what runs in the pane.
const (
	sourcePaneList = "tmux-list"
	paneListed     = "pane listed"
	paneNotListed  = "pane not listed"
)

// paneCell is one listing's answer for the seat's pane.
func paneCell(in PaneInput) Cell {
	if in.Code != "" {
		return Cell{Source: in.Code}
	}
	value := paneNotListed
	if in.Listed {
		value = paneListed
	}
	c := heldCell(value, in.At, sourcePaneList)
	if c.Value != "" {
		c.ValidUntil = in.At.Add(PaneValidFor)
	}
	return c
}
