package register

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/mail"
)

func mailLines(t *testing.T, name string, in *MailInput) string {
	t.Helper()
	row := Build(Input{Seat: "ws/x", Mail: in})
	var b strings.Builder
	b.WriteString("# " + name + "\n")
	for _, l := range strings.Split(row.Render(renderNow), "\n") {
		if strings.HasPrefix(l, "mail.") {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

func state(age time.Duration, ack mail.Time, observed time.Time, note string) mail.MailState {
	return mail.MailState{
		Depth: mail.CountOf(1), OldestAge: mail.DurationOf(age), LastAckAt: ack,
		ObservedAt: observed, Source: "seatmail", Note: note,
	}
}

// Test 9: a golden render of the three cells for a value, for "-" with each
// new code, and for "?".
func TestTheMailCellsRenderGolden(t *testing.T) {
	fresh1m := renderNow.Add(-time.Minute)
	var got strings.Builder
	got.WriteString(mailLines(t, "value", &MailInput{State: state(5*time.Minute, mail.NeverTime(), fresh1m,
		"local: age on the reader's clock; no live durable; global: no global address")}))
	got.WriteString(mailLines(t, "value with an ack", &MailInput{State: state(3*time.Minute,
		mail.TimeOf(time.Date(2026, 11, 6, 11, 57, 0, 0, time.UTC)), fresh1m, "")}))
	got.WriteString(mailLines(t, "nothing unread", &MailInput{State: state(0, mail.NeverTime(), fresh1m,
		"local: no durable; global: no global address")}))
	for _, code := range []string{ReasonWatcherOff, ReasonWatcherNotRun, ReasonNoManagedBus, ReasonMailUnknown, ReasonGlobalTierUngranted} {
		in := &MailInput{Code: code}
		if code == ReasonWatcherNotRun {
			in.At = renderNow.Add(-200 * time.Second)
		}
		got.WriteString(mailLines(t, code, in))
	}
	got.WriteString(mailLines(t, "past valid_until", &MailInput{State: state(5*time.Minute, mail.NeverTime(), renderNow.Add(-181*time.Second), "")}))
	unknown := state(0, mail.NeverTime(), fresh1m, "")
	unknown.OldestAge = mail.Duration{}
	got.WriteString(mailLines(t, "a field unknown", &MailInput{State: unknown}))
	want, err := os.ReadFile("testdata/mail-cells.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("mail cells differ from the golden.\n--- got\n%s--- want\n%s", got.String(), want)
	}
}

// Test 9: the match of mail.source feeds the strings SeatMail builds.
func TestTheMailSourceKeepsFourNotesAndDropsTheRest(t *testing.T) {
	for _, c := range []struct{ note, want string }{
		{"local: age on the reader's clock; no live durable; global: no global address", "seatmail; local: age on the reader's clock; local: no live durable"},
		{"local: no durable; global: no global address", "seatmail; local: no durable"},
		{"local: no live durable", "seatmail; local: no live durable"},
		{"local: no durable; global: no global address; per durable", "seatmail; local: no durable; per durable"},
		{"global: no global address; per durable", "seatmail; per durable"},
		{"local: reads outside durable; global: no global address", "seatmail"},
		{"", "seatmail"},
	} {
		if got := MailSource(c.note); got != c.want {
			t.Errorf("MailSource(%q) = %q, want %q", c.note, got, c.want)
		}
	}
}

// The notes that name the inbox with no reader reach the mail.source cell.
func TestMailSourceKeepsTheNotesThatNameAnInbox(t *testing.T) {
	for _, part := range []string{
		"no durable on the own inbox", "no durable on the role inbox",
		"no live durable on the own inbox", "no live durable on the role inbox",
	} {
		if got, want := MailSource("local: "+part+"; global: no global address"), "seatmail; local: "+part; got != want {
			t.Errorf("MailSource = %q, want %q", got, want)
		}
	}
}
