package register

import (
	"strconv"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/mail"
)

// MailValidFor is how long a mail reading holds: three watcher intervals
// (docs/design/watcher-mail-age-first-slice.md, 2.2 and 2.4). It equals
// watcher.StaleAfter, which a test holds equal, so the register does not
// import the watcher.
const MailValidFor = 180 * time.Second

// mailSourceName is the adapter name every mail cell carries as its source.
const mailSourceName = "seatmail"

// MailInput is the watcher's reading of one seat's mail, as the register reads
// it. Code, when set, makes all three mail cells "-" with that code and At
// their observed time; otherwise State holds the read.
type MailInput struct {
	Code  string
	State mail.MailState
	At    time.Time
}

// MailCells makes the three mail cells from in. A read in which a reading the
// cells show is unknown or unsupported gives all three "-" with mail-unknown;
// its Note, which carries the adapter's error text, is never shown.
func MailCells(in MailInput) (oldestAge, lastAckAt, source Cell) {
	if in.Code != "" {
		c := Cell{ObservedAt: in.At, Source: in.Code}
		return c, c, c
	}
	st := in.State
	_, ageOK := st.OldestAge.Value()
	ackKind := st.LastAckAt.Kind()
	if !ageOK || st.Depth.Kind() == mail.KindUnknown || (ackKind != mail.KindValue && ackKind != mail.KindNever) || st.ObservedAt.IsZero() {
		c := Cell{Source: ReasonMailUnknown}
		return c, c, c
	}
	age, _ := st.OldestAge.Value()
	ack := "never"
	if t, ok := st.LastAckAt.Value(); ok {
		ack = t.UTC().Format(time.RFC3339)
	}
	mk := func(v string) Cell {
		return Cell{Value: v, ObservedAt: st.ObservedAt, ValidUntil: st.ObservedAt.Add(MailValidFor), Source: mailSourceName}
	}
	return mk(formatSeconds(age)), mk(ack), mk(MailSource(st.Note))
}

func formatSeconds(d time.Duration) string {
	return strconv.FormatInt(int64(d/time.Second), 10)
}

// The four notes the mail.source cell passes through. Any other note text is
// dropped, never shown.
var keptNotes = map[string]bool{
	"no live durable":           true,
	"no durable":                true,
	"age on the reader's clock": true,

	"no durable on the own inbox":       true,
	"no durable on the role inbox":      true,
	"no live durable on the own inbox":  true,
	"no live durable on the role inbox": true,
}

const perDurableNote = "per durable"

// MailSource is the mail.source text for a MailState note: "seatmail" and then
// each kept note with its tier, except "per durable", which is seat-level and
// has none. SeatMail joins a tier's notes with "; " and prefixes a tier's first
// note with "local: " or "global: ", so a part with no prefix belongs to the
// tier of the part before it. "per durable" is matched before that carry rule.
func MailSource(note string) string {
	out := []string{mailSourceName}
	perDurable := false
	tier := ""
	for _, part := range strings.Split(note, "; ") {
		if part == perDurableNote {
			perDurable = true
			continue
		}
		if rest, ok := strings.CutPrefix(part, "local: "); ok {
			tier, part = "local", rest
		} else if rest, ok := strings.CutPrefix(part, "global: "); ok {
			tier, part = "global", rest
		}
		if tier != "" && keptNotes[part] {
			out = append(out, tier+": "+part)
		}
	}
	if perDurable {
		out = append(out, perDurableNote)
	}
	return strings.Join(out, "; ")
}
