package register

import (
	"time"

	"github.com/arcavenae/marvel/internal/mail"
)

// MailInput is the watcher's reading of one seat's mail, as the register reads
// it. Code, when set, makes all three mail cells "-" with that code and At
// their observed time; otherwise State holds the read.
type MailInput struct {
	Code  string
	State mail.MailState
	At    time.Time
}

// MailCells makes the three mail cells from in.
func MailCells(in MailInput) (oldestAge, lastAckAt, source Cell) {
	return unmeasured(), unmeasured(), unmeasured()
}

// MailSource is the mail.source text for a MailState note.
func MailSource(note string) string { return "seatmail" }
